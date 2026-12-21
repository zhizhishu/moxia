package balancer

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the handoff itself: a competing unwind cannot give back a settling
// lane, and a stale unwind cannot affect its successor.
func TestCircuitProbeStateSettlementOwnership(t *testing.T) {
	var wins, losses int
	for i := range 64 {
		s := newCircuitProbeScheduler()
		target := CircuitProbeTarget{ChannelID: 17, KeyID: 1, Model: "fixture", Endpoint: "chat"}
		claim := CircuitProbeClaim{ID: int64(i + 1), Target: target}
		s.runs[17] = &probeRun{id: claim.ID, target: target}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var n atomic.Int32
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, _, ok := s.beginSettlement(claim); ok {
					n.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if n.Load() != 1 {
			t.Fatalf("round=%d settlement winners=%d", i, n.Load())
		}
		wins++
		losses += 7
		s.releaseRun(claim, false)
		s.tick(time.Now().Add(probeLaneTimeout))
		if s.runs[17] == nil || !s.runs[17].settling {
			t.Fatal("worker unwind stole settlement")
		}
		s.releaseRun(claim, true)
		if len(s.runs) != 0 {
			t.Fatal("settler leaked lane")
		}
		next := claim
		next.ID++
		s.runs[17] = &probeRun{id: next.ID, target: target}
		s.releaseRun(claim, true)
		s.releaseRun(claim, false)
		other := next
		other.Target.Model = "other"
		if _, _, ok := s.beginSettlement(other); ok || s.runs[17] == nil {
			t.Fatal("wrong identity matched successor")
		}
		s.releaseRun(next, false)
		if len(s.runs) != 0 {
			t.Fatal("unclaimed worker unwind left lane occupied")
		}
		s.runs[17] = &probeRun{id: next.ID, target: target, startedAt: time.Now().Add(-2 * probeLaneTimeout)}
		s.tick(time.Now())
		if len(s.runs) != 0 {
			t.Fatal("timeout failed to retire an active (not settling) lane")
		}
		if _, _, ok := s.beginSettlement(next); ok {
			t.Fatal("late receipt after active timeout was accepted")
		}
	}
	if wins != 64 || losses != 448 {
		t.Fatal("missing ownership witnesses", wins, losses)
	}
}

func TestCircuitProbeStateRiskScheduleAndReceipts(t *testing.T) {
	env := newProbeTestEnv(t)
	const id = 21641
	target := CircuitProbeTarget{ChannelID: id, KeyID: 1, Model: "fixture", Endpoint: "chat"}
	env.routeText(id, 1, target.Model)
	env.openEntry(id, 1, target.Model, "chat", "", 1, 5*time.Second)
	noteProtectionAt(target, 429, time.Minute, true, false, env.clock.now)
	if _, ok := ClaimCircuitProbe(env.clock.now); ok || ConfirmedProbeOutage(target) || len(circuitProbe.runs) != 0 || circuitProbe.global.Used != 0 {
		t.Fatal("risk allocated an automatic lane")
	}
	// Same synthetic circuit, after an explicit reset of the risk state.
	ClearProtection(id)
	noteProtectionAt(target, 503, 0, false, true, env.clock.now)
	env.jitter = func(time.Duration) (time.Duration, bool) { return 7 * time.Second, true }
	env.refresh()
	if _, ok := ClaimCircuitProbe(env.clock.now); ok || !ConfirmedProbeOutage(target) {
		t.Fatal("outage not scheduled for later")
	}
	env.clock.now = env.clock.now.Add(18 * time.Second)
	claim, ok := ClaimCircuitProbe(env.clock.now)
	if !ok || claim.Target.key() != target.key() || circuitProbe.global.Used != 1 {
		t.Fatal("due outage not reserved exactly once", claim, circuitProbe.global)
	}
	if _, dup := ClaimCircuitProbe(env.clock.now); dup {
		t.Fatal("reserved twice")
	}
	history := len(circuitProbe.history[id])
	skips := circuitProbe.channelTotals[id].Skipped
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			CompleteCircuitProbe(claim, CircuitProbeReport{Outcome: "canceled"})
		}()
	}
	close(start)
	wg.Wait()
	CompleteCircuitProbe(claim, CircuitProbeReport{Recovered: true})
	if len(circuitProbe.runs) != 0 || circuitProbe.channelTotals[id].Skipped != skips+1 ||
		len(circuitProbe.history[id]) != history+1 || circuitProbe.global.Recovered != 0 || len(env.runs) != 0 {
		t.Fatal("receipt accounting or lane release", circuitProbe.channelTotals[id], circuitProbe.history[id])
	}
}

func TestCircuitProbeStateSettlementPanicReleasesLane(t *testing.T) {
	s := newCircuitProbeScheduler()
	claim := CircuitProbeClaim{ID: 1, Target: CircuitProbeTarget{ChannelID: 3, KeyID: 1, Model: "fixture"}}
	s.runs[3] = &probeRun{id: 1, target: claim.Target}
	s.cb.Now = func() time.Time { panic("synthetic clock") }
	func() {
		defer func() {
			if recover() != "synthetic clock" {
				t.Fatal("expected injected callback panic")
			}
		}()
		s.complete(claim, CircuitProbeReport{})
	}()
	if len(s.runs) != 0 {
		t.Fatal("panicking settler leaked lane")
	}
}
