package modeltest

// U3 第 2 片：出站准备只剩 relay.PrepareProbeOutbound 一份。
//
// 原先直接单测 modelTestOutboundAdapter / modelTestOutboundBaseURL 的用例改从这里取
// 整份准备产物：断言的是 testChannelKey 真正会发出去的适配器、URL 与 body，而不是
// 另写一份选型实现（第二份实现正是 U3 要删掉的东西）。

import (
	"context"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/relay"
)

// prepareProbeOutboundForTest 按检测链路的同一口径组一份出站准备：内部请求仍由
// internalRequest 建（题目与端点形状），渠道取第一把 Key，端点先归一化。
func prepareProbeOutboundForTest(t *testing.T, channel *dbmodel.Channel, endpoint, upstreamModel string) (relay.PreparedProbeOutbound, error) {
	t.Helper()
	normalized, err := normalizeEndpoint(endpoint)
	if err != nil {
		t.Fatalf("normalizeEndpoint(%q): %v", endpoint, err)
	}
	key := dbmodel.ChannelKey{Enabled: true, ChannelKey: "sk-test"}
	if len(channel.Keys) > 0 {
		key = channel.Keys[0]
	}
	runner := &modelRunner{request: dbmodel.ModelTestRequest{Endpoint: endpoint, Prompt: "共用准备 fixture"}}
	return relay.PrepareProbeOutbound(context.Background(), channel, key, upstreamModel, normalized.inbound, runner.internalRequest(upstreamModel), relay.ProbeOutboundShape{})
}
