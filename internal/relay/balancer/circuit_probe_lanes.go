package balancer

import "time"

// One in-flight reservation per channel.
type probeRun struct {
	id         int64
	target     CircuitProbeTarget
	generation string
	settling   bool
	manual     bool
	startedAt  time.Time
}

func (s *circuitProbeScheduler) beginSettlement(claim CircuitProbeClaim) (CircuitProbeConfig, CircuitProbeCallbacks, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.runs[claim.Target.ChannelID]
	if run == nil || run.id != claim.ID || run.target.key() != claim.Target.key() || run.settling {
		return CircuitProbeConfig{}, CircuitProbeCallbacks{}, false
	}
	run.settling = true
	return s.cfg, s.cb, true
}

// A worker unwinding before settlement may abandon only an active reservation.
// Once ownership transfers, only the settler's defer may return that lane.
func (s *circuitProbeScheduler) releaseRun(claim CircuitProbeClaim, settling bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.runs[claim.Target.ChannelID]
	if run != nil && run.id == claim.ID && run.target.key() == claim.Target.key() && run.settling == settling {
		delete(s.runs, claim.Target.ChannelID)
	}
}

func (s *circuitProbeScheduler) manualSnapshot() []probeManualRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]probeManualRequest(nil), s.manual...)
}

func (s *circuitProbeScheduler) removeManual(target CircuitProbeTarget) {
	key := target.key()
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.manual[:0]
	for _, queued := range s.manual {
		if queued.target.key() == key {
			continue
		}
		kept = append(kept, queued)
	}
	s.manual = kept
}

func (s *circuitProbeScheduler) dueSnapshot() []probeCandidate {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := make([]probeCandidate, len(s.due))
	copy(snapshot, s.due)
	return snapshot
}

// currentWait 取覆盖该 tuple 的上游等待（不持任何外部锁调用）。
func (s *circuitProbeScheduler) currentWait(now time.Time, channelID, keyID int, model string) (probeWait, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waitLocked(now, channelID, keyID, model)
}
