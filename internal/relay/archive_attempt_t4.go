package relay

import (
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// archiveAttemptForLog resolves the attachment attempt number for one persisted
// request row. Explicit dispatch markers (chat RelayMetrics) are authoritative.
// Images/raw metrics do not carry that marker, and the chat→images bridge marks
// dispatch unobserved before local preparation can still fail, so in those
// cases a failed attempt only keeps its number when its recorded failure proves
// the request really crossed the send/upstream boundary.
func archiveAttemptForLog(l *upstreamBodyLog, relayLog *dbmodel.RelayLog) int {
	if l != nil {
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
		strings.HasPrefix(msg, "upstream returned status ") {
		return true
	}
	// attemptAuditMessage notes written once an upstream response was received.
	return strings.Contains(msg, "upstream HTTP response received; execution unknown") ||
		strings.Contains(msg, "upstream rejected this request (the request was not run upstream)") ||
		strings.Contains(msg, "upstream had already answered: this request was executed upstream before the relay moved on")
}
