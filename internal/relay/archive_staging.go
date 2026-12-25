package relay

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/logimage"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/snowflake"
)

// 候选私有附件暂存：准备阶段只把可见附件登记在进程内有界暂存表里，不提交
// logimage 队列、也不写死 attempt。真正的提交发生在日志组装完成时（applyTo），
// 此时正式日志 ID 与真实 attempt 编号已经确定；竞速胜者的描述通过随胜者回写的
// upstreamImageHashes token 一起带到父 metrics，落败候选在父请求收口时清理。
const (
	archiveStageTokenPrefix  = "archive-stage:"
	archiveStagingMaxBytes   = int64(logimage.AttachmentTotalBytes)
	archiveStagingMaxBatches = 512
	archiveStagingBatchTTL   = 5 * time.Minute
)

type archiveStagedEntry struct {
	field          string
	ordinal        int
	kind           string
	mime           string
	state          string
	reason         string
	payload        string
	raw            []byte
	rawBytes       bool
	decodedSize    int
	placeholder    string
	time           int64
	omittedCounted bool
	reservedBytes  int64
}

type archiveStagedBatch struct {
	id        uint64
	logID     int64
	policyGen uint64
	createdAt time.Time
	bytes     int64
	entries   []archiveStagedEntry
	lifecycle *archiveCaptureLifecycle
}

var (
	archiveStageSeq       atomic.Uint64
	archiveStagingMu      sync.Mutex
	archiveStagingBatches = make(map[uint64]*archiveStagedBatch)
	archiveStagingBytes   atomic.Int64
	archiveStagingEvicted atomic.Uint64
	archiveStagingExpired atomic.Uint64
)

func archiveStageToken(id uint64) string {
	return archiveStageTokenPrefix + strconv.FormatUint(id, 10)
}

func parseArchiveStageToken(token string) (uint64, bool) {
	if !strings.HasPrefix(token, archiveStageTokenPrefix) {
		return 0, false
	}
	id, err := strconv.ParseUint(token[len(archiveStageTokenPrefix):], 10, 64)
	if err != nil || id == 0 {
		return 0, false
	}
	return id, true
}

func archiveStagingReserve(n int64) bool {
	if n <= 0 {
		return true
	}
	for {
		cur := archiveStagingBytes.Load()
		if cur+n > archiveStagingMaxBytes {
			return false
		}
		if archiveStagingBytes.CompareAndSwap(cur, cur+n) {
			return true
		}
	}
}

func archiveStagingRelease(n int64) {
	if n > 0 {
		archiveStagingBytes.Add(-n)
	}
}

func archiveStagedEntryBytes(entries []archiveStagedEntry) int64 {
	var n int64
	for i := range entries {
		if entries[i].state != dbmodel.RelayLogAttachmentStatePending {
			continue
		}
		if entries[i].rawBytes {
			n += int64(len(entries[i].raw))
		} else {
			n += int64(len(entries[i].payload))
		}
	}
	return n
}

func purgeArchiveStagingLocked(now time.Time) {
	for id, b := range archiveStagingBatches {
		if now.Sub(b.createdAt) <= archiveStagingBatchTTL {
			continue
		}
		delete(archiveStagingBatches, id)
		archiveStageMoveToTerminalLocked(id, b, archiveStagingReasonExpired)
		archiveStagingExpired.Add(1)
	}
}

func evictOldestArchiveStagingLocked() bool {
	var oldestID uint64
	var oldestTime time.Time
	for id, b := range archiveStagingBatches {
		if oldestID == 0 || b.createdAt.Before(oldestTime) {
			oldestID, oldestTime = id, b.createdAt
		}
	}
	if oldestID == 0 {
		return false
	}
	b := archiveStagingBatches[oldestID]
	delete(archiveStagingBatches, oldestID)
	archiveStageMoveToTerminalLocked(oldestID, b, archiveStagingReasonEvicted)
	archiveStagingEvicted.Add(1)
	return true
}

