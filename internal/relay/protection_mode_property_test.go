package relay

import (
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

func TestProtectionModeStateModel(t *testing.T) {
	for _, tc := range []struct {
		code  int
		wait  time.Duration
		class ProtectionClass
	}{
		{401, 0, protectionRisk}, {403, 0, protectionRisk}, {429, 0, protectionRisk},
		{503, time.Second, protectionRisk}, {502, 0, protectionOutage},
		{503, 0, protectionOutage}, {504, 0, protectionOutage},
	} {
		if got := classifyProtection(tc.code, nil, tc.wait); got != tc.class {
			t.Fatalf("code=%d wait=%s: %v", tc.code, tc.wait, got)
		}
	}
	var directPass, gentleRest, standardTrip, riskFloor int
	for i, mode := range []string{model.CircuitModeStandard, model.CircuitModeGentle, model.CircuitModeDirect} {
		ch := model.Channel{ID: 61510 + i, CircuitMode: mode, MaxRestSeconds: 300}
		balancer.ResetChannel(ch.ID)
		t.Cleanup(func() { balancer.ResetChannel(ch.ID) })
		const name = "fixture"
		record := func(caller string, status int) {
			recordProtection(&ch, 1, 23, caller, name, "chat", "", status, nil, 0)
		}
		target := balancer.CircuitProbeTarget{ChannelID: ch.ID, KeyID: 1, Model: name, Endpoint: "chat"}
		for step := 1; step <= 32; step++ {
			record("same", 503)
			state, _ := restDecision(&ch, 23, "same")
			switch mode {
			case model.CircuitModeDirect:
				view := balancer.ProtectionState(ch.ID)
				if state != "" || view.State != model.ChannelProtectionOK || view.Failures != 0 || balancer.ConfirmedProbeOutage(target) {
					t.Fatalf("direct step=%d suspended: %+v", step, view)
				}
				directPass++
			case model.CircuitModeGentle:
				if (state != "") != (step >= 3) {
					t.Fatalf("gentle step=%d state=%s", step, state)
				}
				if step == 3 {
					gentleRest++
				}
			case model.CircuitModeStandard:
				if tripped, _ := balancer.IsTrippedScoped(ch.ID, 1, name, "chat", ""); tripped {
					t.Fatalf("single standard caller suspended shared circuit at %d", step)
				}
			}
		}
		if mode == model.CircuitModeStandard {
			record("independent", 503)
			if tripped, _ := balancer.IsTrippedScoped(ch.ID, 1, name, "chat", ""); !tripped {
				t.Fatal("missing independent-caller positive control")
			}
			standardTrip++
		}
		if mode == model.CircuitModeDirect {
			continue
		}
		minimumStop := time.Now().Add(15 * time.Minute).UnixMilli()
		record("same", 403)
		stop := balancer.ProtectionState(ch.ID)
		if stop.UntilMs < minimumStop {
			t.Fatalf("mode=%s risk floor was capped: until=%d minimum=%d", mode, stop.UntilMs, minimumStop)
		}
		ch.MaxRestSeconds = 120
		for range 4 {
			record("same", 504)
			view := balancer.ProtectionState(ch.ID)
			if stop.State != model.ChannelProtectionRiskStop || view.UntilMs < stop.UntilMs ||
				view.State != model.ChannelProtectionRiskStop || balancer.ConfirmedProbeOutage(target) {
				t.Fatalf("mode=%s risk stop shortened or became probeable: %+v -> %+v", mode, stop, view)
			}
			riskFloor++
		}
		balancer.RecordProtectedSuccess(ch.ID, 1, name, "chat", "", 23, "same")
		if view := balancer.ProtectionState(ch.ID); view.State != model.ChannelProtectionOK {
			t.Fatal("success did not clear stopped state", view)
		}
	}
	if directPass != 32 || gentleRest != 1 || standardTrip != 1 || riskFloor != 8 {
		t.Fatal("missing mode witnesses", directPass, gentleRest, standardTrip, riskFloor)
	}
}
