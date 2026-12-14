package balancer

import (
	"fmt"
	"time"
)

// Reports intentionally contain no upstream body. Attributable for a gateway
// failure here means the original body passed the relay's outage allowlist.
func probeRiskStop(report CircuitProbeReport) bool {
	if report.RetryAfter > 0 {
		return true
	}
	switch report.StatusCode {
	case 502, 503, 504:
		return !report.Attributable
	case 0:
		switch report.Outcome {
		case "", "canceled", "skipped":
			return false
		case "timeout", "transport_error":
			return !report.Attributable
		}
	}
	return true
}

func slowProbeDelay(index int) time.Duration {
	return time.Second * [...]time.Duration{30, 60, 120, 300}[min(index, 3)]
}

// Continue a slow series beyond the real request cooldown without lengthening
// that cooldown. A successful business request or a reset removes the series.
func scheduleSlowProbe(t CircuitProbeTarget, now time.Time, index int) {
	protection.Lock()
	defer protection.Unlock()
	p := protection.rows[t.ChannelID]
	if p.risk || (!p.start.IsZero() && p.start.After(now)) {
		return
	}
	p.target, p.seq = t, nextCircuitRevision()
	p.slowAt = now.Add(slowProbeDelay(index))
	protection.rows[t.ChannelID] = p
}

func restCandidate(p channelProtection, now time.Time) (probeCandidate, bool) {
	if p.risk || p.target.KeyID <= 0 || p.target.Model == "" || p.seq == 0 {
		return probeCandidate{}, false
	}
	expiry := p.until
	if !p.slowAt.IsZero() {
		expiry = p.slowAt.Add(time.Minute)
		if now.After(p.slowAt) {
			expiry = now.Add(time.Minute)
		}
	} else if !p.gentle || !expiry.After(now) {
		return probeCandidate{}, false
	}
	return probeCandidate{
		target: p.target, generation: fmt.Sprintf("rest:%d", p.seq), writeSeq: p.seq,
		expiry: expiry, remaining: expiry.Sub(now), duration: p.until.Sub(p.start), slowAt: p.slowAt,
	}, true
}

func appendRestCandidates(candidates []probeCandidate, seen map[string]struct{}, now time.Time) []probeCandidate {
	protection.RLock()
	defer protection.RUnlock()
	for _, p := range protection.rows {
		if c, ok := restCandidate(p, now); ok {
			seen[c.target.key()] = struct{}{}
			candidates = append(candidates, c)
		}
	}
	return candidates
}

func liveRestProbe(target CircuitProbeTarget, now time.Time) (probeLive, bool) {
	p := protectionRow(target.ChannelID)
	c, ok := restCandidate(p, now)
	if !ok || c.target.key() != target.key() {
		return probeLive{}, false
	}
	return probeLive{generation: c.generation, expiry: c.expiry, remaining: c.remaining,
		writeSeq: p.seq, fromRest: true, lastFailure: p.start, tripCount: p.failures}, true
}

func resetProtectionTables() {
	protection.Lock()
	clear(protection.rows)
	clear(protection.caps)
	clear(protection.recentReset)
	protection.Unlock()
	callerGuard.Lock()
	clear(callerGuard.channels)
	callerGuard.Unlock()
}

// Restored circuits and custom holds without failure evidence are not an
// invitation to send requests. Only a classified outage on the same tuple is.
func ConfirmedProbeOutage(t CircuitProbeTarget) bool {
	p := protectionRow(t.ChannelID)
	return !p.risk && !p.start.IsZero() && p.target.key() == t.key()
}
