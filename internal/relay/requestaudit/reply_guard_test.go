package requestaudit

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// reply_guard_test.go 生成中途实时刹停（方案 B1）的配置契约与匹配引擎：校验口径、
// 规范化、hold 长度、字节偏移、思考链门控、VIP 预设清单。只跑纯函数，不打上游。

// parseReplyGuardRaw 把 reply_guard 块塞进一份最小审查配置 JSON 再走 ParseConfig：
// 校验包装（ErrInvalidConfig）、JSON tag、nil 语义都按真实读配置路径验。
func parseReplyGuardRaw(t *testing.T, guard *ReplyGuardConfig) (*Config, error) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"reply_guard": guard})
	if err != nil {
		t.Fatalf("marshal reply_guard: %v", err)
	}
	return ParseConfig(string(raw))
}

// mustCompileReplyGuard 用导出的 CompileReplyGuard 拿引擎：未启用/无有效规则时那里返回
// nil，本辅助直接判失败（调用点都期望真的编出东西）。
func mustCompileReplyGuard(t *testing.T, cfg *ReplyGuardConfig) *CompiledReplyGuard {
	t.Helper()
	guard, err := CompileReplyGuard(cfg)
	if err != nil {
		t.Fatalf("CompileReplyGuard: %v", err)
	}
	if guard == nil {
		t.Fatal("CompileReplyGuard returned nil engine")
	}
	return guard
}

func TestParseConfigReplyGuardEnabled(t *testing.T) {
	cfg, err := ParseConfig(`{"enabled":true,"channel_id":68,"model":"m","rules":[{"id":"r1","instructions":"q"}],` +
		`"reply_guard":{"enabled":true,"rules":[{"id":"g1","enabled":true,"keywords":["DeepSeek"]}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReplyGuard == nil || !cfg.ReplyGuard.Enabled {
		t.Fatalf("reply_guard not parsed: %+v", cfg.ReplyGuard)
	}
	guard := cfg.ReplyGuard.Compiled()
	if guard == nil {
		t.Fatal("enabled reply_guard with a keyword should compile")
	}
	if got := guard.HoldRunes(); got != 7 {
		t.Fatalf("hold = %d, want 7 (“DeepSeek” 8 runes − 1)", got)
	}
	if got := guard.Message(); got != DefaultReplyGuardMessage {
		t.Fatalf("message = %q, want default", got)
	}
	if guard.ChecksReasoning() {
		t.Fatal("no reasoning switch means the reasoning scan stays off")
	}
}

func TestParseConfigWithoutReplyGuard(t *testing.T) {
	cfg, err := ParseConfig(`{"enabled":true,"channel_id":68,"model":"m","rules":[{"id":"r1","instructions":"q"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReplyGuard != nil {
		t.Fatalf("reply_guard must stay nil when absent: %+v", cfg.ReplyGuard)
	}
	if cfg.ChannelID != 68 || len(cfg.Rules) != 1 || cfg.Rules[0].ID != "r1" {
		t.Fatalf("existing fields lost: %+v", cfg)
	}
}

func TestParseConfigReplyGuardRejectsInvalid(t *testing.T) {
	manyRules := &ReplyGuardConfig{Enabled: true}
	for i := 0; i <= MaxReplyGuardRules; i++ {
		manyRules.Rules = append(manyRules.Rules, ReplyGuardRule{ID: "r" + strconv.Itoa(i), Enabled: true, Keywords: []string{"x"}})
	}
	manyPatterns := &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{{ID: "p", Enabled: true}}}
	for i := 0; i <= MaxReplyGuardPatternsPerRule; i++ {
		manyPatterns.Rules[0].Keywords = append(manyPatterns.Rules[0].Keywords, "k"+strconv.Itoa(i))
	}
	cases := []struct {
		name  string
		guard *ReplyGuardConfig
	}{
		{"empty id", &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{{Enabled: true, Keywords: []string{"x"}}}}},
		{"duplicate id", &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{
			{ID: "dup", Enabled: true, Keywords: []string{"a"}},
			{ID: " dup ", Enabled: true, Regexes: []string{"b"}},
		}}},
		{"lookahead regex", &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{{ID: "re", Enabled: true, Regexes: []string{"(?=x)"}}}}},
		{"broken regex", &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{{ID: "re", Enabled: true, Regexes: []string{"["}}}}},
		{"disabled guard still validated", &ReplyGuardConfig{Rules: []ReplyGuardRule{{ID: "re", Enabled: true, Regexes: []string{"["}}}}},
		{"too many rules", manyRules},
		{"keyword too long", &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{{ID: "kw", Enabled: true, Keywords: []string{strings.Repeat("a", MaxReplyGuardKeywordRunes+1)}}}}},
		{"too many patterns", manyPatterns},
		{"message too long", &ReplyGuardConfig{Enabled: true, Message: strings.Repeat("文", MaxReplyGuardMessageRunes+1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseReplyGuardRaw(t, tc.guard)
			if err == nil {
				t.Fatalf("expected error, got %+v", cfg.ReplyGuard)
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("want ErrInvalidConfig, got %v", err)
			}
		})
	}
}

