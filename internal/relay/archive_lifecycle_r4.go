package relay

import (
	"strconv"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// R4-a: minimal terminal descriptors are bound to the request lifecycle instead
// of living only in the bounded process-wide terminal table. Even when the
// terminal table itself overflows, the owning request can still emit an honest
// omitted attachment row and rewrite its pending placeholder.

const archiveStagingReasonMissing = "staging_missing"

type archiveLifecycleEntry struct {
	field          string
	ordinal        int
	kind           string
	mime           string
	decodedSize    int
	placeholder    string
	state          string
	reason         string
	omittedCounted bool
}

type archiveLifecycleBatch struct {
	logID     int64
	policyGen uint64
	entries   []archiveLifecycleEntry
}

type archiveCaptureLifecycle struct {
	batches map[uint64]*archiveLifecycleBatch
}

// fallback lifecycles only exist for callers that constructed capture meta by
// hand without a request-bound lifecycle; they are removed when the token is
// consumed/released.
var archiveStagingFallbackLifecycles = make(map[uint64]*archiveCaptureLifecycle)

func newArchiveCaptureLifecycle() *archiveCaptureLifecycle {
	return &archiveCaptureLifecycle{batches: make(map[uint64]*archiveLifecycleBatch)}
}

func archiveDeleteFallbackLocked(id uint64) {
	delete(archiveStagingFallbackLifecycles, id)
}

func archiveDeleteFallbackForLogLocked(logID int64) {
	for id, lc := range archiveStagingFallbackLifecycles {
		if lb := lc.batches[id]; lb != nil && lb.logID == logID {
			delete(archiveStagingFallbackLifecycles, id)
		}
	}
}

func snapshotArchivePolicyAtEntry() *op.ArchivePolicy {
	return op.ArchivePolicySnapshot()
}

func archiveLifecycleEntryFromStaged(e *archiveStagedEntry) archiveLifecycleEntry {
	return archiveLifecycleEntry{
		field:          e.field,
		ordinal:        e.ordinal,
		kind:           e.kind,
		mime:           e.mime,
		decodedSize:    e.decodedSize,
		placeholder:    e.placeholder,
		state:          e.state,
		reason:         e.reason,
		omittedCounted: e.omittedCounted,
	}
}

func archiveRegisterLifecycleLocked(meta archiveCaptureMeta, id uint64, entries []archiveStagedEntry) {
	if meta.lifecycle == nil {
		return
	}
	lc := meta.lifecycle
	if lc.batches == nil {
		lc.batches = make(map[uint64]*archiveLifecycleBatch)
	}
	var gen uint64
	if meta.policy != nil {
		gen = meta.policy.Generation
	}
	lb := &archiveLifecycleBatch{
		logID:     meta.logID,
		policyGen: gen,
		entries:   make([]archiveLifecycleEntry, 0, len(entries)),
	}
	for i := range entries {
		lb.entries = append(lb.entries, archiveLifecycleEntryFromStaged(&entries[i]))
	}
	lc.batches[id] = lb
}

func archiveLifecycleMarkTerminalLocked(b *archiveStagedBatch, reason string) {
	if b == nil || b.lifecycle == nil || b.lifecycle.batches == nil {
		return
	}
	lb := b.lifecycle.batches[b.id]
	if lb == nil {
		return
	}
	lb.entries = lb.entries[:0]
	for i := range b.entries {
		e := &b.entries[i]
		lb.entries = append(lb.entries, archiveLifecycleEntryFromStaged(e))
	}
}

func archiveLifecycleTakeLocked(lc *archiveCaptureLifecycle, id uint64) (*archiveStagedBatch, bool) {
	if lc == nil || lc.batches == nil {
		return nil, false
	}
	lb := lc.batches[id]
	if lb == nil {
		return nil, false
	}
	delete(lc.batches, id)
	b := &archiveStagedBatch{
		id:        id,
		logID:     lb.logID,
		policyGen: lb.policyGen,
		createdAt: time.Now(),
		entries:   make([]archiveStagedEntry, 0, len(lb.entries)),
	}
	for _, e := range lb.entries {
		b.entries = append(b.entries, archiveStagedEntry{
			field:          e.field,
			ordinal:        e.ordinal,
			kind:           e.kind,
			mime:           e.mime,
			decodedSize:    e.decodedSize,
			placeholder:    e.placeholder,
			state:          e.state,
			reason:         e.reason,
			omittedCounted: e.omittedCounted,
		})
	}
	return b, true
}

func takeArchiveStagedBatchFor(token string, lc *archiveCaptureLifecycle) (*archiveStagedBatch, bool) {
	id, ok := parseArchiveStageToken(token)
	if !ok {
		return nil, false
	}
	now := time.Now()
	archiveStagingMu.Lock()
	purgeArchiveStagingLocked(now)
	if b, ok := archiveStagingBatches[id]; ok {
		delete(archiveStagingBatches, id)
		archiveStagingRelease(b.bytes)
		archiveDeleteFallbackLocked(id)
		if lc != nil && lc.batches != nil {
			delete(lc.batches, id)
		}
		archiveStagingMu.Unlock()
		return b, true
	}
	if tb, ok := archiveStagingTerminals[id]; ok {
		delete(archiveStagingTerminals, id)
		archiveDeleteFallbackLocked(id)
		if lc != nil && lc.batches != nil {
			delete(lc.batches, id)
		}
		archiveStagingMu.Unlock()
		return tb, true
	}
	if b, ok := archiveLifecycleTakeLocked(lc, id); ok {
		archiveDeleteFallbackLocked(id)
		archiveStagingMu.Unlock()
		return b, true
	}
	if fb := archiveStagingFallbackLifecycles[id]; fb != nil {
		if b, ok := archiveLifecycleTakeLocked(fb, id); ok {
			delete(archiveStagingFallbackLifecycles, id)
			archiveStagingMu.Unlock()
			return b, true
		}
	}
	archiveStagingMu.Unlock()
	return nil, false
}

func archiveTokenFieldLocked(lc *archiveCaptureLifecycle, id uint64) (string, bool) {
	if b, ok := archiveStagingBatches[id]; ok && len(b.entries) > 0 {
		return b.entries[0].field, true
	}
	if b, ok := archiveStagingTerminals[id]; ok && len(b.entries) > 0 {
		return b.entries[0].field, true
	}
	if lc != nil && lc.batches != nil {
		if lb, ok := lc.batches[id]; ok && len(lb.entries) > 0 {
			return lb.entries[0].field, true
		}
	}
	if fb := archiveStagingFallbackLifecycles[id]; fb != nil && fb.batches != nil {
		if lb, ok := fb.batches[id]; ok && len(lb.entries) > 0 {
			return lb.entries[0].field, true
		}
	}
	return "", false
}

// releaseArchiveTokensForField frees staged/terminal batches that belong to the
// field being replaced, returning tokens for other fields untouched.
func releaseArchiveTokensForField(tokens []string, field string, lc *archiveCaptureLifecycle) []string {
	if len(tokens) == 0 {
		return tokens
	}
	// Fast path for historical SHA hashes (archive OFF or no staged capture):
	// return the original slice untouched without copying or taking the global
	// staging lock.
	hasStaged := false
	for _, token := range tokens {
		if strings.HasPrefix(token, archiveStageTokenPrefix) {
			hasStaged = true
			break
		}
	}
	if !hasStaged {
		return tokens
	}
	kept := make([]string, 0, len(tokens))
	archiveStagingMu.Lock()
	for _, token := range tokens {
		id, ok := parseArchiveStageToken(token)
		if !ok {
			kept = append(kept, token)
			continue
		}
		tokenField, known := archiveTokenFieldLocked(lc, id)
		if !known || tokenField != field {
			kept = append(kept, token)
			continue
		}
		if b, ok := archiveStagingBatches[id]; ok {
			delete(archiveStagingBatches, id)
			archiveStagingRelease(b.bytes)
		}
		delete(archiveStagingTerminals, id)
		archiveDeleteFallbackLocked(id)
		if lc != nil && lc.batches != nil {
			delete(lc.batches, id)
		}
	}
	archiveStagingMu.Unlock()
	return kept
}

func releaseArchiveStagedForLogLifecycle(logID int64, lc *archiveCaptureLifecycle) {
	if logID <= 0 {
		return
	}
	archiveStagingMu.Lock()
	for id, b := range archiveStagingBatches {
		if b.logID != logID {
			continue
		}
		delete(archiveStagingBatches, id)
		archiveStagingRelease(b.bytes)
	}
	for id, b := range archiveStagingTerminals {
		if b.logID == logID {
			delete(archiveStagingTerminals, id)
		}
	}
	archiveDeleteFallbackForLogLocked(logID)
	if lc != nil && lc.batches != nil {
		for id, lb := range lc.batches {
			if lb.logID == logID {
				delete(lc.batches, id)
			}
		}
	}
	archiveStagingMu.Unlock()
}

func archiveParsePendingPlaceholderOrdinal(placeholder string) int {
	const prefix = "[image pending: attachment "
	if !strings.HasPrefix(placeholder, prefix) || !strings.HasSuffix(placeholder, "]") {
		return 0
	}
	n, err := strconv.Atoi(placeholder[len(prefix) : len(placeholder)-1])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// omitUnclaimedPendingArchivePlaceholders is the last-resort honest fallback for
// tokens that vanished from active/terminal/lifecycle storage: any remaining
// pending placeholder not claimed by a promoted batch becomes an omitted row.
func omitUnclaimedPendingArchivePlaceholders(l *upstreamBodyLog, relayLog *dbmodel.RelayLog, attempt int, claimed map[string]bool) {
	if l == nil || relayLog == nil {
		return
	}
	const prefix = "[image pending: attachment "
	type fieldView struct {
		name string
		get  func() string
		set  func(string)
	}
	fields := []fieldView{
		{"request_content", func() string { return relayLog.RequestContent }, func(s string) { relayLog.RequestContent = s }},
		{"response_content", func() string { return relayLog.ResponseContent }, func(s string) { relayLog.ResponseContent = s }},
		{"upstream_request_body", func() string { return l.upstreamRequestBody }, func(s string) { l.upstreamRequestBody = s }},
	}
	for _, fv := range fields {
		s := fv.get()
		start := 0
		for {
			rel := strings.Index(s[start:], prefix)
			if rel < 0 {
				break
			}
			idx := start + rel
			end := strings.IndexByte(s[idx:], ']')
			if end < 0 {
				break
			}
			placeholder := s[idx : idx+end+1]
			if claimed[fv.name+"\x00"+placeholder] {
				start = idx + len(placeholder)
				continue
			}
			ordinal := archiveParsePendingPlaceholderOrdinal(placeholder)
			desc := dbmodel.RelayLogAttachment{
				LogID:         relayLog.ID,
				Attempt:       attempt,
				Field:         fv.name,
				Ordinal:       ordinal,
				OwnerUserID:   relayLog.UserID,
				OwnerAPIKeyID: relayLog.APIKeyID,
				State:         dbmodel.RelayLogAttachmentStateOmitted,
				Reason:        archiveStagingReasonMissing,
				Kind:          "image",
				Time:          time.Now().Unix(),
			}
			relayLog.PendingAttachments = append(relayLog.PendingAttachments, desc)
			archiveAttachmentsOmitted.Add(1)
			replacement := archiveOmittedInner("image", "", 0, archiveStagingReasonMissing)
			s = s[:idx] + replacement + s[idx+end+1:]
			start = idx + len(replacement)
		}
		fv.set(s)
	}
}

// R4-b: idempotent abort for any capture that will not be committed.

func (a *archiveImageCapture) abort() {
	if a == nil {
		return
	}
	for i := range a.entries {
		archiveStagingRelease(a.entries[i].reservedBytes)
	}
	a.entries = nil
	a.omitted = nil
}

func (c *imageCapture) abort() {
	if c == nil {
		return
	}
	if c.archive != nil {
		c.archive.abort()
		return
	}
	c.byHash = nil
	c.order = nil
}
