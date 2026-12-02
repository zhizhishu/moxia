package circuit_probe

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
)

func TestWakeCoalesces(t *testing.T) {
	wake := make(chan struct{}, 1)
	s := New(wake)
	s.Wake()
	s.Wake()
	if len(wake) != 1 {
		t.Fatalf("wake buffer = %d, want one coalesced signal", len(wake))
	}
	<-wake
	s.Wake()
	if len(wake) != 1 {
		t.Fatal("wake was lost after consuming previous signal")
	}
}

func TestAuditPendingInjection(t *testing.T) {
	s := New(nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cb := s.Callbacks(ctx)
	if cb.AuditPending() {
		t.Fatal("unwired audit provider must not yield")
	}
	calls := 0
	s.SetAuditPending(func(got context.Context) bool {
		calls++
		if got != ctx {
			t.Error("audit lookup lost worker cancellation context")
		}
		return true
	})
	if !cb.AuditPending() || calls != 1 {
		t.Fatal("due audits did not reach scheduler callback")
	}
	s.SetAuditPending(func(context.Context) bool { return false })
	if cb.AuditPending() {
		t.Fatal("no due audits must not yield")
	}
	cancel()
	if cb.AuditPending() {
		t.Fatal("canceled worker queried pending audits")
	}
}

func TestDueAuditsYieldAutomaticButNotManual(t *testing.T) {
	balancer.ResetCircuitProbe()
	t.Cleanup(balancer.ResetCircuitProbe)
	const channelID, keyID = 907001, 1
	t.Cleanup(func() { balancer.ResetChannel(channelID) })
	target := balancer.CircuitProbeTarget{ChannelID: channelID, KeyID: keyID, Model: "yield", Endpoint: "chat"}
	balancer.ApplyHoldScoped(channelID, keyID, target.Model, model.CircuitRuleScopeModel, 50*time.Second, "yield-test", "chat", "")
	s := New(nil)
	pending := true
	s.SetAuditPending(func(context.Context) bool { return pending })
	cb := s.Callbacks(t.Context())
	cb.ResolveTarget = func(balancer.CircuitProbeTarget) (balancer.CircuitProbeRoute, bool) {
		return balancer.CircuitProbeRoute{Endpoint: "openai_chat"}, true
	}
	cb.ChannelEnabled = func(int) bool { return true }
	cb.ChannelProbeOverrides = nil
	cb.Jitter = func(remaining time.Duration) (time.Duration, bool) { return remaining, true }
	balancer.ConfigureCircuitProbe(balancer.CircuitProbeConfig{Enabled: true}, cb)
	if _, ok := balancer.ClaimCircuitProbe(time.Now()); ok {
		t.Fatal("automatic probe did not yield to due audits")
	}
	if !balancer.QueueManualCircuitProbe(target) {
		t.Fatal("manual target did not queue")
	}
	claim, ok := balancer.ClaimCircuitProbe(time.Now())
	if !ok || !claim.Manual {
		t.Fatal("manual priority was incorrectly blocked by due audits")
	}
	balancer.CompleteCircuitProbe(claim, balancer.CircuitProbeReport{Outcome: "canceled"})
	// A new hold generation can run automatically once the audit provider clears.
	balancer.ApplyHoldScoped(channelID, keyID, target.Model, model.CircuitRuleScopeModel, 55*time.Second, "yield-test", "chat", "")
	pending = false
	claim, ok = balancer.ClaimCircuitProbe(time.Now())
	if !ok || claim.Manual {
		t.Fatal("automatic lane did not resume after due audits cleared")
	}
	balancer.CompleteCircuitProbe(claim, balancer.CircuitProbeReport{Outcome: "canceled"})
}

func TestRunCanceledDoesNotConfigure(t *testing.T) {
	balancer.ResetCircuitProbe()
	t.Cleanup(balancer.ResetCircuitProbe)
	var calls atomic.Int32
	balancer.ConfigureCircuitProbe(balancer.CircuitProbeConfig{}, balancer.CircuitProbeCallbacks{
		AuditPending: func() bool { calls.Add(1); return false },
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := New(nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("canceled worker reached scheduler")
	}
}

func TestRunRejectsConcurrentOwner(t *testing.T) {
	s := New(nil)
	s.running.Store(true)
	if err := s.Run(t.Context()); err == nil {
		t.Fatal("concurrent service Run must be rejected")
	}
}

func TestDefaultServiceIsShared(t *testing.T) {
	if DefaultService() != DefaultService() {
		t.Fatal("HTTP and manager must receive the same service")
	}
}

func TestRunIdleCancellation(t *testing.T) {
	balancer.ResetCircuitProbe()
	t.Cleanup(balancer.ResetCircuitProbe)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := New(nil)
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("idle circuit worker did not stop")
	}
}
