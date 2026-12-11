package relay

// Credential-redaction audit telemetry (redact_events), thin hook around the
// existing redaction wiring.
//
// Hard red lines this file must never cross:
//   - the bytes sent upstream are untouched: this hook only OBSERVES (it reads the
//     session mapping additively, after the core calls, and never rewrites a field,
//     a token or a restore result);
//   - the placeholder mapping still lives only in one attempt's session and dies
//     with it;
//   - a hook failure can never fail, slow down or alter forwarding: every piece of
//     bookkeeping runs inside redactAuditGuarded, and the actual write goes through
//     a bounded async queue (op.RedactEventRecordAsync) whose failure only warns.
//
// One event per attempt: clean/failed are emitted right after the scan, hit events
// are emitted when the attempt closes (they need the restored count). The relay
// attempt is the key of the in-memory state (a sync.Map instead of a new struct
// field because relay/type.go is at its frozen size cap).

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/redact"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

const (
	// redactAuditMaxTrackedPairs bounds how many raw→placeholder pairs one attempt
	// keeps for restore counting / detector distribution. Beyond this, restored
	// counting can under-count on pathological requests (5xx+ distinct secrets in
	// one attempt); memory per attempt stays bounded instead.
	redactAuditMaxTrackedPairs = 512
)

// redactAuditSink is the package-level emitter. Tests swap it; production always
// uses the async, non-blocking op entry point.
var redactAuditSink = op.RedactEventRecordAsync

// redactAuditStates maps *relayAttempt -> *redactAuditState. Deleted in redactClose.
var redactAuditStates sync.Map

// redactAuditState is one attempt's audit bookkeeping.
type redactAuditState struct {
	mu sync.Mutex
	// flags is the effective detector set this attempt ran with ("" never happens:
	// it is normalized to the full alphabet).
	flags string
	// pairs are the raw→placeholder pairs captured at scan time (bounded).
	pairs []redact.AuditPair
	// hits is the session's distinct-redaction count right after the scan.
	hits int
	// snippets/detectors are captured right after the scan, while the request still
	// holds the REDACTED fields (the outbound transform rolls them back to the
	// originals afterwards, so a later projection would show cleartext).
	snippets  []dbmodel.RedactSnippet
	detectors []string
	// restored holds the raw values already counted as restored (deduped, so an
	// SSE placeholder split across events counts once).
	restored map[string]struct{}
	// recorded flips once the attempt's single event has been emitted.
	recorded bool
}

// redactAuditGuarded runs audit-only work and swallows any panic: auditing must
// never break forwarding. Only the panic TYPE is logged — a panic value could
// theoretically embed request text and logs must never carry it.
func redactAuditGuarded(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Warnf("redact audit hook panicked (ignored): %T", r)
		}
	}()
	fn()
}

// applyInboundRedaction wraps the core scan with the audit hook. Placement and
// semantics of the core call are unchanged; the hook only records outcomes.
func (ra *relayAttempt) applyInboundRedaction() error {
	var state *redactAuditState
	redactAuditGuarded(func() { state = ra.redactAuditBegin() })
	err := ra.applyInboundRedactionCore()
	redactAuditGuarded(func() { ra.redactAuditAfterScan(state, err) })
	return err
}

// redactClose releases the attempt's session VM and emits the pending hit event
// (the restored count is only final once the attempt is done).
func (ra *relayAttempt) redactClose() {
	redactAuditGuarded(func() { ra.redactAuditFlush() })
	ra.redactCloseSession()
}

// redactAuditRestoreText is the counted counterpart of redactSession.RestoreText.
// The restore result is returned unchanged; counting is best-effort.
func (ra *relayAttempt) redactAuditRestoreText(v string) (string, error) {
	out, err := ra.redactSession.RestoreText(v)
	if err == nil {
		redactAuditGuarded(func() { ra.redactAuditNoteRestored(v, out) })
	}
	return out, err
}

// redactAuditRestoreJSONText is the counted counterpart of RestoreJSONText.
func (ra *relayAttempt) redactAuditRestoreJSONText(v string) (string, error) {
	out, err := ra.redactSession.RestoreJSONText(v)
	if err == nil {
		redactAuditGuarded(func() { ra.redactAuditNoteRestored(v, out) })
	}
	return out, err
}

// redactAuditRestoreJSONBody is the counted counterpart of
// redactSession.RestoreJSONBody, used by the two client-facing non-stream restore
// paths (relay_response.go / relay_stream_convert.go). The returned bytes and
// error are exactly what the session produced; only the restored-value
// bookkeeping is added on top.
func (ra *relayAttempt) redactAuditRestoreJSONBody(in []byte) ([]byte, error) {
	out, err := ra.redactSession.RestoreJSONBody(in)
	if err == nil && len(in) > 0 && len(out) > 0 {
		redactAuditGuarded(func() { ra.redactAuditNoteRestored(string(in), string(out)) })
	}
	return out, err
}

