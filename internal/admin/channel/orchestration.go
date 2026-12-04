package channel

import (
	"context"

	"github.com/zhizhishu/moxia/internal/helper"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/xstrings"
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
	// Same rule as task.SyncModelsTask: automatic/post-save sync never asks a
	// type-7 channel (systemone) for a model list — it only speaks /v1/systemone.
	// The save itself must therefore leave its selected/discovered lists untouched;
	// a manual "refresh models" still tries and reports the upstream's HTTP error.
	if channel.AutoSync && helper.ChannelSupportsAutoModelSync(*channel) {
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