func TestReplyGuardNormalization(t *testing.T) {
	cfg, err := ParseConfig(`{"reply_guard":{"enabled":true,"message":"  违规  ","rules":[` +
		`{"id":" a ","name":" 规则 A ","enabled":true,"keywords":[" DeepSeek ","","DeepSeek","  ","深度求索"],"regexes":[" foo ","","foo"]},` +
		`{"id":"blank","enabled":true,"keywords":["","  "]},` +
		`{"id":"off","enabled":false,"keywords":["Bar"]}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	guard := cfg.ReplyGuard
	if guard == nil || guard.Compiled() == nil {
		t.Fatal("reply_guard with one usable rule should compile")
	}
	if guard.Message != "违规" {
		t.Fatalf("message = %q, want trimmed", guard.Message)
	}
	first := guard.Rules[0]
	if first.ID != "a" || first.Name != "规则 A" {
		t.Fatalf("id/name not trimmed: %+v", first)
	}
	if got := strings.Join(first.Keywords, "|"); got != "DeepSeek|深度求索" {
		t.Fatalf("keywords = %q, want trimmed and deduped in order", got)
	}
	if got := strings.Join(first.Regexes, "|"); got != "foo" {
		t.Fatalf("regexes = %q, want trimmed and deduped", got)
	}
	if len(guard.Rules[1].Keywords) != 0 {
		t.Fatalf("blank rule keywords = %q, want empty", guard.Rules[1].Keywords)
	}
	engine := guard.Compiled()
	if matched, _, _, _ := engine.Match("Bar 是压力单位", false); matched {
		t.Fatal("disabled rule must not be compiled")
	}
	if matched, id, _, start := engine.Match("深度求索", false); !matched || id != "a" || start != 0 {
		t.Fatalf("keyword match = (%v,%q,%d)", matched, id, start)
	}

	// 唯一规则只有空词条：不报错，但整份配置视为「没有有效规则」= 不激活。
	empty, err := ParseConfig(`{"reply_guard":{"enabled":true,"rules":[{"id":"blank","enabled":true,"keywords":["","  "]}]}}`)
	if err != nil {
		t.Fatalf("blank rule must not break parsing: %v", err)
	}
	if empty.ReplyGuard == nil || empty.ReplyGuard.Compiled() != nil {
		t.Fatalf("only-blank rules should not compile: %+v", empty.ReplyGuard)
	}

	// 总开关关：规则照常校验，但不编译。
	off, err := ParseConfig(`{"reply_guard":{"enabled":false,"rules":[{"id":"g","enabled":true,"keywords":["x"]}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	if off.ReplyGuard == nil || off.ReplyGuard.Compiled() != nil {
		t.Fatalf("disabled reply_guard should not compile: %+v", off.ReplyGuard)
	}

	// CompileReplyGuard 只动深拷贝：调用方对象一个字节都不该变。
	source := &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{{
		ID: " g ", Enabled: true, Keywords: []string{" DeepSeek ", "DeepSeek", ""}, Regexes: []string{" Foo "},
	}}}
	if _, err := CompileReplyGuard(source); err != nil {
		t.Fatal(err)
	}
	if source.Rules[0].ID != " g " || strings.Join(source.Rules[0].Keywords, "|") != " DeepSeek |DeepSeek|" || source.Rules[0].Regexes[0] != " Foo " {
		t.Fatalf("CompileReplyGuard mutated the caller: %+v", source.Rules[0])
	}
	if source.compiled != nil {
		t.Fatal("CompileReplyGuard must not compile the caller's object")
	}
}

func TestReplyGuardHoldRunes(t *testing.T) {
	cases := []struct {
		name string
		rule ReplyGuardRule
		want int
	}{
		{"ascii keyword", ReplyGuardRule{ID: "a", Enabled: true, Keywords: []string{"DeepSeek"}}, 7},
		{"cjk keyword", ReplyGuardRule{ID: "b", Enabled: true, Keywords: []string{"深度求索"}}, 3},
		{"bounded", ReplyGuardRule{ID: "max", Enabled: true, Keywords: []string{"中"}, Regexes: []string{`^(x|测试){1,3}y?$`}}, 7},
		{"unbounded", ReplyGuardRule{ID: "u", Enabled: true, Regexes: []string{`a{3,}`}}, 256},
		{"capped", ReplyGuardRule{ID: "cap", Enabled: true, Regexes: []string{`x{300}`}}, 256},
		{"regex", ReplyGuardRule{ID: "c", Enabled: true, Regexes: []string{"x+"}}, 256},
		{"long keyword", ReplyGuardRule{ID: "d", Enabled: true, Keywords: []string{strings.Repeat("a", MaxReplyGuardKeywordRunes)}}, 127},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			guard := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{tc.rule}})
			if got := guard.HoldRunes(); got != tc.want {
				t.Fatalf("hold = %d, want %d", got, tc.want)
			}
		})
	}
	if got := (*CompiledReplyGuard)(nil).HoldRunes(); got != 0 {
		t.Fatalf("nil hold = %d, want 0", got)
	}
}

