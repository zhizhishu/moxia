package relay

import (
	"context"
	"errors"
	"testing"

	"github.com/zhizhishu/octopus/internal/relay/requestaudit"
)

// hook 拼装层的判官逻辑：caller 注入 mock，绝不发真实请求（工单红线）。
// 包内 requestaudit_test.go 已覆盖缓存/阈值/24KB/1h 过期，这里补「nil caller
// fail-open」「命中 block」「错误 fail-open」三条端到端判官路径。

func testCfg() *requestaudit.Config {
	return &requestaudit.Config{
		Enabled:   true,
		ChannelID: 68,
		Rules: []requestaudit.Rule{
			{ID: "r1", Name: "n1", Enabled: true, Instructions: "q", Action: requestaudit.ActionBlock, Threshold: 0.8},
		},
	}
}

func TestNilCallerFailsOpen(t *testing.T) {
	out := requestaudit.NewAuditor(nil, nil).Audit(context.Background(), testCfg(), 68, "gpt-6-luna", []byte("x"))
	if out.Audited || out.Blocked {
		t.Fatalf("nil caller must fail open: %+v", out)
	}
}

func TestHighProbabilityBlocks(t *testing.T) {
	a := requestaudit.NewAuditor(func(_ context.Context, sc requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		if sc.ChannelID != 68 || len(qs) != 1 || qs[0].RuleID != "r1" {
			t.Fatalf("caller got sc=%+v qs=%+v", sc, qs)
		}
		if len(sc.Sample) == 0 || len(sc.Sample) > requestaudit.MaxSampleBytes {
			t.Fatalf("bad sample len %d", len(sc.Sample))
		}
		return map[string]float64{"r1": 0.95}, true, nil
	}, nil)
	out := a.Audit(context.Background(), testCfg(), 68, "gpt-6-luna", []byte("bad content"))
	if !out.Blocked || len(out.Findings) != 1 || out.Findings[0].RuleID != "r1" {
		t.Fatalf("expected block: %+v", out)
	}
}

func TestCallerErrorFailsOpen(t *testing.T) {
	a := requestaudit.NewAuditor(func(_ context.Context, sc requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		return nil, false, errors.New("boom")
	}, nil)
	out := a.Audit(context.Background(), testCfg(), 68, "gpt-6-luna", []byte("other"))
	if out.Audited || out.Blocked {
		t.Fatalf("fail-open expected: %+v", out)
	}
}

// Fusion 15:50 阻断的回归：任一方法可用即进链，不再只看决策模型。
// 只开 OpenAI 时 plan 非 nil（调用数 openai=1/decisions=0 的链内行为由
// requestaudit 包的 TestOrderOpenAIBlockShortCircuits 等覆盖）；三者全不可用 = nil。

func TestPlanEntryOpenAIOnlyNotNil(t *testing.T) {
	cfg := &requestaudit.Config{
		Enabled: true,
		Scope:   requestaudit.ScopeGlobal,
		OpenAI:  &requestaudit.OpenAIConfig{ChannelID: 70, Model: "omni-moderation-latest"},
		Rules:   []requestaudit.Rule{},
	}
	if plan := newRequestAuditPlan(cfg, 1); plan == nil {
		t.Fatal("openai-only config must enter the audit chain")
	}
}

func TestPlanEntryLocalLiteralsOnlyNotNil(t *testing.T) {
	cfg := &requestaudit.Config{
		Enabled: true,
		Scope:   requestaudit.ScopeGlobal,
		Rules: []requestaudit.Rule{
			{ID: "r1", Enabled: true, Literals: []string{"危险"}, Action: requestaudit.ActionBlock, Threshold: 0.8},
		},
	}
	if plan := newRequestAuditPlan(cfg, 1); plan == nil {
		t.Fatal("local-literals-only config must enter the audit chain")
	}
}

func TestPlanEntryNothingReadyStillEntersChain(t *testing.T) {
	// 启用但三种方法都不可用（无决策渠道/模型、无 OpenAI 块、无字面规则）：仍进链——
	// 这是旧配置「启用+模型留空」升级而来的形状，审查链必须逐笔记 unaudited/
	// config_incomplete，绝不能静默跳过（用户 11-29 升级裁定 + Fusion 18:01 合成口径）。
	cfg := &requestaudit.Config{
		Enabled: true,
		Scope:   requestaudit.ScopeGlobal,
		Rules: []requestaudit.Rule{
			{ID: "r1", Enabled: true, Instructions: "q", Action: requestaudit.ActionBlock, Threshold: 0.8},
		},
	}
	if plan := newRequestAuditPlan(cfg, 1); plan == nil {
		t.Fatal("no-method-ready legacy config must still enter the chain to record config_incomplete")
	}
}

// 只开 OpenAI 时链内调用计数：openai=1、decisions=0（Hark 15:50 点名补的测试）。
func TestChainOpenAIOnlyCallCounts(t *testing.T) {
	openaiCalls, decisionsCalls := 0, 0
	moderation := func(_ context.Context, channelID int, model string, input requestaudit.ModerationInput) (*requestaudit.ModerationResult, bool, error) {
		openaiCalls++
		return &requestaudit.ModerationResult{
			Categories:     map[string]bool{},
			CategoryScores: map[string]float64{"hate": 0.01},
		}, true, nil
	}
	decisions := func(_ context.Context, sc requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		decisionsCalls++
		return map[string]float64{}, true, nil
	}
	a := requestaudit.NewAuditor(decisions, moderation)
	cfg := &requestaudit.Config{
		Enabled: true,
		OpenAI:  &requestaudit.OpenAIConfig{ChannelID: 70, Model: "omni-moderation-latest"},
		Rules:   []requestaudit.Rule{},
	}
	// 决策渠道 0 / 模型空（OpenAI-only 配置的真实形状）：链内决策阶段不跑。
	out := a.Audit(context.Background(), cfg, 0, "", []byte(`{"input":"hello"}`))
	if !out.Audited || out.Blocked {
		t.Fatalf("out = %+v", out)
	}
	if openaiCalls != 1 || decisionsCalls != 0 {
		t.Fatalf("calls = (openai %d, decisions %d), want (1,0)", openaiCalls, decisionsCalls)
	}
}

// 三者全关（cfg disabled）：零调用（Hark 15:50 点名）。
func TestChainAllOffZeroCalls(t *testing.T) {
	openaiCalls, decisionsCalls := 0, 0
	moderation := func(_ context.Context, channelID int, model string, input requestaudit.ModerationInput) (*requestaudit.ModerationResult, bool, error) {
		openaiCalls++
		return &requestaudit.ModerationResult{}, true, nil
	}
	decisions := func(_ context.Context, sc requestaudit.SampleContext, qs []requestaudit.Question) (map[string]float64, bool, error) {
		decisionsCalls++
		return map[string]float64{}, true, nil
	}
	a := requestaudit.NewAuditor(decisions, moderation)
	cfg := &requestaudit.Config{
		Enabled: false,
		OpenAI:  &requestaudit.OpenAIConfig{ChannelID: 70, Model: "m"},
		Rules: []requestaudit.Rule{
			{ID: "r1", Enabled: true, Instructions: "q", Literals: []string{"x"}, Action: requestaudit.ActionBlock, Threshold: 0.8},
		},
	}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("x"))
	if !out.Audited || out.Blocked {
		t.Fatalf("disabled cfg passes clean: %+v", out)
	}
	if openaiCalls != 0 || decisionsCalls != 0 {
		t.Fatalf("calls = (%d,%d), want (0,0)", openaiCalls, decisionsCalls)
	}
}
