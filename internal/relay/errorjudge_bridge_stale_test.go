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

func TestLateOldKeyHealthCallbackCannotDisableOrRebuildNewGeneration(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	ch := dbmodel.Channel{
		Name: "stale-health-channel", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: "stale-health-model",
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "old-key-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() { balancer.ResetChannel(ch.ID) })
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %+v", err, loaded)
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

	// A late failure from a request dispatched with oldKey (generation 1) arrives
	// after the key was replaced: it must not disable the channel, hard-disable the
	// replacement key, or install a hold on the new generation.
	late := errorjudge.Decision{
		RuleID: "custom.disable_after_auth", KeyEffect: errorjudge.EffectDisableKey,
		ChannelEffect: errorjudge.EffectDisableChannel, Cooldown: time.Minute,
		Reason: "old credential rejected",
	}
	applyErrorDecisionEffects(late, ch.ID, oldKey.ID, "stale-health-model", "chat", "", oldKey, false)
	current, err := op.ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatalf("reload channel: %v", err)
	}
	if !current.Enabled || current.ConfigRevision != rotated.ConfigRevision {
		t.Fatalf("late old-key callback changed channel: enabled=%v rev=%d want enabled=true rev=%d", current.Enabled, current.ConfigRevision, rotated.ConfigRevision)
	}
	if len(current.Keys) != 1 || !current.Keys[0].Enabled || current.Keys[0].ChannelKey != nextMaterial || current.Keys[0].CredentialGeneration != newKey.CredentialGeneration {
		t.Fatalf("late old-key callback changed replacement key: %+v", current.Keys)
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, oldKey.ID, "stale-health-model", "chat", ""); tripped {
		t.Fatal("late old-key callback rebuilt a hold for the retired generation")
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, "stale-health-model", "chat", ""); tripped {
		t.Fatal("late old-key callback rebuilt a hold for the replacement key")
	}

	// The live generation's verdict still applies normally.
	live := errorjudge.Decision{
		RuleID: "custom.disable_current", KeyEffect: errorjudge.EffectCooldownKey,
		ChannelEffect: errorjudge.EffectDisableChannel, Cooldown: time.Minute,
		Reason: "current credential rejected",
	}
	applyErrorDecisionEffects(live, ch.ID, newKey.ID, "stale-health-model", "chat", "", newKey, false)
	current, err = op.ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatalf("reload channel after current verdict: %v", err)
	}
	if current.Enabled {
		t.Fatal("current generation verdict must still be able to disable the channel")
	}
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, "stale-health-model", "chat", ""); !tripped {
		t.Fatal("current generation custom hold was not applied")
	}
}
