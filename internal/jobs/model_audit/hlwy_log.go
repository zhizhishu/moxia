package model_audit

import (
	"context"
	"strconv"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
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

	row.Error = hlwyRoundSummaryError(state.execution)
	if err := op.RelayLogAdd(ctx, row); err != nil {
		log.Warnf("hlwy result %d summary log failed: %v", res.ID, err)
	}
}

// 已知的停止状态写成中文说法；认不出的状态原样保留（fallback），不猜含义。
func hlwyRoundSummaryError(execution string) string {
	switch execution {
	case model.HlwyExecutionComplete:
		return ""
	case model.HlwyExecutionCanceled:
		return "数字习惯采样未完成：已取消"
	case model.HlwyExecutionTimedOut:
		return "数字习惯采样未完成：超时"
	case model.HlwyExecutionInterrupted:
		return "数字习惯采样未完成：执行中断"
	case model.HlwyExecutionFailed:
		return "数字习惯采样未完成：执行失败"
	default:
		return "数字习惯采样未完成：" + execution
	}
}
