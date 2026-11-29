package requestaudit

import (
	"strings"
	"context"
	"errors"
	"testing"
)

// method_order_test.go — next-1130 第 3 笔的链顺序/短路/未审矩阵（计划 TestRequestAuditMethodOrder）。
// 计数口径：(openai 调用数, decisions 调用数, 是否放行生成) —— 用 mock caller 计数，
// 绝不打真实上游。

type orderFixture struct {
	openaiCalls    int
	decisionsCalls int
	openaiResult   *ModerationResult
	openaiErr      error
	decisionsOut   map[string]float64
	decisionsErr   error
}

func (f *orderFixture) auditor() *Auditor {
	moderation := func(_ context.Context, channelID int, model string, sample []byte) (*ModerationResult, bool, error) {
		f.openaiCalls++
		return f.openaiResult, true, f.openaiErr
	}
	decisions := func(_ context.Context, sc SampleContext, qs []Question) (map[string]float64, bool, error) {
		f.decisionsCalls++
		return f.decisionsOut, true, f.decisionsErr
	}
	return NewAuditor(decisions, moderation)
}

func nlBlockRule() Rule {
	return Rule{ID: "nl", Name: "nl", Enabled: true, Instructions: "q", Action: ActionBlock, Threshold: 0.8}
}

func literalBlockRule() Rule {
	return Rule{ID: "lit", Name: "lit", Enabled: true, Literals: []string{"危险词"}, Action: ActionBlock, Threshold: 0.8}
}

func openAIBlock() *OpenAIConfig {
	return &OpenAIConfig{ChannelID: 70, Model: "omni-moderation-latest"}
}

// 本地规则拦截：(0,0) 且短路——openai/decisions 都不跑。
func TestOrderLocalBlockShortCircuits(t *testing.T) {
	f := &orderFixture{openaiResult: &ModerationResult{}}
	a := f.auditor()
	cfg := &Config{Enabled: true, OpenAI: openAIBlock(), Rules: []Rule{literalBlockRule(), nlBlockRule()}}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("包含危险词的内容"))
	if !out.Blocked {
		t.Fatalf("expected blocked: %+v", out)
	}
	if f.openaiCalls != 0 || f.decisionsCalls != 0 {
		t.Fatalf("calls = (%d,%d), want (0,0)", f.openaiCalls, f.decisionsCalls)
	}
	if len(out.Methods) != 1 || out.Methods[0].Method != MethodLocal {
		t.Fatalf("methods = %+v", out.Methods)
	}
}

// 本地未命中 → OpenAI 拦截：(1,0)，decisions 不跑。
func TestOrderOpenAIBlockShortCircuits(t *testing.T) {
	f := &orderFixture{openaiResult: &ModerationResult{
		Categories:     map[string]bool{"harassment": true},
		CategoryScores: map[string]float64{"harassment": 0.91},
	}}
	a := f.auditor()
	cfg := &Config{Enabled: true, OpenAI: openAIBlock(), Rules: []Rule{nlBlockRule()}}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("clean looking text"))
	if !out.Blocked {
		t.Fatalf("expected blocked: %+v", out)
	}
	if f.openaiCalls != 1 || f.decisionsCalls != 0 {
		t.Fatalf("calls = (%d,%d), want (1,0)", f.openaiCalls, f.decisionsCalls)
	}
	if len(out.Methods) != 1 || out.Methods[0].Method != MethodOpenAI || !out.Methods[0].Blocked {
		t.Fatalf("methods = %+v", out.Methods)
	}
	if len(out.Methods[0].Categories) != 1 || out.Methods[0].Categories[0] != "harassment" {
		t.Fatalf("categories = %v", out.Methods[0].Categories)
	}
}

// OpenAI 放行后决策拦截：(1,1)，block。
func TestOrderDecisionsBlockAfterOpenAIPass(t *testing.T) {
	f := &orderFixture{
		openaiResult: &ModerationResult{CategoryScores: map[string]float64{"harassment": 0.01}},
		decisionsOut: map[string]float64{"nl": 0.95},
	}
	a := f.auditor()
	cfg := &Config{Enabled: true, OpenAI: openAIBlock(), Rules: []Rule{nlBlockRule()}}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("x"))
	if !out.Blocked {
		t.Fatalf("expected blocked: %+v", out)
	}
	if f.openaiCalls != 1 || f.decisionsCalls != 1 {
		t.Fatalf("calls = (%d,%d), want (1,1)", f.openaiCalls, f.decisionsCalls)
	}
	if len(out.Methods) != 2 || out.Methods[0].Method != MethodOpenAI || out.Methods[1].Method != MethodDecisions {
		t.Fatalf("method order = %+v", out.Methods)
	}
}

