package handlers

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

func TestHydrateProtectionAttempts(t *testing.T) {
	row := model.RelayLog{Attempts: []model.ChannelAttempt{
		{ChannelID: 1, Status: model.AttemptCircuitBreak},
		{ChannelID: 2, Status: model.AttemptResting},
		{ChannelID: 3, Status: model.AttemptRiskStop},
		{ChannelID: 4, Status: model.AttemptFailed, HTTPStatus: 503},
	}}
	trace := hydrateTraceFromRelayLog(row)
	if len(trace.Tries) != 4 || trace.Tries[3].HTTPStatus != 503 {
		t.Fatalf("lost attempts/status: %+v", trace.Tries)
	}
	for i, want := range []string{"circuit_open", "resting", "risk_stop"} {
		if trace.Tries[i].Status != want {
			t.Fatalf("try %d: %q, want %q", i, trace.Tries[i].Status, want)
		}
	}
	block := hydrateTraceFromRelayLog(model.RelayLog{ErrorCode: "moxia_request_audit_blocked"})
	if block.Status != "blocked" || len(block.Tries) != 0 {
		t.Fatal("an audit block invented an upstream attempt")
	}
}

func TestChannelProtectionListStates(t *testing.T) {
	ch := model.Channel{ID: 93134}
	defer balancer.ResetChannel(ch.ID)
	check := func(want string) {
		t.Helper()
		fillChannelProtection(&ch)
		if ch.Protection.State != want {
			t.Fatalf("protection = %+v, want %q", ch.Protection, want)
		}
	}
	check("ok")
	ch.CircuitTripped = true
	check("tripped")
	ch.CircuitMode = model.CircuitModeGentle
	target := balancer.CircuitProbeTarget{ChannelID: ch.ID, KeyID: 1, Model: "m", Endpoint: "chat"}
	for range 3 {
		balancer.NoteProtectionFailure(target, 503, 0, true, true)
	}
	check("resting")
	balancer.NoteProtectionFailure(target, 403, 0, true, false)
	check("risk_stop")
	ch.CircuitMode = model.CircuitModeDirect
	check("ok")
}
