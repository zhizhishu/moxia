package relay

import (
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestWave3R3LegacyWildcardHoldRetiredOnRotation(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	const modelName = "wave3-r3-legacy-wildcard-model"
	ch := dbmodel.Channel{
		Name: "wave3-r3-legacy-wildcard", Type: outbound.OutboundTypeOpenAIChat,
		Enabled: true, Model: modelName,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "wave3-r3-legacy-wildcard-A"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() {
		balancer.ResetScoped(ch.ID, 0, "")
		balancer.ResetRuntimeTelemetry()
	})
	loaded, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || len(loaded.Keys) != 1 {
		t.Fatalf("load channel: %v %#v", err, loaded)
	}
	oldKey := loaded.Keys[0]
	balancer.ApplyHold(ch.ID, oldKey.ID, modelName, dbmodel.CircuitRuleScopeChannel, time.Hour, "legacy-channel-hold")
	rev := loaded.ConfigRevision
	nextMaterial := "wave3-r3-legacy-wildcard-B"
	rotated, err := op.ChannelUpdate(&dbmodel.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev,
		KeysToUpdate: []dbmodel.ChannelKeyUpdateRequest{{ID: oldKey.ID, ChannelKey: &nextMaterial}},
	}, ctx)
	if err != nil {
		t.Fatalf("rotate key: %v", err)
	}
	newKey := rotated.Keys[0]
	if tripped, _ := balancer.IsTrippedScoped(ch.ID, newKey.ID, modelName, "chat", ""); tripped {
		t.Fatal("legacy channel-scope wildcard hold leaked across rotation")
	}
	if views := balancer.ListChannelCircuits(ch.ID); len(views) != 0 {
		t.Fatalf("legacy wildcard hold survived rotation: %+v", views)
	}
}