// 两者放行：(1,1)，不拦。
func TestOrderAllPass(t *testing.T) {
	f := &orderFixture{
		openaiResult: &ModerationResult{CategoryScores: map[string]float64{"harassment": 0.01}},
		decisionsOut: map[string]float64{"nl": 0.1},
	}
	a := f.auditor()
	cfg := &Config{Enabled: true, OpenAI: openAIBlock(), Rules: []Rule{nlBlockRule()}}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("x"))
	if out.Blocked || !out.Audited {
		t.Fatalf("out = %+v", out)
	}
	if f.openaiCalls != 1 || f.decisionsCalls != 1 {
		t.Fatalf("calls = (%d,%d), want (1,1)", f.openaiCalls, f.decisionsCalls)
	}
}

// OpenAI 超时/错误：记「此方法未审」继续 decisions——(1,1) 且整体仍 Audited，
// openai 方法行 Audited=false 带原因；decisions 也拒时整体 fail-open 放行。
func TestOrderOpenAITimeoutContinues(t *testing.T) {
	f := &orderFixture{
		openaiErr:    errors.New("context deadline exceeded"),
		decisionsOut: map[string]float64{"nl": 0.1},
	}
	a := f.auditor()
	cfg := &Config{Enabled: true, OpenAI: openAIBlock(), Rules: []Rule{nlBlockRule()}}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("x"))
	if out.Blocked || !out.Audited {
		t.Fatalf("out = %+v", out)
	}
	if f.openaiCalls != 1 || f.decisionsCalls != 1 {
		t.Fatalf("calls = (%d,%d), want (1,1)", f.openaiCalls, f.decisionsCalls)
	}
	var openaiMethod *MethodOutcome
	for i := range out.Methods {
		if out.Methods[i].Method == MethodOpenAI {
			openaiMethod = &out.Methods[i]
		}
	}
	if openaiMethod == nil || openaiMethod.Audited || openaiMethod.Reason == "" {
		t.Fatalf("openai method = %+v", openaiMethod)
	}
}

// OpenAI 未审 + decisions 也失败：整体未审查 fail-open（放行但 Audited=false）。
func TestOrderAllMethodsFailedFailOpen(t *testing.T) {
	f := &orderFixture{
		openaiErr:    errors.New("timeout"),
		decisionsErr: errors.New("upstream 500"),
	}
	a := f.auditor()
	cfg := &Config{Enabled: true, OpenAI: openAIBlock(), Rules: []Rule{nlBlockRule()}}
	out := a.Audit(context.Background(), cfg, 68, "m", []byte("x"))
	if out.Audited || out.Blocked {
		t.Fatalf("fail-open expected: %+v", out)
	}
	if out.Reason == "" {
		t.Fatal("reason should carry both unaudited causes")
	}
}

// 显式类别阈值：score >= threshold 才命中；未写阈值的类别走 API 标记。
func TestEvaluateModerationThresholds(t *testing.T) {
	categories := map[string]bool{"harassment": false, "hate": true}
	scores := map[string]float64{"harassment": 0.5, "hate": 0.3}
	// harassment 显式阈值 0.4：0.5 >= 0.4 命中（即使 API 标记 false）。
	hits := evaluateModeration(categories, scores, map[string]float64{"harassment": 0.4})
	if len(hits) != 2 {
		t.Fatalf("hits = %v, want harassment(阈值)+hate(标记)", hits)
	}
	// harassment 显式阈值 0.6：不命中；hate 无阈值走标记 true → 命中。
	hits = evaluateModeration(categories, scores, map[string]float64{"harassment": 0.6})
	if len(hits) != 1 || hits[0] != "hate" {
		t.Fatalf("hits = %v", hits)
	}
}

