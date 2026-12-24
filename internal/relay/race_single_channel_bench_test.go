package relay

import (
	"context"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Compare this identical live-path benchmark on the parent and cleanup revisions.
// It measures in-memory candidate preparation and wave selection, not HTTP or binary size.
func BenchmarkM5SingleChannelWave(b *testing.B) {
	ctx := context.Background()
	channel := &dbmodel.Channel{ID: 1455099, Enabled: true, RaceMode: true, RaceKeyConcurrency: 3}
	item := dbmodel.GroupItem{ChannelID: channel.ID, ModelName: "m5-fixture"}
	req := &relayRequest{internalRequest: &model.InternalLLMRequest{Model: item.ModelName}, requestModel: item.ModelName}
	keys := make([]dbmodel.ChannelKey, 8)
	for i := range keys {
		keys[i] = dbmodel.ChannelKey{ID: i + 1, ChannelID: channel.ID, Enabled: true}
	}
	b.ReportAllocs()
	for b.Loop() {
		queue, peers := buildGroupRaceContenders(ctx, req, item, channel, keys, routeGroupResult{}, "chat", nil)
		wave, tail := nextRaceWave(queue, req.metrics)
		applyWaveDelays(wave)
		if peers != 0 || len(wave) != 3 || len(tail) != 5 || wave[0].key.ID != 1 || tail[0].key.ID != 4 {
			b.Fatal("unexpected single-channel wave partition")
		}
	}
}
