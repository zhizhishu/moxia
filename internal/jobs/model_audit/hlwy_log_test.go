package model_audit

import (
	"strconv"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 汇总日志的 error 列走的是给人看的中文说法，认不出的状态原样保留；这里连落库
// 后的那一行一起验：只改文案、行里还是旧字串的情况必须被抓住。
func TestHlwyRoundSummaryLogUsesChineseStatusText(t *testing.T) {
	ctx := auditTestDB(t)
	// 不落库模式：汇总行留在内存里，测试不必等后台 flusher。
	if err := op.SettingSetString(model.SettingKeyRelayLogKeepEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		execution string
		want      string
	}{
		{model.HlwyExecutionCanceled, "数字习惯采样未完成：已取消"},
		{model.HlwyExecutionTimedOut, "数字习惯采样未完成：超时"},
		{model.HlwyExecutionInterrupted, "数字习惯采样未完成：执行中断"},
		{model.HlwyExecutionFailed, "数字习惯采样未完成：执行失败"},
		{model.HlwyExecutionComplete, ""},
		{"future_status", "数字习惯采样未完成：future_status"},
	}
	for _, tc := range cases {
		// relayLogCache 是全局的：-count=2 时上一轮的行还在，模型名每次唯一才筛得
		// 干净（直接清缓存会踩到同包其他测试的状态）。
		modelName := "hlwy-status-" + strconv.FormatInt(time.Now().UnixNano(), 10) + "-" + tc.execution
		hlwyWriteRoundSummaryLog(ctx,
			&model.ModelAuditResult{Model: modelName, ChannelID: 7, ChannelName: "数字习惯状态"},
			modelName, hlwyRunState{execution: tc.execution}, time.Now(), 3, 11, 7)
		logs, err := op.RelayLogList(ctx, nil, nil, 1, 50,
			&model.RelayLogScope{Endpoint: "hlwy_sampling", Model: modelName})
		if err != nil {
			t.Fatalf("%s: 读汇总日志: %v", tc.execution, err)
		}
		if len(logs) != 1 {
			t.Fatalf("%s: 汇总日志 = %d 条, want 1", tc.execution, len(logs))
		}
		if logs[0].Error != tc.want {
			t.Fatalf("%s: error 列 = %q, want %q", tc.execution, logs[0].Error, tc.want)
		}
		if logs[0].InputTokens != 11 || logs[0].OutputTokens != 7 || logs[0].TotalAttempts != 1 {
			t.Fatalf("%s: 汇总丢了用量或把格次算成重试: %+v", tc.execution, logs[0])
		}
	}
}
