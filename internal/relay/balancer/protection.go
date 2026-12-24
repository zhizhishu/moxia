package balancer

import (
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// Rest belongs to a channel, unlike the hard breaker's key/model/endpoint tuple.
// Remember the exact failing tuple for a non-billable recovery check.
type channelProtection struct {
	target                   CircuitProbeTarget
	start, until, recovered  time.Time
	slowAt                   time.Time
	failures, status         int
	seq                      uint64
	risk, gentle, falseAlive bool
	localBusy                bool // risk from temporary capacity, not an explicit provider stop
}

var protection = struct {
	sync.RWMutex
	rows        map[int]channelProtection
	caps        map[int]time.Duration
	recentReset map[int]time.Time
}{
	rows:        make(map[int]channelProtection),
	caps:        make(map[int]time.Duration),
	recentReset: make(map[int]time.Time),
}

const manualProbeResetWindow = 30 * time.Second

func markRecentFaultReset(channelID int) {
	protection.Lock()
	protection.recentReset[channelID] = time.Now().Add(manualProbeResetWindow)
	protection.Unlock()
}

// HasRecentFaultReset reports whether an operator just reset an active fault
// (open breaker, hold, or resting/risk_stop protection) on this channel.
func HasRecentFaultReset(channelID int) bool {
	protection.RLock()
	until := protection.recentReset[channelID]
	protection.RUnlock()
	return until.After(time.Now())
}

// ConsumeRecentFaultReset clears the one-shot post-reset diagnostic window.
func ConsumeRecentFaultReset(channelID int) {
	protection.Lock()
	delete(protection.recentReset, channelID)
	protection.Unlock()
}

// ProtectionProbeTarget returns the active gentle-rest probe target if any.
func ProtectionProbeTarget(channelID int) (CircuitProbeTarget, bool) {
	p := protectionRow(channelID)
	if p.risk || !p.gentle || !p.until.After(time.Now()) || p.target.KeyID <= 0 || p.target.Model == "" {
		return CircuitProbeTarget{}, false
	}
	return p.target, true
}

func SetChannelRestCap(id, sec int) {
	protection.Lock()
	defer protection.Unlock()
	if sec == 0 {
		delete(protection.caps, id)
	} else {
		protection.caps[id] = time.Duration(sec) * time.Second
	}
}

func channelRestCap(id int) time.Duration {
	protection.RLock()
	cap := protection.caps[id]
	protection.RUnlock()
	if cap > 0 {
		return cap
	}
	sec, err := op.SettingGetInt(model.SettingKeyCircuitBreakerMaxCooldown)
	if err != nil || sec <= 0 {
		sec = 120
	}
	return time.Duration(sec) * time.Second
}

func riskCooldown(status, failures int, retryAfter time.Duration) time.Duration {
	var d time.Duration
	switch status {
	case 401, 403:
		d = 15 * time.Minute
	case 429:
		d = min(15*time.Minute, time.Minute<<min(failures-1, 4))
	default:
		d = min(30*time.Minute, 5*time.Minute<<min(failures-1, 3))
	}
	if retryAfter > 0 {
		d = max(d, min(time.Hour, max(time.Minute, retryAfter)))
	}
	return d
}

func protectionRow(id int) channelProtection {
	protection.RLock()
	defer protection.RUnlock()
	return protection.rows[id]
}

func NoteProtectionFailure(t CircuitProbeTarget, status int, retryAfter time.Duration, gentle, outage bool) {
	noteProtectionAt(t, status, retryAfter, gentle, outage, time.Now())
}

func noteProtectionAt(t CircuitProbeTarget, status int, retryAfter time.Duration, gentle, outage bool, now time.Time) {
	noteProtectionEvidenceAt(t, status, retryAfter, gentle, outage, now, false)
}

func noteProtectionEvidenceAt(t CircuitProbeTarget, status int, retryAfter time.Duration, gentle, outage bool, now time.Time, localBusy bool) {
	cap := channelRestCap(t.ChannelID)
	protection.Lock()
	defer protection.Unlock()
	p := protection.rows[t.ChannelID]
	if p.risk && p.until.After(now) && (outage || (localBusy && !p.localBusy)) {
		return // a forced last candidate must not shorten a provider stop
	}
	if p.risk == outage || p.gentle != gentle {
		p.failures = 0
	}
	p.falseAlive = p.falseAlive || (outage && !p.recovered.IsZero() && now.Sub(p.recovered) < 2*time.Minute)
	p.recovered, p.slowAt = time.Time{}, time.Time{}
	if p.falseAlive && outage {
		p.slowAt = now.Add(slowProbeDelay(0))
	}
	p.target, p.start, p.seq = t, now, nextCircuitRevision()
	p.status, p.gentle, p.risk = status, gentle, !outage
	p.localBusy = localBusy
	p.failures++
	switch {
	case p.risk:
		until := now.Add(riskCooldown(status, p.failures, retryAfter))
		if until.After(p.until) {
			p.until = until
		}
	case gentle && p.failures >= 3:
		p.until = now.Add(min(cap, 15*time.Second<<min(p.failures-3, 10)))
	default:
		p.until = time.Time{}
	}
	protection.rows[t.ChannelID] = p
}

func ProtectionState(id int) model.ChannelProtectionView {
	p := protectionRow(id)
	v := model.ChannelProtectionView{State: model.ChannelProtectionOK, Failures: p.failures}
	if p.until.After(time.Now()) {
		v.UntilMs = p.until.UnixMilli()
		if p.risk {
			v.State, v.Reason = model.ChannelProtectionRiskStop, "risk_stop"
		} else if p.gentle {
			v.State, v.Reason = model.ChannelProtectionResting, "temporary_outage"
		}
	}
	return v
}

// At the end of a rest admit one real attempt. A short lease prevents an
// abandoned local attempt from holding the channel permanently.
func AdmitRest(id int) (model.ChannelProtectionView, bool) {
	return admitRest(id, false)
}

// LastCandidateRiskWait leaves the key cooldown and scheduler to pace local
// availability failures. Unknown and explicit provider stops stay channel-wide.
func LastCandidateRiskWait(id int) time.Duration {
	p := protectionRow(id)
	if p.risk && !p.localBusy {
		return max(0, time.Until(p.until))
	}
	return 0
}

func AdmitLastCandidateRest(id int) (model.ChannelProtectionView, bool) {
	return admitRest(id, true)
}

func admitRest(id int, last bool) (model.ChannelProtectionView, bool) {
	protection.Lock()
	defer protection.Unlock()
	p := protection.rows[id]
	now := time.Now()
	if !p.gentle || p.until.IsZero() || (last && (!p.risk || p.localBusy)) {
		return model.ChannelProtectionView{}, true
	}
	if !p.until.After(now) {
		p.until = now.Add(15 * time.Second)
		p.seq = nextCircuitRevision()
		protection.rows[id] = p
		return model.ChannelProtectionView{}, true
	}
	state := model.ChannelProtectionResting
	if p.risk {
		state = model.ChannelProtectionRiskStop
	}
	return model.ChannelProtectionView{State: state, UntilMs: p.until.UnixMilli()}, false
}

func ClearProtection(id int) {
	protection.Lock()
	delete(protection.rows, id)
	protection.Unlock()
	clearCallers(id)
}

func ProbeArithmeticOnly(id int) bool {
	return protectionRow(id).falseAlive
}

func markProbeRecovery(t CircuitProbeTarget, now time.Time, falseAlive bool) {
	protection.Lock()
	defer protection.Unlock()
	if _, changed := protection.rows[t.ChannelID]; !changed {
		protection.rows[t.ChannelID] = channelProtection{target: t, recovered: now, falseAlive: falseAlive}
	}
}

func resetProtectionScope(channelID, keyID int, name string) bool {
	matches := func(key string) bool {
		p, ok := parseCircuitKey(key)
		return ok && p.channelID == channelID && (keyID <= 0 || p.keyID == keyID) && (name == "" || p.model == name)
	}
	cleared := false
	protection.Lock()
	p, ok := protection.rows[channelID]
	if ok && matches(p.target.key()) {
		if p.until.After(time.Now()) || !p.slowAt.IsZero() {
			cleared = true
		}
		delete(protection.rows, channelID)
	}
	protection.Unlock()
	if keyID <= 0 && name == "" || ok && matches(p.target.key()) {
		clearCallers(channelID)
	}
	circuitProbeStreak.Range(func(key, _ any) bool {
		if matches(key.(string)) {
			circuitProbeStreak.Delete(key)
		}
		return true
	})
	s := circuitProbe
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.entries {
		if matches(key) {
			delete(s.entries, key)
			delete(s.trips, key)
		}
	}
	for key := range s.waits {
		if matches(key) {
			delete(s.waits, key)
		}
	}
	return cleared
}