func storeArchiveStagedBatch(meta archiveCaptureMeta, entries []archiveStagedEntry) string {
	if len(entries) == 0 {
		return ""
	}
	var gen uint64
	if meta.policy != nil {
		gen = meta.policy.Generation
	}
	needed := archiveStagedEntryBytes(entries)
	var reserved int64
	for i := range entries {
		if entries[i].state == dbmodel.RelayLogAttachmentStatePending {
			reserved += entries[i].reservedBytes
		}
	}
	if needed > reserved {
		if !archiveStagingReserve(needed - reserved) {
			return ""
		}
	} else if reserved > needed {
		archiveStagingRelease(reserved - needed)
	}
	fallbackLifecycle := meta.lifecycle == nil
	if fallbackLifecycle {
		meta.lifecycle = newArchiveCaptureLifecycle()
	}
	b := &archiveStagedBatch{
		id:        archiveStageSeq.Add(1),
		logID:     meta.logID,
		policyGen: gen,
		createdAt: time.Now(),
		bytes:     needed,
		entries:   entries,
		lifecycle: meta.lifecycle,
	}
	archiveStagingMu.Lock()
	purgeArchiveStagingLocked(b.createdAt)
	for len(archiveStagingBatches) >= archiveStagingMaxBatches {
		if !evictOldestArchiveStagingLocked() {
			break
		}
	}
	archiveRegisterLifecycleLocked(meta, b.id, entries)
	if fallbackLifecycle {
		archiveStagingFallbackLifecycles[b.id] = meta.lifecycle
	}
	archiveStagingBatches[b.id] = b
	archiveStagingMu.Unlock()
	return archiveStageToken(b.id)
}

func takeArchiveStagedBatch(token string) (*archiveStagedBatch, bool) {
	id, ok := parseArchiveStageToken(token)
	if !ok {
		return nil, false
	}
	now := time.Now()
	archiveStagingMu.Lock()
	purgeArchiveStagingLocked(now)
	b, ok := archiveStagingBatches[id]
	if ok {
		delete(archiveStagingBatches, id)
		archiveStagingRelease(b.bytes)
		archiveStagingMu.Unlock()
		return b, true
	}
	if tb, ok := archiveStagingTerminals[id]; ok {
		delete(archiveStagingTerminals, id)
		archiveStagingMu.Unlock()
		return tb, true
	}
	archiveStagingMu.Unlock()
	return nil, false
}

func releaseArchiveTokens(tokens []string) {
	if len(tokens) == 0 {
		return
	}
	archiveStagingMu.Lock()
	for _, token := range tokens {
		id, ok := parseArchiveStageToken(token)
		if !ok {
			continue
		}
		if b, ok := archiveStagingBatches[id]; ok {
			delete(archiveStagingBatches, id)
			archiveStagingRelease(b.bytes)
		}
		delete(archiveStagingTerminals, id)
		archiveDeleteFallbackLocked(id)
	}
	archiveStagingMu.Unlock()
}

func releaseArchiveStagedForLog(logID int64) {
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
	archiveStagingMu.Unlock()
}

func archiveStagingSnapshot() (batches int, bytes int64) {
	archiveStagingMu.Lock()
	defer archiveStagingMu.Unlock()
	return len(archiveStagingBatches), archiveStagingBytes.Load()
}

func archiveAttemptForLog(l *upstreamBodyLog, relayLog *dbmodel.RelayLog) int {
	if l != nil {
		if l.archive.attempt > 0 {
			return l.archive.attempt
		}
		if l.archive.dispatchChecked && !l.archive.dispatched {
			return 0
		}
	}
	if relayLog != nil {
		if attempt, ok := archiveAttemptFromAttempts(relayLog.Attempts); ok {
			return attempt
		}
	}
	return 0
}