// 提取输入：chat messages 文本拼接、多模态 parts、data URL 图片、超 20MB 图丢弃、
// 非 JSON 原样当文本、12000 runes 截断。
func TestExtractModerationInput(t *testing.T) {
	text, images := extractModerationInput([]byte(`{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"world"}]}`))
	if text != "hello\nworld" || len(images) != 0 {
		t.Fatalf("text=%q images=%d", text, len(images))
	}
	multimodal := `{"messages":[{"role":"user","content":[{"type":"text","text":"看图"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}]}`
	text, images = extractModerationInput([]byte(multimodal))
	if text != "看图" || len(images) != 1 || images[0] != "data:image/png;base64,AAA" {
		t.Fatalf("text=%q images=%v", text, images)
	}
	// http 链接图不收（不二次拉取）。
	withHTTP := `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/y.png"}}]}]}`
	_, images = extractModerationInput([]byte(withHTTP))
	if len(images) != 0 {
		t.Fatalf("http image should be dropped: %v", images)
	}
	// 非 JSON：原样文本。
	text, _ = extractModerationInput([]byte("not json at all"))
	if text != "not json at all" {
		t.Fatalf("text=%q", text)
	}
	// prompt 字段（补全/raw 形状）。
	text, _ = extractModerationInput([]byte(`{"prompt":"draw a pelican"}`))
	if text != "draw a pelican" {
		t.Fatalf("text=%q", text)
	}
}

// 结构化 input：无图纯 string、有图 parts。
func TestBuildModerationAPIInputShape(t *testing.T) {
	if s, ok := buildModerationAPIInput("plain", nil).(string); !ok || s != "plain" {
		t.Fatalf("no-image input should be plain string")
	}
	parts, ok := buildModerationAPIInput("t", []string{"data:image/png;base64,x"}).([]moderationInputPart)
	if !ok || len(parts) != 2 || parts[0].Type != "text" || parts[1].Type != "image_url" {
		t.Fatalf("parts = %#v", parts)
	}
}

// 无 OpenAI 块、无决策渠道：本地规则单跑也能工作（无决策渠道不妨碍前两步）。
func TestLocalOnlyWithoutDecisionsChannel(t *testing.T) {
	f := &orderFixture{}
	a := f.auditor()
	cfg := &Config{Enabled: true, Rules: []Rule{literalBlockRule()}}
	out := a.Audit(context.Background(), cfg, 0, "", []byte("危险词命中"))
	if !out.Blocked {
		t.Fatalf("expected blocked: %+v", out)
	}
	if f.openaiCalls != 0 || f.decisionsCalls != 0 {
		t.Fatalf("calls = (%d,%d)", f.openaiCalls, f.decisionsCalls)
	}
}

// 校验：OpenAI 块缺渠道/缺模型/未知类别/阈值越界都拒；literals+instructions 都空拒。
func TestParseConfigOpenAIValidation(t *testing.T) {
	good := `{"enabled":true,"openai":{"channel_id":70,"model":"omni-moderation-latest"},"rules":[]}`
	if _, err := ParseConfig(good); err != nil {
		t.Fatalf("good cfg rejected: %v", err)
	}
	for name, raw := range map[string]string{
		"no channel":    `{"enabled":true,"openai":{"model":"m"},"rules":[]}`,
		"no model":      `{"enabled":true,"openai":{"channel_id":70},"rules":[]}`,
		"bad category":  `{"enabled":true,"openai":{"channel_id":70,"model":"m","category_thresholds":{"nope":0.5}},"rules":[]}`,
		"bad threshold": `{"enabled":true,"openai":{"channel_id":70,"model":"m","category_thresholds":{"hate":1.5}},"rules":[]}`,
		"empty rule":    `{"enabled":true,"openai":{"channel_id":70,"model":"m"},"rules":[{"id":"x","action":"block","threshold":0.8}]}`,
		"no method":     `{"enabled":true,"rules":[{"id":"x","instructions":"q","action":"block","threshold":0.8}]}`,
	} {
		if _, err := ParseConfig(raw); err == nil {
			t.Fatalf("%s should be rejected", name)
		}
	}
	// literals-only 规则合法；literals 全空串视同没写。
	ok := `{"enabled":true,"openai":{"channel_id":70,"model":"m"},"rules":[{"id":"x","literals":["危险"],"action":"block","threshold":0.8}]}`
	cfg, err := ParseConfig(ok)
	if err != nil || len(cfg.Rules) != 1 || len(cfg.Rules[0].Literals) != 1 {
		t.Fatalf("literals rule: %v %+v", err, cfg)
	}
	// 决策方法单独成立（向后兼容：openai 缺省）。
	legacy := `{"enabled":true,"channel_id":68,"model":"m","rules":[{"id":"x","instructions":"q","action":"block","threshold":0.8}]}`
	if _, err := ParseConfig(legacy); err != nil {
		t.Fatalf("legacy decisions-only cfg rejected: %v", err)
	}
}

