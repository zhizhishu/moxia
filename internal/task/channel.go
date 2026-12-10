package task

import (
	"context"
	"time"

	"github.com/zhizhishu/moxia/internal/helper"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func ChannelBaseUrlDelayTask() {
	log.Debugf("channel base url delay task started")
	startTime := time.Now()
	defer func() {
		log.Debugf("channel base url delay task finished, update time: %s", time.Since(startTime))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	channels, err := op.ChannelList(ctx)
	if err != nil {
		log.Errorf("failed to list channels: %v", err)
		return
	}
	probeChannelBaseURLDelays(ctx, channels, helper.ChannelBaseUrlDelayUpdate)
}

// probeChannelBaseURLDelays 只探测启用中的渠道：停用渠道的 base_url 不再打外呼（原来
// 连停用渠道也每小时挨个探一遍，白占连接还可能刷出无意义的延迟值）。停用渠道在列表里
// 原样留着，不探测 = 不改写它已有的延迟。
func probeChannelBaseURLDelays(ctx context.Context, channels []model.Channel, probe func(*model.Channel, context.Context)) {
	for i := range channels {
		if !channels[i].Enabled {
			continue
		}
		probe(&channels[i], ctx)
	}
}
