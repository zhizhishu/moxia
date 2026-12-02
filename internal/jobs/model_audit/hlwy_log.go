package model_audit

import (
	"context"
	"strconv"
	"time"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

// One summary per round, not per sample. Tokens are summed; costs remain relay's
// responsibility. Slots are not relay retries and must not inflate severity.
func hlwyWriteRoundSummaryLog(ctx context.Context, res *model.ModelAuditResult, upstreamModel string,
	state hlwyRunState, startedAt time.Time, slots, inputTokens, outputTokens int) {
	if res == nil {
		return
	}
	src := "model_test"
	row := model.RelayLog{
		RequestEndpoint: "hlwy_sampling", RequestSource: &src,
		RequestModelName: res.Model, ActualModelName: upstreamModel,
		ChannelId: res.ChannelID, ChannelName: res.ChannelName,
		InputTokens: inputTokens, OutputTokens: outputTokens,
		UseTime: int(time.Since(startedAt).Milliseconds()), TotalAttempts: 1,
		RequestContent: "hlwy 采样汇总：整轮 " + strconv.Itoa(slots) + " 格",
	}
	if state.execution != model.HlwyExecutionComplete {
		row.Error = "hlwy 采样未完成：" + state.execution
	}
	if err := op.RelayLogAdd(ctx, row); err != nil {
		log.Warnf("hlwy result %d summary log failed: %v", res.ID, err)
	}
}
