package relay

import "time"

// One timer for all running requests. Its wakeup only inspects rows that
// actually accumulated a throttled tail. All timer/map operations use stateMu.
var (
	liveTailDue   = make(map[*RequestState]time.Time)
	liveTailTimer *time.Timer
	liveTailNext  time.Time
)

func queueLiveTailLocked(s *RequestState, delay time.Duration) {
	deadline := time.Now().Add(delay)
	liveTailDue[s] = deadline
	armLiveTailLocked(deadline)
}

func armLiveTailLocked(deadline time.Time) {
	if liveTailTimer != nil && !deadline.Before(liveTailNext) {
		return
	}
	if liveTailTimer != nil {
		liveTailTimer.Stop()
	}
	liveTailNext = deadline
	liveTailTimer = time.AfterFunc(time.Until(deadline), func() {
		stateMu.Lock()
		defer stateMu.Unlock()
		if liveTailTimer == nil || !liveTailNext.Equal(deadline) {
			return
		}
		liveTailTimer = nil
		now := time.Now()
		for s, due := range liveTailDue {
			if now.Before(due) {
				armLiveTailLocked(due)
				continue
			}
			delete(liveTailDue, s)
			p := s.progress
			p.mu.Lock()
			dirty := p.dirty && !p.frozen
			p.dirty = false
			if dirty {
				p.published = now
			}
			p.mu.Unlock()
			if dirty && stateRequests[s.ID] == s && s.Status == "running" {
				publishStateLocked(s)
			}
		}
	})
}
