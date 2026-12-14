package balancer

import "time"

// One in-flight reservation per channel.
type probeRun struct {
	id         int64
	target     CircuitProbeTarget
	generation string
	manual     bool
	startedAt  time.Time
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
