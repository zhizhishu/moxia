package relay

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// fix/channel-success-count：渠道 request_success 每次成功只能 +1。
// 修复前普通链 attempt 成功分支（relay.go）和竞速赢家分支（race.go）各 +1，
// RelayMetrics.Save 又统一 +1，面板翻倍。记账唯一出口是 Save。

func TestChannelSuccessCountNormalChainCountsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)

	up := newGateUpstream(t, http.StatusOK, 0)
	channel := dbmodel.Channel{
		Name:     "succ-count-normal",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    "succ-count-normal-model",
		BaseUrls: []dbmodel.BaseUrl{{URL: up.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "succ-normal-key"}},
		Priority: 1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	before := op.StatsChannelGet(channel.ID)
	code, body, _ := doGateChatRequest("succ-count-normal-model")
	if code != http.StatusOK {
		t.Fatalf("request must succeed, got %d: %s", code, body)
	}
	after := op.StatsChannelGet(channel.ID)

	if delta := after.RequestSuccess - before.RequestSuccess; delta != 1 {
		t.Errorf("normal chain success: channel request_success delta = %d, want exactly 1", delta)
	}
	if delta := after.OutputToken - before.OutputToken; delta != 1 {
		t.Errorf("normal chain success: channel output_token delta = %d, want exactly 1 (tokens counted once)", delta)
	}
}

func TestChannelSuccessCountRaceWinnerCountsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)

	up := newGateUpstream(t, http.StatusOK, 0)
	channel := dbmodel.Channel{
		Name:     "succ-count-race",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    "succ-count-race-model",
		RaceMode: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: up.URL}},
		Keys: []dbmodel.ChannelKey{
			{Enabled: true, ChannelKey: "succ-race-key-1"},
			{Enabled: true, ChannelKey: "succ-race-key-2"},
		},
		Priority: 1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	before := op.StatsChannelGet(channel.ID)
	code, body, _ := doGateChatRequest("succ-count-race-model")
	if code != http.StatusOK {
		t.Fatalf("race request must succeed, got %d: %s", code, body)
	}
	after := op.StatsChannelGet(channel.ID)

	if delta := after.RequestSuccess - before.RequestSuccess; delta != 1 {
		t.Errorf("race winner success: channel request_success delta = %d, want exactly 1", delta)
	}
	// 赢家渠道的 token 只按赢家那一次计（输家被 raced_out 取消，不出 token）。
	if delta := after.OutputToken - before.OutputToken; delta != 1 {
		t.Errorf("race winner success: channel output_token delta = %d, want exactly 1 (tokens counted once)", delta)
	}
}
