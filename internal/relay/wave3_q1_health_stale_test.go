package relay

import (
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestWave3Q1LateOldKeyErrorCannotCooldownOrTripNewGeneration(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	t.Cleanup(func() {
		balancer.ResetScoped(0, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	const modelName = "wave3-q1-stale-cooldown-model"
	ch := dbmodel.Channel{
		Name: "wave3-q1-stale-cooldown", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "old-key-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() { balancer.ResetChannel(ch.ID) })
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || loaded == nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	rev := loaded.ConfigRevision
	nextMaterial := "new-key-B"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key: %v", err)
	}
	newKey := rotated.Keys[0]
	if newKey.CredentialGeneration == oldKey.CredentialGeneration || newKey.ChannelKey != nextMaterial {
		t.Fatalf("rotation did not advance generation: old=%+v new=%+v", oldKey, newKey)
	}
	up429 := newUpstreamError(429, []byte(`{"error":{"message":"rate limited"}}`))
	up503 := newUpstreamError(503, []byte(`{"error":{"message":"temporarily busy"}}`))

	// Sequential path / race winner+loser protection helper with an old-generation
	// key must not install a runtime cooldown or breaker failure on the new key.
	recordProtection(rotated, oldKey.ID, 1, "stale-session", modelName, "chat", "", 429, up429, time.Second, oldKey)
	snap := balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName)
	if snap.RequestFailed != 0 || snap.CooldownRemainingMs != 0 {
		t.Fatalf("stale old-key protection cooled new generation: %+v", snap)
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); tripped {
		t.Fatal("stale old-key protection tripped new generation breaker")
	}

	// Custom cooldown-only decision from the old key must not hold the new key.
	cooldown := errorjudge.Decision{
		RuleID: "custom.old_cooldown", KeyEffect: errorjudge.EffectCooldownKey,
		Cooldown: time.Minute, Reason: "old credential rate limited",
	}
	applyErrorDecisionEffects(cooldown, ch.ID, oldKey.ID, modelName, "chat", "", oldKey, false)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); tripped {
		t.Fatal("stale old-key cooldown decision held new generation")
	}

	// Bypass media/raw helper must also ignore the stale key.
	recordObservedFailureHealth(ch.ID, oldKey, modelName, 503, time.Second, up503)
	snap = balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName)
	if snap.RequestFailed != 0 || snap.CooldownRemainingMs != 0 {
		t.Fatalf("stale old-key bypass health charged new generation: %+v", snap)
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); tripped {
		t.Fatal("stale old-key bypass health tripped new generation breaker")
	}

	// Live generation still receives normal cooldown/hold side effects.
	recordProtection(rotated, newKey.ID, 1, "live-session", modelName, "chat", "", 429, up429, time.Second, newKey)
	snap = balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName)
	if snap.RequestFailed == 0 || snap.CooldownRemainingMs <= 0 {
		t.Fatalf("live generation cooldown was not applied: %+v", snap)
	}
	balancer.ResetScoped(ch.ID, newKey.ID, modelName)
	applyErrorDecisionEffects(cooldown, ch.ID, newKey.ID, modelName, "chat", "", newKey, false)
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); !tripped {
		t.Fatal("live generation custom cooldown was not applied")
	}
	balancer.ResetScoped(ch.ID, newKey.ID, modelName)
	recordObservedFailureHealth(ch.ID, newKey, modelName, 503, time.Second, up503)
	snap = balancer.SnapshotKeyRuntime(ch.ID, newKey.ID, modelName)
	if snap.RequestFailed == 0 || snap.CooldownRemainingMs <= 0 {
		t.Fatalf("live generation bypass cooldown was not applied: %+v", snap)
	}
}