// redactAuditSseIngest is the counted counterpart of SseRestorer.Ingest.
func (ra *relayAttempt) redactAuditSseIngest(eventText string) (string, error) {
	out, err := ra.redactSse.Ingest(eventText)
	if err == nil {
		redactAuditGuarded(func() { ra.redactAuditNoteRestored(eventText, out) })
	}
	return out, err
}

// redactAuditSseFinish is the counted counterpart of SseRestorer.Finish.
func (ra *relayAttempt) redactAuditSseFinish() (string, error) {
	out, err := ra.redactSse.Finish()
	if err == nil {
		redactAuditGuarded(func() { ra.redactAuditNoteRestored("", out) })
	}
	return out, err
}

// redactAuditBegin decides whether THIS attempt really scans, and if so registers
// its state. The predicate mirrors the core's own gate (active + not failed + a
// non-empty client body): inactive/empty attempts produce no audit row at all.
func (ra *relayAttempt) redactAuditBegin() *redactAuditState {
	if ra == nil || ra.redactFailed || ra.internalRequest == nil || len(ra.internalRequest.RawRequest) == 0 {
		return nil
	}
	if !ra.inboundRedactActive() {
		return nil
	}
	if existing := ra.redactAuditState(); existing != nil {
		return existing
	}
	state := &redactAuditState{flags: redactAuditEffectiveFlags(ra)}
	redactAuditStates.Store(ra, state)
	return state
}

func (ra *relayAttempt) redactAuditState() *redactAuditState {
	if ra == nil {
		return nil
	}
	value, ok := redactAuditStates.Load(ra)
	if !ok {
		return nil
	}
	state, _ := value.(*redactAuditState)
	return state
}

// redactAuditEffectiveFlags resolves the detector set this attempt scans with: the
// channel's own flags, else the global default, else the full alphabet.
func redactAuditEffectiveFlags(ra *relayAttempt) string {
	if ra != nil && ra.channel != nil {
		if flags := strings.TrimSpace(ra.channel.RedactFlags); flags != "" {
			return dbmodel.NormalizeRedactFlags(flags)
		}
	}
	if flags := redactDefaultFlags(); flags != "" {
		return flags
	}
	return dbmodel.RedactFlagLetters
}

// redactAuditAfterScan records the immediate outcomes: every scan failure
// (including the fail-closed oversize rejection) and a clean scan. Hits wait for
// close. Clean/hit events are one per attempt; failures are one per failed scan
// so an intra-attempt retry can never hide a fail-closed rejection.
func (ra *relayAttempt) redactAuditAfterScan(state *redactAuditState, scanErr error) {
	if ra == nil || state == nil {
		return
	}
	if scanErr != nil {
		// A failed scan always gets its own event, even when this same attempt
		// already recorded an earlier scan: same-key retries re-run
		// prepareOutboundAttempt inside one attempt, so a clean first pass followed
		// by a fail-closed second pass must not hide the failure behind `recorded`.
		// Only the later clean/hit event is suppressed; a pending hit (hits>0, not
		// yet emitted) still gets its close-time event.
		//
		// Any pairs minted before the failure let us guarantee the error text
		// itself cannot carry a raw value. On this path they are not retained.
		errorMsg := ra.redactAuditSanitizeError(scanErr.Error())
		redactAuditSend(ra.redactAuditEvent(state, dbmodel.RedactOutcomeFailed, 0, 0, errorMsg))
		state.mu.Lock()
		if state.hits == 0 {
			state.recorded = true
		}
		state.mu.Unlock()
		return
	}
	state.mu.Lock()
	already := state.recorded
	state.mu.Unlock()
	if already {
		return
	}
	session := ra.redactSession
	if session == nil {
		// The core only returns success after creating the session; a nil session
		// here means there is nothing truthful to record.
		return
	}
	hits := session.Count()
	if hits == 0 {
		state.mu.Lock()
		state.recorded = true
		state.mu.Unlock()
		redactAuditSend(ra.redactAuditEvent(state, dbmodel.RedactOutcomeClean, 0, 0, ""))
		return
	}
	pairs, err := session.AuditPairs(redactAuditMaxTrackedPairs)
	if err != nil {
		// Mapping unreadable: record the hit without values rather than dropping
		// the evidence that redaction did fire.
		pairs = nil
	}
	// Snapshot the comparison samples NOW: prepareOutboundAttempt rolls the wire
	// fields back to their originals after the outbound transform, so projecting
	// them later would describe cleartext that never reaches the upstream.
	snippets, detectors := redactAuditSnippetsFromPairs(pairs, state.flags, ra.redactAuditOutboundText())
	state.mu.Lock()
	state.pairs = pairs
	state.hits = hits
	state.snippets = snippets
	state.detectors = detectors
	state.mu.Unlock()
}

