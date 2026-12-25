package relay

import (
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// rememberArchiveAttemptIfDispatched pins the attempt number of a real upstream
// dispatch on the request's archive meta. A later local/undispatched failure
// resets attemptDispatchAt but must not lose this earlier attribution.
func (ra *relayAttempt) rememberArchiveAttemptIfDispatched(dispatched bool) {
	if ra == nil || ra.metrics == nil || ra.metrics.archive.policy == nil || !dispatched {
		return
	}
	if ra.iter == nil {
		return
	}
	attempts := ra.iter.Attempts()
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].AttemptNum > 0 {
			ra.metrics.setArchiveAttempt(attempts[i].AttemptNum)
			return
		}
	}
}

func (m *RelayMetrics) rememberLastArchiveAttempt(attempts []dbmodel.ChannelAttempt) {
	if m == nil || m.archive.policy == nil {
		return
	}
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].AttemptNum > 0 {
			m.setArchiveAttempt(attempts[i].AttemptNum)
			return
		}
	}
}

func (m *RelayMetrics) rememberDispatchedLoserArchiveAttempts(attempts []dbmodel.ChannelAttempt, start int, results []racerResult) {
	if m == nil || m.archive.policy == nil {
		return
	}
	idx := start
	last := 0
	for _, res := range results {
		if res.channel == nil {
			continue
		}
		if idx >= len(attempts) {
			break
		}
		a := attempts[idx]
		idx++
		if res.canceled || res.gateSkipped || res.err == errRescuePlanRevoked {
			continue
		}
		if res.preparedAttempt == nil || res.preparedAttempt.metrics == nil {
			continue
		}
		rm := res.preparedAttempt.metrics
		if rm.attemptDispatchAt.IsZero() && !rm.attemptDispatchUnobserved {
			continue
		}
		if a.AttemptNum > 0 {
			last = a.AttemptNum
		}
	}
	if last > 0 {
		m.setArchiveAttempt(last)
	}
}

// beginArchiveCaptureWithPolicyAtEntry snapshots the entry archive policy for
// metrics owners that have no preallocated log ID (images/raw). It mirrors
// RelayMetrics.beginArchiveCaptureWithPolicy without the LogID > 0 gate.
func (l *upstreamBodyLog) beginArchiveCaptureWithPolicyAtEntry(p *op.ArchivePolicy, userID, apiKeyID int) {
	if l == nil {
		return
	}
	if p == nil || !p.Enabled {
		l.archive = archiveCaptureMeta{snapshotted: true}
		return
	}
	l.archive = archiveCaptureMeta{
		policy:      p,
		userID:      userID,
		apiKeyID:    apiKeyID,
		snapshotted: true,
		lifecycle:   newArchiveCaptureLifecycle(),
	}
	archiveCaptureBegins.Add(1)
}

func (m *imagesRelayMetrics) beginArchiveCaptureWithPolicy(p *op.ArchivePolicy) {
	if m == nil {
		return
	}
	m.upstreamBodyLog.beginArchiveCaptureWithPolicyAtEntry(p, m.UserID, m.APIKeyID)
}

func (m *rawProtocolRelayMetrics) beginArchiveCaptureWithPolicy(p *op.ArchivePolicy) {
	if m == nil {
		return
	}
	m.upstreamBodyLog.beginArchiveCaptureWithPolicyAtEntry(p, m.UserID, m.APIKeyID)
}
