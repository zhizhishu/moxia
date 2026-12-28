package assistant

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func setupEvidenceTest(t *testing.T) context.Context {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "assistant_evidence_test.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	return context.Background()
}

func evidenceLinesText(ev Evidence) string {
	return ev.Title + "\n" + strings.Join(ev.Lines, "\n")
}

func evidenceAllText(ev Evidence) string {
	return evidenceLinesText(ev) + "\n" + ev.Sample
}

func evidenceRequireContains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("expected text to contain %q, got:\n%s", part, text)
		}
	}
}

func evidenceRequireAbsent(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(text, part) {
			t.Fatalf("expected text not to contain %q, got:\n%s", part, text)
		}
	}
}

func TestEvidenceBuildContextScopeWhitelist(t *testing.T) {
	ctx := setupEvidenceTest(t)

	for _, scope := range []string{"", "unknown", "NONE", " overview", "overview ", "audit-record", "system"} {
		if _, err := BuildContext(ctx, scope, 0, false); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("scope %q: got %v, want ErrInvalidScope", scope, err)
		}
	}
	for _, tc := range []struct {
		scope         string
		recordID      uint
		includeSample bool
	}{
		{scope: "overview", recordID: 1},
		{scope: "audit", recordID: 2},
		{scope: "channels", recordID: 3},
		{scope: "prompts", recordID: 4},
		{scope: "detection", recordID: 5},
		{scope: "logs", recordID: 6},
		{scope: "none", recordID: 7},
		{scope: "overview", includeSample: true},
		{scope: "audit", includeSample: true},
		{scope: "channels", includeSample: true},
		{scope: "prompts", includeSample: true},
		{scope: "detection", includeSample: true},
		{scope: "logs", includeSample: true},
		{scope: "none", includeSample: true},
	} {
		if _, err := BuildContext(ctx, tc.scope, tc.recordID, tc.includeSample); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("scope=%q id=%d sample=%v: got %v, want ErrInvalidScope",
				tc.scope, tc.recordID, tc.includeSample, err)
		}
	}
	for _, include := range []bool{false, true} {
		if _, err := BuildContext(ctx, "audit_record", 0, include); !errors.Is(err, ErrRecordNotFound) {
			t.Fatalf("audit_record id=0 sample=%v: got %v, want ErrRecordNotFound", include, err)
		}
		if _, err := BuildContext(ctx, "audit_record", 42, include); !errors.Is(err, ErrRecordNotFound) {
			t.Fatalf("missing audit_record sample=%v: got %v, want ErrRecordNotFound", include, err)
		}
	}

	ev, err := BuildContext(ctx, "none", 0, false)
	if err != nil {
		t.Fatalf("none: %v", err)
	}
	if ev.Title == "" || len(ev.Lines) == 0 || ev.Sample != "" {
		t.Fatalf("unexpected none evidence: %+v", ev)
	}
	evidenceRequireContains(t, evidenceAllText(ev), "仅问答", "未读取站点记录")
}

func TestEvidenceAuditSummary(t *testing.T) {
	ctx := setupEvidenceTest(t)
	at := time.Now().UTC().Add(-time.Hour)
	rows := []model.RequestAuditRecord{
		{
			ID: 3001, CreatedAt: at, Method: "decisions", Called: true, Verdict: "block",
			RulesHit: "rule-hot", MaxScore: 0.9, Cost: 0.25, CostState: "platform",
			InputTokens: 10, OutputTokens: 5, SampleText: "secret sample should not appear",
		},
		{
			ID: 3002, CreatedAt: at, Method: "decisions", Called: true, Verdict: "pass",
			RulesHit: "rule-cold", Cost: 0.125, CostState: "platform_estimated",
		},
		{
			ID: 3003, CreatedAt: at, Method: "openai", Called: true, Verdict: "pass",
			Cost: 0.5, CostState: "platform", InputTokens: 7, OutputTokens: 2,
		},
		{
			ID: 3004, CreatedAt: at, Method: "local", Called: false, Verdict: "observe",
			RulesHit: "rule-hot", CostState: "platform_zero",
		},
		{
			ID: 3005, CreatedAt: at, PolicyEvent: model.PolicyEventReplayBlocked, Verdict: "block",
			CostState: "platform", Reason: "identical content replay blocked locally", SampleText: "policy secret sample",
		},
		{
			ID: 3006, CreatedAt: time.Now().UTC().AddDate(0, 0, -10), Method: "decisions",
			Called: true, Verdict: "block", RulesHit: "rule-old", Cost: 999, CostState: "platform",
		},
	}
	for i := range rows {
		if err := op.RequestAuditRecordCreate(ctx, rows[i]); err != nil {
			t.Fatalf("create audit record %d: %v", rows[i].ID, err)
		}
	}

	ev, err := BuildContext(ctx, "audit", 0, false)
	if err != nil {
		t.Fatalf("audit evidence: %v", err)
	}
	if ev.Sample != "" {
		t.Fatalf("audit summary must not include sample: %q", ev.Sample)
	}
	text := evidenceAllText(ev)
	evidenceRequireContains(t, text,
		"近 7 天审查：调用 3 次（决策 2、OpenAI 1、本地运行 1、回复拦截 0、配置不完整 0）",
		"审查结果：拦截 2 次，预警 2 次",
		"审查费用：平台承担 $0.8750（其中估算 $0.1250；未定价 0 次，口径未知 0 次）",
		"拦截阶段：本地 0、OpenAI 0、决策 1、回复 0、政策 1",
		"命中规则：rule-hot（命中 2 次，拦截 1 次）；rule-cold（命中 1 次，拦截 0 次）",
	)
	evidenceRequireAbsent(t, text, "rule-old", "999", "secret sample", "policy secret sample", "SELECT", "request_audit_records")
}

