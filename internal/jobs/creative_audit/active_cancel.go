package creative_audit

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
)

var errCreativeCanceled = errors.New("creative canceled by operator")

type workID struct {
	item       int64
	generation int
}
type flight struct {
	round  string
	cancel context.CancelCauseFunc
}
type savedRoute struct {
	route relay.CreativeRoute
	until time.Time
}
type controls struct {
	mu     sync.Mutex
	active map[workID]*flight
	routes map[workID]savedRoute
}

func (s *Service) register(parent context.Context, k workID, round string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	h := &flight{round, cancel}
	s.ctrl.mu.Lock()
	if s.ctrl.active == nil {
		s.ctrl.active = make(map[workID]*flight)
	}
	s.ctrl.active[k] = h
	s.ctrl.mu.Unlock()
	return ctx, func() {
		cancel(nil)
		s.ctrl.mu.Lock()
		if s.ctrl.active[k] == h {
			delete(s.ctrl.active, k)
		}
		s.ctrl.mu.Unlock()
	}
}

func (s *Service) cancelMatching(match func(workID, *flight) bool) {
	s.ctrl.mu.Lock()
	calls := map[workID]context.CancelCauseFunc{}
	for k, h := range s.ctrl.active {
		if match(k, h) {
			calls[k] = h.cancel
		}
	}
	s.ctrl.mu.Unlock()
	ctx, stop := context.WithTimeout(context.Background(), creativeCleanupTimeout)
	defer stop()
	for k, c := range calls {
		// A late notification from a canceled generation cannot interrupt a new
		// paid redraw. Reconcile only the narrow stop bit, not the response body.
		pending, err := op.ModelAuditCreativeStopPending(ctx, k.item, k.generation)
		if err == nil && pending {
			c(errCreativeCanceled)
		}
	}
	s.Wake()
}
func (s *Service) CancelItem(id int64) {
	s.cancelMatching(func(k workID, _ *flight) bool { return k.item == id })
}
func (s *Service) CancelRound(id string) {
	s.cancelMatching(func(_ workID, h *flight) bool { return h.round == id })
}
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// The durable queue records authorization and timing, not credentials. If the
// in-memory route witness expires or the process restarts, never choose another.
func (s *Service) retryRoute(k workID, now time.Time) (savedRoute, bool) {
	s.ctrl.mu.Lock()
	defer s.ctrl.mu.Unlock()
	for id, e := range s.ctrl.routes {
		if !e.until.After(now) {
			delete(s.ctrl.routes, id)
		}
	}
	r, ok := s.ctrl.routes[k]
	return r, ok
}
func (s *Service) retainRoute(k workID, r savedRoute) {
	s.ctrl.mu.Lock()
	defer s.ctrl.mu.Unlock()
	if s.ctrl.routes == nil {
		s.ctrl.routes = make(map[workID]savedRoute)
	}
	s.ctrl.routes[k] = r
}
