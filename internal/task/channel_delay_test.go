package task

import (
	"context"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// channel_delay_test.go — base_url 延迟探测只打启用渠道。
//
// 原来的 ChannelBaseUrlDelayTask 对 op.ChannelList 的每一个渠道都调
// helper.ChannelBaseUrlDelayUpdate，停用渠道也每小时被探一遍。这里用假探针钉住：
// 只有 Enabled 的渠道被探，且顺序与列表一致（探测顺序决定日志与更新的先后）。

func TestProbeChannelBaseURLDelaysSkipsDisabledChannels(t *testing.T) {
	channels := []model.Channel{
		{ID: 3, Enabled: true},
		{ID: 5, Enabled: false},
		{ID: 8, Enabled: true},
		{ID: 11, Enabled: false},
		{ID: 13, Enabled: true},
	}
	ctx := context.Background()
	var probed []int
	var gotCtx []context.Context
	probeChannelBaseURLDelays(ctx, channels, func(channel *model.Channel, probeCtx context.Context) {
		probed = append(probed, channel.ID)
		gotCtx = append(gotCtx, probeCtx)
	})
	if !slices.Equal(probed, []int{3, 8, 13}) {
		t.Fatalf("probed channel IDs = %v, want only the enabled ones in list order", probed)
	}
	for i, probeCtx := range gotCtx {
		if probeCtx != ctx {
			t.Fatalf("probe %d got a different context; the task context must be passed through", i)
		}
	}
}

func TestProbeChannelBaseURLDelaysAllDisabledProbesNothing(t *testing.T) {
	probes := 0
	probeChannelBaseURLDelays(context.Background(), []model.Channel{{ID: 1}, {ID: 2}}, func(*model.Channel, context.Context) {
		probes++
	})
	if probes != 0 {
		t.Fatalf("probes = %d, want 0: a disabled list must not touch any base url", probes)
	}
	probeChannelBaseURLDelays(context.Background(), nil, func(*model.Channel, context.Context) {
		probes++
	})
	if probes != 0 {
		t.Fatalf("probes = %d, want 0 for an empty channel list", probes)
	}
}