func TestEvidenceOverviewAndChannels(t *testing.T) {
	ctx := setupEvidenceTest(t)
	ch1 := model.Channel{
		Name: "主渠道", Type: 0, Enabled: true,
		BaseUrls: []model.BaseUrl{{URL: "https://secret-upstream.example.com/v1"}},
		Keys:     []model.ChannelKey{{ChannelKey: "sk-channel-secret-123456", Enabled: true}},
	}
	if err := op.ChannelCreate(&ch1, ctx); err != nil {
		t.Fatalf("create channel 1: %v", err)
	}
	ch2 := model.Channel{Name: "备用渠道", Type: 0, Enabled: false}
	if err := op.ChannelCreate(&ch2, ctx); err != nil {
		t.Fatalf("create channel 2: %v", err)
	}
	total := model.StatsTotal{
		ID: 1,
		StatsMetrics: model.StatsMetrics{
			RequestSuccess: 10, RequestFailed: 2, InputCost: 1.5, OutputCost: 0.5,
		},
	}
	today := model.StatsDaily{
		Date: time.Now().Format("20060102"),
		StatsMetrics: model.StatsMetrics{
			RequestSuccess: 3, RequestFailed: 1, InputCost: 0.25, OutputCost: 0.125,
		},
	}
	channelStats := model.StatsChannel{
		ChannelID:    ch1.ID,
		StatsMetrics: model.StatsMetrics{RequestSuccess: 7, RequestFailed: 1},
	}
	if err := db.GetDB().WithContext(ctx).Create(&total).Error; err != nil {
		t.Fatalf("create total stats: %v", err)
	}
	if err := db.GetDB().WithContext(ctx).Create(&today).Error; err != nil {
		t.Fatalf("create daily stats: %v", err)
	}
	if err := db.GetDB().WithContext(ctx).Create(&channelStats).Error; err != nil {
		t.Fatalf("create channel stats: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("refresh caches: %v", err)
	}

	overview, err := BuildContext(ctx, "overview", 0, false)
	if err != nil {
		t.Fatalf("overview evidence: %v", err)
	}
	overviewText := evidenceAllText(overview)
	evidenceRequireContains(t, overviewText,
		"站点累计：请求 12 次（成功 10，失败 2），费用 $2.0000",
		"今日请求：请求 4 次（成功 3，失败 1），费用 $0.3750",
		"渠道：共 2 个，启用 1 个，停用 1 个",
	)

	channels, err := BuildContext(ctx, "channels", 0, false)
	if err != nil {
		t.Fatalf("channels evidence: %v", err)
	}
	channelsText := evidenceAllText(channels)
	evidenceRequireContains(t, channelsText,
		"渠道：共 2 个（启用 1，停用 1）",
		"运行保护：正常 1 个，熔断中 0 个，风险停用 0 个，保护性休息 0 个",
		"渠道累计请求：成功 7 次，失败 1 次",
		"需关注渠道（1 个）：",
		"备用渠道：已停用",
	)
	evidenceRequireAbsent(t, channelsText, "secret-upstream.example.com", "sk-channel-secret", "SELECT", "channels")
}

func TestEvidencePromptsAndDetection(t *testing.T) {
	ctx := setupEvidenceTest(t)
	rules := []model.PromptRule{
		{
			Name: "规则一", Enabled: true, Text: "SECRET PROMPT BODY sk-rulebodysecret123",
			Position: model.PromptRulePositionBefore, PlanMode: model.PromptRulePlanModeAll,
			ChannelMode: model.PromptRuleChannelModeAll, ModelMode: model.PromptRuleModelModeAll,
			Audience: model.PromptAudienceAll, Sort: 1,
		},
		{
			Name: "规则二", Enabled: false, Text: "ANOTHER SECRET BODY",
			Position: model.PromptRulePositionAfter, PlanMode: model.PromptRulePlanModeSelected,
			PlanIDs: []int{1}, ChannelMode: model.PromptRuleChannelModeExclude, ChannelIDs: []int{2},
			ModelMode: model.PromptRuleModelModeSelected, Models: []string{"gpt-*"},
			Audience: model.PromptAudienceAdminOnly, Sort: 2,
		},
	}
	if err := db.GetDB().WithContext(ctx).Create(&rules).Error; err != nil {
		t.Fatalf("create prompt rules: %v", err)
	}
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	jobs := []model.ModelAuditJob{
		{
			ID: 5001, ChannelName: "主渠道", Status: model.AuditJobDone, Total: 3, Finished: 3,
			Kind: model.AuditKindProbe, Trigger: "manual", CreatedAt: created, OptionsJSON: "SECRET OPTIONS",
		},
		{
			ID: 5002, Status: model.AuditJobRunning, Total: 2, Finished: 1,
			Kind: model.AuditKindHlwy, Trigger: "schedule", CreatedAt: created.Add(time.Hour), OptionsJSON: "SECRET OPTIONS 2",
		},
		{
			ID: 5003, ChannelName: "渠道X", Status: model.AuditJobQueued, Total: 1, Finished: 0,
			Kind: model.AuditKindDrift, Trigger: "custom", CreatedAt: created.Add(2 * time.Hour),
		},
	}
	if err := db.GetDB().WithContext(ctx).Create(&jobs).Error; err != nil {
		t.Fatalf("create audit jobs: %v", err)
	}

	prompts, err := BuildContext(ctx, "prompts", 0, false)
	if err != nil {
		t.Fatalf("prompts evidence: %v", err)
	}
	promptText := evidenceAllText(prompts)
	evidenceRequireContains(t, promptText,
		"提示词规则：共 2 条（启用 1，停用 1）",
		"规则一：启用，前置注入，受众全部，作用域全部",
		"规则二：停用，后置注入，受众仅管理员，作用域限定方案、排除指定渠道、限定模型",
		"仅展示规则元数据，不包含规则正文。",
	)
	evidenceRequireAbsent(t, promptText, "SECRET PROMPT BODY", "sk-rulebodysecret123", "ANOTHER SECRET BODY", "SELECT")

	detection, err := BuildContext(ctx, "detection", 0, false)
	if err != nil {
		t.Fatalf("detection evidence: %v", err)
	}
	detectionText := evidenceAllText(detection)
	evidenceRequireContains(t, detectionText,
		"检测任务：共 3 个",
		"任务 #5003：排队中，进度 0/1，漂移检查，其他触发方式，渠道 渠道X，创建于 2026-01-02",
		"任务 #5002：检测中，进度 1/2，基准对照，定时触发，渠道 未指定渠道，创建于 2026-01-02",
		"任务 #5001：已完成，进度 3/3，模型检测，手动触发，渠道 主渠道，创建于 2026-01-02",
		"仅展示任务元数据，不包含检测报告与错误原文。",
	)
	evidenceRequireAbsent(t, detectionText, "SECRET OPTIONS", "SELECT", "error_msg")
	if strings.Index(detectionText, "任务 #5003") > strings.Index(detectionText, "任务 #5001") {
		t.Fatalf("recent jobs must be listed newest first:\n%s", detectionText)
	}
}

func TestEvidenceLogsSummary(t *testing.T) {
	ctx := setupEvidenceTest(t)
	now := time.Now().Unix()
	logs := []model.RelayLog{
		{
			ID: 9001, Time: now - 60, TotalAttempts: 1,
			RequestContent: "SECRET REQUEST BODY", ResponseContent: "SECRET RESPONSE BODY",
		},
		{ID: 9002, Time: now - 120, TotalAttempts: 2},
		{
			ID: 9003, Time: now - 180, Error: "upstream error sk-logsecret123 https://user:pass@example.com",
			ErrorCode: "upstream_error", ErrorStatus: 502,
		},
		{ID: 9004, Time: now - 48*3600, TotalAttempts: 1},
	}
	if err := db.GetDB().WithContext(ctx).Create(&logs).Error; err != nil {
		t.Fatalf("create relay logs: %v", err)
	}

	ev, err := BuildContext(ctx, "logs", 0, false)
	if err != nil {
		t.Fatalf("logs evidence: %v", err)
	}
	text := evidenceAllText(ev)
	evidenceRequireContains(t, text,
		"近 24 小时请求：共 3 条（成功 1，预警 1，错误 1）",
		"日志落库：已开启",
		"累计丢弃 0 条",
		"未读取请求或响应正文",
	)
	evidenceRequireAbsent(t, text,
		"SECRET REQUEST BODY", "SECRET RESPONSE BODY", "sk-logsecret123",
		"user:pass", "example.com", "upstream error", "SELECT",
	)
}