func splitArchiveTokens(in []string) (hashes []string, tokens []string) {
	if len(in) == 0 {
		return nil, nil
	}
	anyToken := false
	for _, s := range in {
		if strings.HasPrefix(s, archiveStageTokenPrefix) {
			anyToken = true
			break
		}
	}
	if !anyToken {
		return in, nil
	}
	for _, s := range in {
		if strings.HasPrefix(s, archiveStageTokenPrefix) {
			tokens = append(tokens, s)
		} else {
			hashes = append(hashes, s)
		}
	}
	return hashes, tokens
}

func archiveAttachmentCallback(rowForCallback dbmodel.RelayLogAttachment, createdAt int64) func(logimage.AttachmentResult) {
	return func(res logimage.AttachmentResult) {
		row := rowForCallback
		row.Time = createdAt
		row.UpdatedAt = time.Now().Unix()
		if res.State == logimage.AttachmentResultSaved {
			row.State = dbmodel.RelayLogAttachmentStateSaved
			row.Reason = ""
			row.Hash = res.Hash
			row.Mime = res.Mime
			row.Size = res.Size
		} else {
			row.State = dbmodel.RelayLogAttachmentStateUnavailable
			row.Reason = res.Reason
			if res.Hash != "" {
				row.Hash = res.Hash
				row.Mime = res.Mime
				row.Size = res.Size
			}
		}
		if res.State == logimage.AttachmentResultSaved {
			archiveSaveLatencyNanos.Add(int64(res.Latency))
			archiveSaveLatencyLast.Store(int64(res.Latency))
			archiveSaveLatencyCount.Add(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := op.RecordArchiveAttachmentResult(ctx, row); err != nil {
			archiveCallbackErrors.Add(1)
			nowUnix := time.Now().Unix()
			prev := archiveLastWarnUnix.Load()
			if nowUnix-prev >= 10 && archiveLastWarnUnix.CompareAndSwap(prev, nowUnix) {
				log.Warnf("archive attachment result record failed: %v", err)
			}
		}
	}
}

func replaceArchiveFieldPlaceholder(l *upstreamBodyLog, relayLog *dbmodel.RelayLog, field, placeholder, replacement string) {
	if placeholder == "" {
		return
	}
	switch field {
	case "request_content":
		relayLog.RequestContent = strings.ReplaceAll(relayLog.RequestContent, placeholder, replacement)
	case "response_content":
		relayLog.ResponseContent = strings.ReplaceAll(relayLog.ResponseContent, placeholder, replacement)
	case "upstream_request_body":
		if l != nil {
			l.upstreamRequestBody = strings.ReplaceAll(l.upstreamRequestBody, placeholder, replacement)
		}
	}
}

func promoteArchiveStaged(l *upstreamBodyLog, relayLog *dbmodel.RelayLog) {
	if l == nil || relayLog == nil {
		return
	}
	contentHashes, contentTokens := splitArchiveTokens(l.contentImageHashes)
	upstreamHashes, upstreamTokens := splitArchiveTokens(l.upstreamImageHashes)
	l.contentImageHashes = contentHashes
	l.upstreamImageHashes = upstreamHashes
	if len(contentTokens) == 0 && len(upstreamTokens) == 0 {
		return
	}
	tokens := make([]string, 0, len(contentTokens)+len(upstreamTokens))
	tokens = append(tokens, contentTokens...)
	tokens = append(tokens, upstreamTokens...)
	if len(tokens) > 0 && relayLog.ID <= 0 {
		relayLog.ID = snowflake.GenerateID()
	}
	attempt := archiveAttemptForLog(l, relayLog)
	var claimed map[string]bool
	missing := false
	promoteTokens := func(list []string) {
		for _, token := range list {
			batch, ok := takeArchiveStagedBatchFor(token, l.archive.lifecycle)
			if !ok || batch == nil {
				missing = true
				continue
			}
			for i := range batch.entries {
				e := &batch.entries[i]
				if e.placeholder == "" {
					continue
				}
				if claimed == nil {
					claimed = make(map[string]bool)
				}
				claimed[e.field+"\x00"+e.placeholder] = true
			}
			promoteArchiveBatch(l, relayLog, batch, attempt)
		}
	}
	promoteTokens(contentTokens)
	promoteTokens(upstreamTokens)
	if missing {
		omitUnclaimedPendingArchivePlaceholders(l, relayLog, attempt, claimed)
	}
	if len(tokens) > 0 {
		releaseArchiveStagedForLogLifecycle(relayLog.ID, l.archive.lifecycle)
		if l.archive.logID > 0 && l.archive.logID != relayLog.ID {
			releaseArchiveStagedForLogLifecycle(l.archive.logID, l.archive.lifecycle)
		}
	}
}

func promoteArchiveBatch(l *upstreamBodyLog, relayLog *dbmodel.RelayLog, batch *archiveStagedBatch, attempt int) {
	if batch == nil || relayLog == nil {
		return
	}
	now := time.Now().Unix()
	for _, e := range batch.entries {
		desc := dbmodel.RelayLogAttachment{
			LogID:          relayLog.ID,
			Attempt:        attempt,
			Field:          e.field,
			Ordinal:        e.ordinal,
			OwnerUserID:    relayLog.UserID,
			OwnerAPIKeyID:  relayLog.APIKeyID,
			AuthGeneration: batch.policyGen,
			State:          e.state,
			Reason:         e.reason,
			Kind:           e.kind,
			Mime:           e.mime,
			Size:           int64(e.decodedSize),
			Time:           now,
		}
		if desc.Kind == "" {
			desc.Kind = "image"
		}
		if desc.Mime == "unknown" {
			desc.Mime = ""
		}
		if e.state != dbmodel.RelayLogAttachmentStatePending {
			relayLog.PendingAttachments = append(relayLog.PendingAttachments, desc)
			if !e.omittedCounted {
				archiveAttachmentsOmitted.Add(1)
			}
			if e.placeholder != "" {
				reason := e.reason
				if reason == "" {
					reason = omitReasonStorageBusy
				}
				replaceArchiveFieldPlaceholder(l, relayLog, e.field, e.placeholder, archiveOmittedInner(e.kind, e.mime, e.decodedSize, reason))
			}
			continue
		}
		rowForCallback := desc
		cb := archiveAttachmentCallback(rowForCallback, now)
		if archiveSyncWriteHookForTest != nil {
			archiveSyncWriteHookForTest()
		}
		var admitted bool
		var reason string
		if e.rawBytes {
			admitted, reason = logimage.SubmitAttachmentRaw(e.raw, cb)
		} else {
			admitted, reason = logimage.SubmitAttachment(e.payload, false, cb)
		}
		if admitted {
			desc.State = dbmodel.RelayLogAttachmentStatePending
			relayLog.PendingAttachments = append(relayLog.PendingAttachments, desc)
			archiveAttachmentsPending.Add(1)
			continue
		}
		omitReason := omitReasonStorageBusy
		if reason == "too_large" {
			omitReason = omitReasonAttachmentTooLarge
		}
		desc.State = dbmodel.RelayLogAttachmentStateOmitted
		desc.Reason = reason
		if desc.Reason == "" {
			desc.Reason = omitReason
		}
		relayLog.PendingAttachments = append(relayLog.PendingAttachments, desc)
		archiveAttachmentsOmitted.Add(1)
		displayMime := e.mime
		if displayMime == "" || displayMime == "unknown" {
			displayMime = "image/unknown"
		}
		omitted := fmt.Sprintf("[image omitted: %s, %s, %s]", displayMime, formatByteSize(e.decodedSize), omitReason)
		replaceArchiveFieldPlaceholder(l, relayLog, e.field, e.placeholder, omitted)
	}
}