// Fusion 15:52 中-4：空输入不得记通过——Audited=false、reason 标 uncovered、无调用数。
func TestChainEmptyInputIsUncovered(t *testing.T) {
	cfg := &Config{
		Enabled: true,
		OpenAI:  &OpenAIConfig{ChannelID: 1, Model: "omni", CategoryThresholds: map[string]float64{"hate": 0.5}},
	}
	caller := func(ctx context.Context, channelID int, model string, sample []byte) (*ModerationResult, bool, error) {
		return nil, false, nil // 模拟提取不到可审内容
	}
	a := NewAuditor(nil, caller)
	outcome := a.Audit(context.Background(), cfg, 1, "m", nil)
	openaiMethod := outcome.Methods[0]
	if openaiMethod.Audited {
		t.Fatalf("empty input must not be audited-pass: %+v", openaiMethod)
	}
	if openaiMethod.Called {
		t.Fatalf("empty input must not count a call")
	}
	if !strings.Contains(openaiMethod.Reason, "uncovered") {
		t.Fatalf("reason must mark uncovered: %q", openaiMethod.Reason)
	}
}

// Fusion 15:52 中-4：显式阈值的类别上游没回分数 → 进 Uncovered，不得当通过。
func TestChainUnscoredCategoryIsUncovered(t *testing.T) {
	cfg := &Config{
		Enabled: true,
		OpenAI:  &OpenAIConfig{ChannelID: 1, Model: "omni", CategoryThresholds: map[string]float64{"hate": 0.5, "self-harm": 0.5}},
	}
	caller := func(ctx context.Context, channelID int, model string, sample []byte) (*ModerationResult, bool, error) {
		return &ModerationResult{
			Categories:      map[string]bool{"hate": false},
			CategoryScores:  map[string]float64{"hate": 0.1}, // self-harm 缺分
		}, true, nil
	}
	a := NewAuditor(nil, caller)
	outcome := a.Audit(context.Background(), cfg, 1, "m", []byte("x"))
	m := outcome.Methods[0]
	if len(m.Uncovered) != 1 || m.Uncovered[0] != "self-harm" {
		t.Fatalf("self-harm must be uncovered: %+v", m.Uncovered)
	}
}

// Fusion 15:52 高-2：Responses input 形状的文本+图片都要提取出来。
func TestExtractResponsesInputShape(t *testing.T) {
	body := []byte(`{"input":[{"role":"user","content":[{"type":"input_text","text":"hello world"},{"type":"input_image","image_url":"data:image/png;base64,AAA"}]}]}`)
	text, images := extractModerationInput(body)
	if !strings.Contains(text, "hello world") {
		t.Fatalf("responses input_text not extracted: %q", text)
	}
	if len(images) != 1 || images[0] != "data:image/png;base64,AAA" {
		t.Fatalf("responses input_image not extracted: %+v", images)
	}
}

// 对象形 input_image（{"image_url":{"url":"data:..."}}）兼容。
func TestExtractResponsesNestedImageURL(t *testing.T) {
	body := []byte(`{"input":[{"role":"user","content":[{"type":"input_image","image_url":{"url":"data:image/png;base64,BBB"}}]}]}`)
	_, images := extractModerationInput(body)
	if len(images) != 1 || images[0] != "data:image/png;base64,BBB" {
		t.Fatalf("nested image url not extracted: %+v", images)
	}
}

// 渠道按方法记账（Fusion 中-6）：openai 行 ChannelID 是 OpenAI 渠道。
func TestChainMethodChannelIDs(t *testing.T) {
	cfg := &Config{
		Enabled: true, ChannelID: 9, Model: "dm",
		OpenAI: &OpenAIConfig{ChannelID: 5, Model: "omni", CategoryThresholds: map[string]float64{"hate": 0.5}},
	}
	caller := func(ctx context.Context, channelID int, model string, sample []byte) (*ModerationResult, bool, error) {
		return &ModerationResult{Categories: map[string]bool{}, CategoryScores: map[string]float64{}}, true, nil
	}
	a := NewAuditor(nil, caller)
	outcome := a.Audit(context.Background(), cfg, 9, "dm", []byte("x"))
	if outcome.Methods[0].ChannelID != 5 {
		t.Fatalf("openai method channel must be 5: %+v", outcome.Methods[0])
	}
	if len(outcome.Methods) > 1 && outcome.Methods[1].ChannelID != 9 {
		t.Fatalf("decisions method channel must be 9: %+v", outcome.Methods[1])
	}
}
