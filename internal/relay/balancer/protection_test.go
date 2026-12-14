package balancer

import (
	"testing"
	"time"
)

func TestSessionQuorumAndScopedRecovery(t *testing.T) {
	newProbeTestEnv(t)
	target := CircuitProbeTarget{ChannelID: 901, KeyID: 1, Model: "m", Endpoint: "chat"}
	fail := func(session string) {
		RecordProtectedFailure(target, 51, session, 503, 0, 0, false, true, 120)
	}
	for range getThresholdForPolicy(failurePolicyForStatus(503, "m")) {
		fail("same")
	}
	if stats := SnapshotKeyRuntime(901, 1, "m"); stats.RequestFailed == 0 || stats.CooldownRemainingMs != 0 {
		t.Fatal("one caller must count as failed without a shared cooldown")
	}
	if tripped, _ := IsTrippedScoped(901, 1, "m", "chat", ""); tripped {
		t.Fatal("one session opened the shared breaker")
	}
	if CallerBackoff(901, 51, "same") <= 0 || CallerBackoff(901, 51, "other") != 0 {
		t.Fatal("caller backoff not isolated")
	}
	fail("other")
	if tripped, _ := IsTrippedScoped(901, 1, "m", "chat", ""); !tripped {
		t.Fatal("a second distinct session did not open the breaker")
	}
	RecordProtectedSuccess(901, 1, "m", "chat", "", 51, "other")
	if CallerBackoff(901, 51, "same") <= 0 {
		t.Fatal("unrelated caller erased the backoff")
	}
	ResetChannel(901)
	if CallerBackoff(901, 51, "same") > 0 {
		t.Fatal("reset did not clear caller backoff")
	}
	now := time.Now()
	noteCallerFailure(901, 1, "a", now)
	if noteCallerFailure(901, 1, "b", now.Add(61*time.Second)) {
		t.Fatal("stale session counted toward quorum")
	}
}

func TestGentleGrowthAndRiskFloor(t *testing.T) {
	env := newProbeTestEnv(t)
	target := CircuitProbeTarget{ChannelID: 902, KeyID: 1, Model: "m", Endpoint: "chat"}
	for _, cap := range []int{0, 120, 300, 900} {
		ClearProtection(902)
		SetChannelRestCap(902, cap)
		for i := 0; i < 10; i++ {
			now := env.clock.now
			noteProtectionAt(target, 503, 0, true, true, now)
			p := protectionRow(902)
			if i < 2 {
				if !p.until.IsZero() {
					t.Fatal("rest before the third failure")
				}
				continue
			}
			want := min(channelRestCap(902), 15*time.Second<<(i-2))
			if got := p.until.Sub(now); got != want {
				t.Fatalf("cap=%d failure=%d: %v, want %v", cap, i+1, got, want)
			}
			env.clock.now = p.until
		}
	}
	SetChannelRestCap(902, 120)
	for _, tc := range []struct {
		status int
		wait   time.Duration
		want   time.Duration
	}{
		{401, 0, 15 * time.Minute}, {403, 0, 15 * time.Minute}, {429, 0, time.Minute},
		{429, 2 * time.Hour, time.Hour}, {500, 0, 5 * time.Minute},
	} {
		ClearProtection(902)
		noteProtectionAt(target, tc.status, tc.wait, true, false, env.clock.now)
		if got := protectionRow(902).until.Sub(env.clock.now); got != tc.want {
			t.Fatalf("risk %d cooldown %v, want %v", tc.status, got, tc.want)
		}
	}
	RecordSuccessScoped(902, 1, "m", "chat", "")
	if ProtectionState(902).State != "ok" {
		t.Fatal("real success did not clear rest")
	}
}

