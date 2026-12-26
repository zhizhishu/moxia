package relay

import (
	"context"
	"strings"
	"sync"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// explicitStandaloneDispatchContext turns the debug-recorder lookup performed at
// the real send boundary (debugBegin, immediately before http.Client.Do in the
// images/raw send paths) into an explicit dispatch marker. It never changes the
// context value: it only records that the request is about to cross the wire.
type explicitStandaloneDispatchContext struct {
	context.Context
	once sync.Once
	mark func()
}

func (c *explicitStandaloneDispatchContext) Value(key any) any {
	if _, ok := key.(debugRecorderKey); ok {
		c.once.Do(c.mark)
	}
	return c.Context.Value(key)
}

// beginStandaloneArchiveDispatchTracking initialises the explicit dispatch state
// for an images/raw request: until a real send boundary is reached, a failure
// must stay request-level attempt 0 regardless of its error text.
func (l *upstreamBodyLog) beginStandaloneArchiveDispatchTracking() {
	if l == nil || l.archive.policy == nil {
		return
	}
	l.archive.dispatchChecked = true
	l.archive.dispatched = false
}

func (l *upstreamBodyLog) markStandaloneArchiveDispatched(attempt int) {
	if l == nil || l.archive.policy == nil {
		return
	}
	l.archive.dispatchChecked = true
	l.archive.dispatched = true
	if attempt > 0 {
		l.archive.attempt = attempt
	}
}

func withStandaloneArchiveDispatchMarker(ctx context.Context, l *upstreamBodyLog, attempt int) context.Context {
	if ctx == nil || l == nil || l.archive.policy == nil {
		return ctx
	}
	return &explicitStandaloneDispatchContext{
		Context: ctx,
		mark:    func() { l.markStandaloneArchiveDispatched(attempt) },
	}
}

func raceWinnerDispatched(winner *racerResult) bool {
	if winner == nil || winner.preparedAttempt == nil || winner.preparedAttempt.metrics == nil {
		return false
	}
	rm := winner.preparedAttempt.metrics
	return !rm.attemptDispatchAt.IsZero() || rm.attemptDispatchUnobserved
}

// rememberRaceWinnerArchiveAttempt pins the winner attempt only when the caller
// confirmed that winner really reached upstream, and picks the attempt matching
// the winner channel/key rather than blindly taking the last row.
func rememberRaceWinnerArchiveAttempt(m *RelayMetrics, dispatched bool, channelID, keyID int, attempts []dbmodel.ChannelAttempt) {
	if !dispatched || m == nil || m.archive.policy == nil {
		return
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.ChannelID != channelID || a.ChannelKeyID != keyID || a.AttemptNum <= 0 {
			continue
		}
		if !dbmodel.RelayLogCountedChannelAttempt(a) {
			continue
		}
		m.setArchiveAttempt(a.AttemptNum)
		return
	}
}

// archiveAttemptForLog resolves the attachment attempt number for one persisted
// request row. Explicit dispatch markers (images/raw and chat RelayMetrics) are
// authoritative; the chat→images bridge still marks dispatch unobserved before
// local preparation can fail, so that legacy path keeps its recorded-failure
// confirmation heuristic.
func archiveAttemptForLog(l *upstreamBodyLog, relayLog *dbmodel.RelayLog) int {
	if l != nil {
		// Non-chat paths (images/raw) carry an explicit dispatch marker set at
		// the actual HTTP send boundary. It is authoritative regardless of how
		// the failure text reads: no send -> request-level 0; a real send ->
		// the attempt number that crossed the boundary.
		if l.archive.dispatchChecked && l.archive.logID == 0 {
			if !l.archive.dispatched {
				return 0
			}
			if l.archive.attempt > 0 {
				return l.archive.attempt
			}
			if relayLog != nil {
				if attempt, ok := archiveLastCountedAttempt(relayLog.Attempts); ok {
					return attempt
				}
			}
			return 0
		}
		if l.archive.attempt > 0 {
			if relayLog == nil || archiveAttemptAttributionConfirmed(l.archive.attempt, relayLog.Attempts) {
				return l.archive.attempt
			}
		}
		if l.archive.dispatchChecked && !l.archive.dispatched {
			return 0
		}
	}
	if relayLog == nil {
		return 0
	}
	if attempt, ok := archiveAttemptFromAttempts(relayLog.Attempts); ok {
		return attempt
	}
	if attempt, ok := archiveLastDispatchedFailureAttempt(relayLog.Attempts); ok {
		return attempt
	}
	return 0
}

func archiveAttemptAttributionConfirmed(attemptNum int, attempts []dbmodel.ChannelAttempt) bool {
	if len(attempts) == 0 {
		// Explicit marker without an attempts slice (synthetic callers): keep it.
		return true
	}
	for i := range attempts {
		a := attempts[i]
		if a.AttemptNum != attemptNum {
			continue
		}
		if a.Status == dbmodel.AttemptSuccess {
			return true
		}
		if dbmodel.RelayLogCountedChannelAttempt(a) && archiveAttemptProvesDispatch(a) {
			return true
		}
	}
	return false
}

func archiveLastDispatchedFailureAttempt(attempts []dbmodel.ChannelAttempt) (int, bool) {
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if a.AttemptNum <= 0 || !dbmodel.RelayLogCountedChannelAttempt(a) {
			continue
		}
		if a.Status == dbmodel.AttemptSuccess || archiveAttemptProvesDispatch(a) {
			return a.AttemptNum, true
		}
	}
	return 0, false
}

// archiveAttemptProvesDispatch recognizes a counted failed attempt whose
// recorded message can only have been produced after a real upstream HTTP
// response or after http.Client.Do failed. Local pre-dispatch validation
// errors (including local 400s) carry neither a 2xx response status nor these
// send/upstream prefixes, so they stay request-level attempt 0.
func archiveAttemptProvesDispatch(a dbmodel.ChannelAttempt) bool {
	if a.Status == dbmodel.AttemptSuccess {
		return true
	}
	if a.HTTPStatus >= 200 && a.HTTPStatus < 300 {
		return true
	}
	msg := a.Msg
	if strings.HasPrefix(msg, "Upstream request failed (status ") ||
		strings.HasPrefix(msg, "failed to send ") ||
		strings.HasPrefix(msg, "upstream returned status ") ||
		// sendRequest's response-header budget only fires after dispatchUpstream
		// started the real Do; the attempt really crossed the wire.
		strings.HasPrefix(msg, "upstream did not send response headers") ||
		strings.HasPrefix(msg, "upstream returned no response body") ||
		// Post-header stream deadlines also require a real upstream response.
		strings.HasPrefix(msg, "upstream stream timed out waiting for SSE event") ||
		strings.HasPrefix(msg, "first token timeout (") {
		return true
	}
	// attemptAuditMessage notes written once an upstream response was received.
	return strings.Contains(msg, "upstream HTTP response received; execution unknown") ||
		strings.Contains(msg, "upstream rejected this request (the request was not run upstream)") ||
		strings.Contains(msg, "upstream had already answered: this request was executed upstream before the relay moved on")
}