// redactAuditFlush emits the pending hit event exactly once at attempt close.
func (ra *relayAttempt) redactAuditFlush() {
	if ra == nil {
		return
	}
	state := ra.redactAuditState()
	redactAuditStates.Delete(ra)
	if state == nil {
		return
	}
	state.mu.Lock()
	if state.recorded {
		state.mu.Unlock()
		return
	}
	state.recorded = true
	hits := state.hits
	restored := len(state.restored)
	state.mu.Unlock()
	if hits == 0 {
		// clean/failed were already emitted right after the scan.
		return
	}
	outcome := dbmodel.RedactOutcomeRedacted
	if restored > 0 {
		outcome = dbmodel.RedactOutcomeRestored
	}
	redactAuditSend(ra.redactAuditEvent(state, outcome, hits, restored, ""))
}

// redactAuditNoteRestored counts the raw values this restore call returned that
// were not present in its input (deduped per raw, so an SSE placeholder split
// across events still counts once).
func (ra *relayAttempt) redactAuditNoteRestored(input, output string) {
	if ra == nil || output == "" || input == output {
		return
	}
	state := ra.redactAuditState()
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.recorded || len(state.pairs) == 0 {
		return
	}
	if state.restored == nil {
		state.restored = make(map[string]struct{}, len(state.pairs))
	}
	for _, pair := range state.pairs {
		if pair.Raw == "" {
			continue
		}
		if _, done := state.restored[pair.Raw]; done {
			continue
		}
		if strings.Contains(input, pair.Raw) {
			continue
		}
		if strings.Contains(output, pair.Raw) {
			state.restored[pair.Raw] = struct{}{}
		}
	}
}

// redactAuditSanitizeError guarantees the stored error text carries no raw value
// (the session's own mapping is the authority on what the raw values are).
func (ra *relayAttempt) redactAuditSanitizeError(msg string) string {
	var pairs []redact.AuditPair
	if state := ra.redactAuditState(); state != nil {
		state.mu.Lock()
		pairs = append(pairs, state.pairs...)
		state.mu.Unlock()
	}
	if len(pairs) == 0 && ra.redactSession != nil {
		if got, err := ra.redactSession.AuditPairs(redactAuditMaxTrackedPairs); err == nil {
			pairs = got
		}
	}
	for _, pair := range pairs {
		if len(pair.Raw) >= 4 {
			msg = strings.ReplaceAll(msg, pair.Raw, "[redacted]")
		}
	}
	return redactAuditClip(msg, dbmodel.RedactAuditErrorMax)
}

// redactAuditEvent builds one audit row. Snippets are attached only to hit
// outcomes; the caller's outcome/counts are authoritative.
func (ra *relayAttempt) redactAuditEvent(state *redactAuditState, outcome string, hitCount, restoredCount int, errorMsg string) dbmodel.RedactEvent {
	ev := dbmodel.RedactEvent{
		CreatedAt:     time.Now().Unix(),
		Outcome:       outcome,
		HitCount:      hitCount,
		RestoredCount: restoredCount,
		DetectorsJSON: "[]",
		SnippetsJSON:  "[]",
		ErrorMsg:      errorMsg,
	}
	if parent := ra.relayRequest; parent != nil {
		ev.UserID = parent.userID
		ev.APIKeyID = parent.apiKeyID
		ev.RequestModel = parent.requestModel
	}
	if ra.channel != nil {
		ev.ChannelID = ra.channel.ID
		ev.ChannelName = ra.channel.Name
	}
	if outcome == dbmodel.RedactOutcomeRedacted || outcome == dbmodel.RedactOutcomeRestored {
		state.mu.Lock()
		snippets := append([]dbmodel.RedactSnippet(nil), state.snippets...)
		detectors := append([]string(nil), state.detectors...)
		state.mu.Unlock()
		ev.DetectorsJSON = redactAuditJSON(detectors)
		ev.SnippetsJSON = redactAuditJSON(snippets)
	}
	return ev
}

func redactAuditJSON(v any) string {
	encoded, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// redactAuditSend hands one event to the sink; a nil or panicking sink is ignored.
func redactAuditSend(ev dbmodel.RedactEvent) {
	redactAuditGuarded(func() {
		sink := redactAuditSink
		if sink == nil {
			return
		}
		sink(ev)
	})
}