func TestRiskNeverAutoProbesManualAfterReset(t *testing.T) {
	env := newProbeTestEnv(t)
	for i, code := range []int{401, 403, 429, 500, 0} {
		id := 910 + i
		env.routeText(id, 1, "m")
		env.openEntry(id, 1, "m", "chat", "", 1, 0)
		target := CircuitProbeTarget{ChannelID: id, KeyID: 1, Model: "m", Endpoint: "chat"}
		noteProtectionAt(target, code, 0, false, false, env.clock.now)
		if _, ok := ClaimCircuitProbe(env.clock.now); ok || ConfirmedProbeOutage(target) {
			t.Fatalf("automatic claim on risk status %d", code)
		}
		ResetChannel(id)
		target.Diagnostic = true
		if !QueueManualCircuitProbe(target) {
			t.Fatal("manual check after reset not queued")
		}
		claim, ok := ClaimCircuitProbe(env.clock.now)
		if !ok || !claim.Manual || !claim.Target.Diagnostic {
			t.Fatalf("manual after reset = %+v (%v)", claim, ok)
		}
		CompleteCircuitProbe(claim, CircuitProbeReport{Recovered: true})
	}
}

func TestGentleEarlyAdmissionAndFalseRecovery(t *testing.T) {
	env := newProbeTestEnv(t)
	const id = 920
	env.routeText(id, 1, "m")
	target := CircuitProbeTarget{ChannelID: id, KeyID: 1, Model: "m", Endpoint: "chat"}
	SetChannelRestCap(id, 300)
	for range 7 { // 15, 30, 60, 120, 240s
		noteProtectionAt(target, 503, 0, true, true, env.clock.now)
	}
	env.clock.now = env.clock.now.Add(119 * time.Second)
	if _, ok := ClaimCircuitProbe(env.clock.now); ok {
		t.Fatal("probe before half cooldown")
	}
	env.clock.now = env.clock.now.Add(time.Second)
	claim, ok := env.runOnce(CircuitProbeReport{Recovered: true})
	if !ok || !claim.FromRest {
		t.Fatalf("rest probe missing at half cooldown: %+v", claim)
	}
	noteProtectionAt(target, 502, 0, true, true, env.clock.now.Add(time.Minute))
	if !ProbeArithmeticOnly(id) || protectionRow(id).slowAt.IsZero() {
		t.Fatal("false recovery did not switch to slow arithmetic")
	}
	RecordProtectedSuccess(id, 1, "m", "chat", "", 1, "real")
	if ProbeArithmeticOnly(id) || !protectionRow(id).slowAt.IsZero() {
		t.Fatal("a real recovery must clear the false-alive marker")
	}
}

func TestSlowProbeSeriesAndReset(t *testing.T) {
	env := newProbeTestEnv(t)
	env.cfg.MaxStreak = 3
	env.refresh()
	env.routeText(930, 1, "m")
	target := CircuitProbeTarget{ChannelID: 930, KeyID: 1, Model: "m", Endpoint: "chat"}
	for range 3 {
		noteProtectionAt(target, 503, 0, true, true, env.clock.now)
	}
	failure := CircuitProbeReport{Attributable: true, StatusCode: 503, Outcome: "upstream_error"}
	for i := 0; i < 3; i++ {
		if _, ok := env.runOnce(failure); !ok {
			t.Fatalf("no claim at failure %d", i+1)
		}
	}
	for _, delay := range []int{30, 60, 120, 300, 300} {
		if view, ok := env.entryView(930, 1, "m", "chat", ""); !ok || view.Probe.NextInSeconds != delay {
			t.Fatalf("slow series %+v, want %ds", view, delay)
		}
		env.clock.now = env.clock.now.Add(time.Duration(delay) * time.Second)
		if _, ok := env.runOnce(failure); !ok {
			t.Fatal("slow retry did not run")
		}
	}
	ResetScoped(930, 1, "m")
	if probeStreakValue(target.tupleKey()) != 0 || !protectionRow(930).slowAt.IsZero() {
		t.Fatal("reset left the slow series alive")
	}
}