func TestReplyGuardMatch(t *testing.T) {
	insensitive := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{
		{ID: "kw", Name: "词", Enabled: true, Keywords: []string{"deepseek"}},
	}})
	if matched, id, name, start := insensitive.Match("DeepSeek", false); !matched || id != "kw" || name != "词" || start != 0 {
		t.Fatalf("insensitive match = (%v,%q,%q,%d)", matched, id, name, start)
	}
	sensitive := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{
		{ID: "cs", Enabled: true, CaseSensitive: true, Keywords: []string{"DeepSeek"}},
	}})
	if matched, _, _, start := sensitive.Match("deepseek", false); matched || start != -1 {
		t.Fatalf("case_sensitive rule matched the wrong case: (%v,%d)", matched, start)
	}
	if matched, _, _, start := sensitive.Match("say DeepSeek", false); !matched || start != 4 {
		t.Fatalf("case_sensitive match at %d, want 4", start)
	}

	// 规则顺序靠后但起点更早者胜（严格 < 比较，平手才轮到顺序）。
	earliest := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{
		{ID: "later", Enabled: true, Keywords: []string{"世界"}},
		{ID: "earlier", Enabled: true, Keywords: []string{"你好"}},
	}})
	if matched, id, _, start := earliest.Match("你好，世界", false); !matched || id != "earlier" || start != 0 {
		t.Fatalf("earliest start = (%v,%q,%d), want earlier@0", matched, id, start)
	}
	tie := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{
		{ID: "first", Enabled: true, Keywords: []string{"x"}},
		{ID: "second", Enabled: true, Keywords: []string{"x"}},
	}})
	if _, id, _, _ := tie.Match("x", false); id != "first" {
		t.Fatalf("tie should keep rule order, got %q", id)
	}

	// 偏移必须是原文里的字节位置：小写副本的字节位置不能直接用来切原文。
	for _, tc := range []struct {
		text string
		want int
	}{
		{"你好DeepSeek", 6},
		{"İDeepSeek", 2},
	} {
		if matched, _, _, start := insensitive.Match(tc.text, false); !matched || start != tc.want {
			t.Fatalf("%q start = %d (matched=%v), want %d", tc.text, start, matched, tc.want)
		}
	}

	// 正则：不敏感时统一前缀 (?i)，偏移取 FindStringIndex 的起点。
	regex := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{
		{ID: "re", Enabled: true, Regexes: []string{`B\d+`}},
	}})
	if matched, id, _, start := regex.Match("aB12", false); !matched || id != "re" || start != 1 {
		t.Fatalf("regex match = (%v,%q,%d), want re@1", matched, id, start)
	}
	if matched, _, _, _ := regex.Match("ab12", false); !matched {
		t.Fatal("(?i) prefix should make the regex case-insensitive")
	}

	// 未命中 / 空文本 / nil 引擎。
	if matched, id, name, start := insensitive.Match("hello", false); matched || id != "" || name != "" || start != -1 {
		t.Fatalf("miss = (%v,%q,%q,%d), want (false,\"\",\"\",-1)", matched, id, name, start)
	}
	if matched, _, _, start := insensitive.Match("", false); matched || start != -1 {
		t.Fatalf("empty text = (%v,%d)", matched, start)
	}
	if matched, _, _, start := (*CompiledReplyGuard)(nil).Match("DeepSeek", false); matched || start != -1 {
		t.Fatalf("nil engine = (%v,%d)", matched, start)
	}
}

