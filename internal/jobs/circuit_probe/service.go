// Package circuit_probe owns the serial circuit-probe execution lane and its
// application operations. Audit priority is supplied by the composition root.
package circuit_probe

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

const tickInterval = 15 * time.Second
const lookupBudget = 5 * time.Second

// Service shares one coalesced wake signal between HTTP enqueue and Run.
// The process-wide balancer scheduler remains the owner of probe admission.
type Service struct {
	wake         chan struct{}
	running      atomic.Bool
	mu           sync.RWMutex
	auditPending func(context.Context) bool
}

// New accepts an optional capacity-one wake channel (nil creates one).
func New(wake chan struct{}) *Service {
	if wake == nil {
		wake = make(chan struct{}, 1)
	}
	if cap(wake) != 1 {
		panic("circuit probe wake channel must have capacity one")
	}
	return &Service{wake: wake}
}

var defaultService = New(nil)

// DefaultService is the instance used by HTTP handlers and the lifecycle manager.
func DefaultService() *Service { return defaultService }

// SetAuditPending injects a quick, due-only audit lookup. The provider owns DB
// error handling (read errors must return false). Wire before serving requests.
func (s *Service) SetAuditPending(pending func(context.Context) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auditPending = pending
}

// Wake never blocks and merges repeated enqueues into one pending tick.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Callbacks bridges the scheduler to application lookups and probe execution.
// Callbacks lacking a context in balancer use a bounded child of ctx.
func (s *Service) Callbacks(ctx context.Context) balancer.CircuitProbeCallbacks {
	return balancer.CircuitProbeCallbacks{
		ResolveTarget: func(t balancer.CircuitProbeTarget) (balancer.CircuitProbeRoute, bool) {
			return ResolveTarget(ctx, t)
		},
		ChannelEnabled: func(id int) bool { return ChannelEnabled(ctx, id) },
		ChannelProbeOverrides: func(id int) balancer.CircuitProbeChannelOverrides {
			return ChannelProbeOverrides(ctx, id)
		},
		AuditPending: func() bool {
			s.mu.RLock()
			pending := s.auditPending
			s.mu.RUnlock()
			return ctx.Err() == nil && pending != nil && pending(ctx)
		},
		RunProbe: runProbe,
	}
}

// Run blocks until cancellation, including completion of any in-flight probe.
// It starts no goroutines; the manager owns cancellation and joining.
func (s *Service) Run(ctx context.Context) error {
	if !s.running.CompareAndSwap(false, true) {
		return fmt.Errorf("circuit probe service already running")
	}
	defer s.running.Store(false)
	if ctx.Err() != nil {
		return nil
	}
	log.Debugf("circuit probe worker started")
	defer log.Debugf("circuit probe worker stopped")
	configure := func() { balancer.ConfigureCircuitProbe(Config(), s.Callbacks(ctx)) }
	configure()
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-s.wake:
		}
		if ctx.Err() != nil {
			return nil
		}
		configure()
		balancer.RunDueCircuitProbes(ctx)
	}
}
