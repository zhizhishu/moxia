package channel

import (
	"context"

	"github.com/zhizhishu/octopus/internal/helper"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"github.com/zhizhishu/octopus/internal/utils/xstrings"
)

func ImportCSV(ctx context.Context, content []byte, options model.ChannelCSVImportOptions) (model.ChannelCSVImportResult, []model.Channel, error) {
	return op.ChannelImportCSV(ctx, content, options)
}

func Enable(ctx context.Context, id int, enabled bool) error {
	return op.ChannelEnabled(id, enabled, ctx)
}

func Delete(ctx context.Context, id int) error {
	return op.ChannelDel(id, ctx)
}

func FetchModels(ctx context.Context, channel model.Channel) ([]string, error) {
	return helper.FetchModels(ctx, channel)
}

// PostProcess handles one changed channel; the handler owns scheduling, iteration
// and the final serialized access-plan reconciliation.
func PostProcess(ctx context.Context, channel *model.Channel) {
	if channel.AutoSync {
		fetchedModels, err := helper.FetchModels(ctx, *channel)
		if err != nil {
			log.Warnf("failed to auto-sync channel %s models after change: %v", channel.Name, err)
		} else {
			discoveredModels := model.NormalizeChannelModelNames(xstrings.TrimCompact(fetchedModels))
			if !sameStringSlice(model.ChannelDiscoveredModelNames(*channel), discoveredModels) {
				updated, err := op.ChannelUpdate(&model.ChannelUpdateRequest{
					ID:               channel.ID,
					DiscoveredModels: &discoveredModels,
				}, ctx)
				if err != nil {
					log.Warnf("failed to persist discovered models for channel %s: %v", channel.Name, err)
				} else {
					channel = updated
				}
			}
		}
	}
	modelArray := model.ChannelSelectedModelNames(*channel)
	helper.LLMPriceAddToDB(modelArray, ctx)
	helper.ChannelBaseUrlDelayUpdate(channel, ctx)
}

func SyncEnabledChannels(ctx context.Context) error {
	return op.AccessPlanSyncEnabledChannels(ctx)
}

func sameStringSlice(left []string, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