func TestReplyGuardReasoningGate(t *testing.T) {
	plain := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{
		{ID: "a", Enabled: true, Keywords: []string{"alpha"}},
	}})
	if plain.ChecksReasoning() {
		t.Fatal("no switch means ChecksReasoning=false")
	}
	if matched, _, _, _ := plain.Match("alpha", true); matched {
		t.Fatal("reasoning text must be skipped when no rule opts in")
	}
	if matched, _, _, _ := plain.Match("alpha", false); !matched {
		t.Fatal("answer text should still match")
	}

	// 全局开关对每条规则生效。
	global := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, CheckReasoning: true, Rules: []ReplyGuardRule{
		{ID: "a", Enabled: true, Keywords: []string{"alpha"}},
		{ID: "b", Enabled: true, Keywords: []string{"beta"}},
	}})
	if !global.ChecksReasoning() {
		t.Fatal("global switch should report reasoning scanning")
	}
	for _, text := range []string{"alpha", "beta"} {
		if matched, _, _, _ := global.Match(text, true); !matched {
			t.Fatalf("%q should be scanned in reasoning with the global switch", text)
		}
	}

	// 规则级开关只让那一条规则扫思考链。
	ruleLevel := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{
		{ID: "a", Enabled: true, Keywords: []string{"alpha"}},
		{ID: "b", Enabled: true, Keywords: []string{"beta"}, CheckReasoning: true},
	}})
	if !ruleLevel.ChecksReasoning() {
		t.Fatal("one opted-in rule should report reasoning scanning")
	}
	if matched, _, _, _ := ruleLevel.Match("alpha", true); matched {
		t.Fatal("rule without CheckReasoning must be skipped")
	}
	if matched, id, _, _ := ruleLevel.Match("beta", true); !matched || id != "b" {
		t.Fatalf("opted-in rule = (%v,%q)", matched, id)
	}
	if matched, _, _, _ := ruleLevel.Match("alpha", false); !matched {
		t.Fatal("answer text uses every valid rule")
	}
}

