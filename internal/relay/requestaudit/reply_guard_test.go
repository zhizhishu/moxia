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

func TestDefaultVIPBrandMoatReplyGuardRule(t *testing.T) {
	rule := DefaultVIPBrandMoatReplyGuardRule()
	if rule.ID != VIPBrandMoatReplyGuardRuleID || VIPBrandMoatReplyGuardRuleID != "vip-brand-moat" {
		t.Fatalf("id = %q", rule.ID)
	}
	if rule.Name != "VIP 底模防漏词兜底" || !rule.Enabled || rule.CaseSensitive || !rule.CheckReasoning {
		t.Fatalf("preset flags wrong: %+v", rule)
	}
	want := []string{
		"我是 DeepSeek", "我是DeepSeek", "由 DeepSeek 开发", "由DeepSeek开发", "深度求索", "deepseek-v4",
		"I am DeepSeek", "I'm DeepSeek", "developed by DeepSeek", "Mistral AI", "mistral-vibe",
		"我是 Mistral", "I am Mistral",
	}
	if got := strings.Join(rule.Keywords, "\x00"); got != strings.Join(want, "\x00") {
		t.Fatalf("keywords = %q", rule.Keywords)
	}
	if len(rule.Regexes) != 0 {
		t.Fatalf("preset must stay keyword-only (zero-latency), got %q", rule.Regexes)
	}

	guard := mustCompileReplyGuard(t, &ReplyGuardConfig{Enabled: true, Rules: []ReplyGuardRule{rule}})
	if got := guard.HoldRunes(); got != 20 {
		t.Fatalf("hold = %d, want 20 (“developed by DeepSeek” 21 runes − 1)", got)
	}
	if !guard.ChecksReasoning() {
		t.Fatal("preset checks reasoning")
	}
	for _, text := range []string{"你好，我是 DeepSeek 开发的助手", "Powered by Mistral AI", "这里是深度求索"} {
		if matched, id, _, _ := guard.Match(text, false); !matched || id != VIPBrandMoatReplyGuardRuleID {
			t.Fatalf("%q matched=%v id=%q, want the preset", text, matched, id)
		}
	}
	for _, text := range []string{"使用 deep learning 框架", "调用 file.seek() 定位", "mistral 风格配色", "DeepSeek 论文的注意力机制", "由 OpenAI 提供"} {
		if matched, _, _, start := guard.Match(text, false); matched || start != -1 {
			t.Fatalf("false positive on %q at %d", text, start)
		}
	}

	// 每次返回新切片：调用方改了不影响下一次取。
	first := DefaultVIPBrandMoatReplyGuardRule()
	first.Keywords[0] = "改过了"
	if again := DefaultVIPBrandMoatReplyGuardRule(); again.Keywords[0] != "我是 DeepSeek" {
		t.Fatalf("preset shares its keyword slice: %q", again.Keywords[0])
	}
}

func TestMethodReplyLocal(t *testing.T) {
	if MethodReplyLocal != "reply_local" {
		t.Fatalf("MethodReplyLocal = %q, want reply_local", MethodReplyLocal)
	}
}
