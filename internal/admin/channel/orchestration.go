package channel

import (
	"context"

	"github.com/zhizhishu/moxia/internal/helper"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func ImportCSV(ctx context.Context, content []byte, options model.ChannelCSVImportOptions) (model.ChannelCSVImportResult, []model.Channel, error) {
	return op.ChannelImportCSV(ctx, content, options)
}

func Enable(ctx context.Context, id int, enabled bool) error {
	return op.ChannelEnabled(id, enabled, ctx)
}

func EnableWithRevision(ctx context.Context, id int, enabled bool, expected *int) (*model.Channel, error) {
	return op.ChannelEnabledWithRevision(id, enabled, expected, ctx)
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
	// Only explicitly selected names participate in local bookkeeping.
	modelArray := model.ChannelSelectedModelNames(*channel)
	if err := helper.LLMPriceAddToDB(modelArray, ctx); err != nil {
		log.Warnf("failed to add price placeholders for channel %d: %v", channel.ID, err)
	}
	helper.ChannelBaseUrlDelayUpdate(channel, ctx)
}

func SyncEnabledChannels(ctx context.Context) error {
	return op.AccessPlanSyncEnabledChannels(ctx)
}