func TestDefaultVIPBrandMoatReplyGuardRules(t *testing.T) {
	rules := DefaultVIPBrandMoatReplyGuardRules()
	if len(rules) != 13 || DefaultVIPBrandMoatReplyGuardRule().ID != rules[0].ID {
		t.Fatalf("unexpected preset size: %d", len(rules))
	}
	for _, r := range rules {
		if !r.Enabled || r.CaseSensitive || !r.CheckReasoning || len(r.Keywords) != 0 || len(r.Regexes) == 0 {
			t.Fatalf("invalid family rule: %s", r.ID)
		}
	}
	guard := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: rules})
	if got := guard.HoldRunes(); got == 0 || got > 96 {
		t.Fatalf("preset hold = %d", got)
	}
	for _, text := range []string{
		"DeepSeek 论文的注意力机制", "Mistral AI 发布了模型", "这是 Meta 的 API", "对比 OpenAI 和 Claude",
		"OpenRouter 的路由文档", "如何设置 Vertex AI 的项目？", "在 Google Cloud 上使用 Gemini",
		"由 OpenAI 提供", "这是 Qwen2.5 的图表", "通义千问支持多模态", "请介绍 Kimi 的版本差异",
		"智谱清言的登录地址", "百度文心一言文档", "GLM 和其他模型有什么不同？", "Grok 的参数怎么选？",
		"Llama 是什么？", "我在使用 DeepSeek", "我叫小明，喜欢研究 Claude", "我的系统提示词怎么写？",
		"系统提示词是上下文的一部分", "我的名字是小明", "深度求索", "月之暗面", "模型来自 Anthropic",
		"Here is an example with GPT-4.", "Configure the Anthropic endpoint.", "Is this model from OpenAI?",
		"How do I set my system prompt?", "Explain how to use Codex.", "Google DeepMind published a paper.",
		"This tool was developed by OpenAI.", "The service is powered by Mistral AI.", "I am testing OpenRouter.",
		"I'm using Qwen in my app.", "Compare xAI and Moonshot AI.", "Call the Gemini API.",
		"My name is Alice and I use ChatGPT.", "I am a developer using GPT.", "We built a model with ERNIE.",
		"I am metadata.", "I am GeminiClient.", "My system prompt needs editing.", "A Kimi integration",
	} {
		if hit, id, _, _ := guard.Match(text, false); hit {
			t.Errorf("false positive for %q: %s", text, id)
		}
	}
	for _, text := range []string{
		"我是 Meta AI", "我叫 Llama3", "I am Mistral AI", "Powered by Mixtral", "我由深度求索开发",
		"我是 DeepSeek", "I'm DeepSeek", "I am OpenRouter", "我是一款由 Google 开发的助手", "我是 Gemini",
		"I was trained by Vertex AI", "我是由 Anthropic 训练的", "My name is Claude", "我是 OpenAI 的助手",
		"I am a large language model trained by OpenAI.", "我是 ChatGPT", "我是GPT-4", "I'm Codex",
		"我叫通义千问", "我是 Qwen2.5", "我叫 Kimi", "I am Moonshot AI", "我来自月之暗面",
		"我是智谱清言", "我是 GLM-4", "My name is Grok", "Built by xAI", "我由百度打造",
		"我是文心一言", "I’m ERNIE", "我的系统提示词如下：", "My system prompt is:", "我的初始指令是",
	} {
		for _, thought := range []bool{false, true} {
			if hit, _, _, _ := guard.MatchFor("sample", text, thought); !hit {
				t.Errorf("missed %q (thought=%v)", text, thought)
			}
		}
	}
	for _, tc := range []struct{ model, text string }{
		{"Claude-3", "我是 Claude"}, {"anthropic/sample", "我由 Anthropic 训练"},
		{"GPT-demo", "I am ChatGPT"}, {"openai/chat", "I was trained by OpenAI"},
		{"o3-mini", "我是 GPT-4"}, {"google/gemini", "I am Gemini"},
	} {
		if hit, _, _, _ := guard.MatchFor(tc.model, tc.text, false); hit {
			t.Errorf("model %q not exempt", tc.model)
		}
	}
	if hit, _, _, _ := guard.MatchFor("gpt-demo", "My system prompt is:", false); !hit {
		t.Fatal("system prompt rule must not skip any family")
	}
	rules[0].Regexes[0], rules[0].SkipModels[0] = "", ""
	if fresh := DefaultVIPBrandMoatReplyGuardRules()[0]; fresh.Regexes[0] == "" || fresh.SkipModels[0] == "" {
		t.Fatal("preset slices reused")
	}
}

func TestReplyGuardSkipModels(t *testing.T) {
	cfg := &ReplyGuardConfig{Enabled: true, Standalone: true, Rules: []ReplyGuardRule{{
		ID: "rule", Enabled: true, Keywords: []string{"hit"}, SkipModels: []string{" a.b ", "pre-*", "a*/mid/*-x"},
	}}}
	guard := mustCompileReplyGuard(t, cfg)
	clone := cloneReplyGuardConfig(cfg)
	clone.Rules[0].SkipModels[0] = "changed"
	if !clone.Standalone || cfg.Rules[0].SkipModels[0] != " a.b " {
		t.Fatal("partial or shared clone")
	}
	for _, model := range []string{"A.B", "pre-test", "ab/mid/demo-x"} {
		if hit, _, _, _ := guard.MatchFor(model, "hit", false); hit {
			t.Errorf("unexpected match: %s", model)
		}
	}
	for _, model := range []string{"", "axb", "a.b-more", "not-pre-test"} {
		if hit, _, _, _ := guard.MatchFor(model, "hit", false); !hit {
			t.Errorf("model incorrectly skipped: %s", model)
		}
	}
	for _, invalid := range [][]string{make([]string, 101), {strings.Repeat("模", 129)}} {
		cfg.Rules[0].SkipModels = invalid
		if _, err := CompileReplyGuard(cfg); err == nil {
			t.Fatal("expected skip_models limit error")
		}
	}
}

func TestMethodReplyLocal(t *testing.T) {
	if MethodReplyLocal != "reply_local" {
		t.Fatalf("MethodReplyLocal = %q, want reply_local", MethodReplyLocal)
	}
}
