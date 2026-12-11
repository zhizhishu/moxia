package prompt

import (
	"reflect"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/policyscope"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// promptRuleTestReq 构造与 relay chatReq 同构的内部请求（OpenAI chat 语义）。
func promptRuleTestReq(system string) *transformerModel.InternalLLMRequest {
	user := "ping"
	msgs := []transformerModel.Message{{Role: "user", Content: transformerModel.MessageContent{Content: &user}}}
	if system != "" {
		s := system
		msgs = append([]transformerModel.Message{{Role: "system", Content: transformerModel.MessageContent{Content: &s}}}, msgs...)
	}
	req := &transformerModel.InternalLLMRequest{Model: "m", Messages: msgs}
	req.RawAPIFormat = transformerModel.APIFormatOpenAIChatCompletion
	return req
}

func baseRule(id int, name string, on bool, text string, pos dbmodel.PromptRulePosition) dbmodel.PromptRule {
	return dbmodel.PromptRule{ID: id, Name: name, Enabled: on, Text: text, Position: pos,
		PlanMode: dbmodel.PromptRulePlanModeAll, ChannelMode: dbmodel.PromptRuleChannelModeAll, ModelMode: dbmodel.PromptRuleModelModeAll}
}

func TestEvaluateOrdersByTierThenSortThenID(t *testing.T) {
	// struct literal 不能混写位置元素与 keyed 字段：先用局部变量取 baseRule 再改作用域。
	planRule := baseRule(5, "plan", true, "P", dbmodel.PromptRulePositionBefore)
	planRule.PlanMode = dbmodel.PromptRulePlanModeSelected
	planRule.PlanIDs = []int{1}
	channelRule := baseRule(7, "channel", true, "C", dbmodel.PromptRulePositionBefore)
	channelRule.ChannelMode = dbmodel.PromptRuleChannelModeInclude
	channelRule.ChannelIDs = []int{3}
	modelRule := baseRule(2, "model", true, "M", dbmodel.PromptRulePositionBefore)
	modelRule.ModelMode = dbmodel.PromptRuleModelModeSelected
	modelRule.Models = []string{"m-*"}
	rules := []dbmodel.PromptRule{
		baseRule(9, "global-b", true, "GB", dbmodel.PromptRulePositionBefore),
		planRule,
		channelRule,
		modelRule,
	}
	got := Evaluate(rules, Scope{PlanID: 1, RequestModel: "m-x", ChannelID: 3})
	var names []string
	for _, m := range got {
		names = append(names, m.Rule.Name)
	}
	// global(9) → plan(5) → model(2) → channel(7)：tier 升序；同 tier 内 sort/id。
	want := []string{"global-b", "plan", "model", "channel"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("order = %v, want %v", names, want)
	}
	for _, m := range got {
		if !m.Matched || m.Reason != ReasonMatched {
			t.Fatalf("%s matched=%v reason=%s", m.Rule.Name, m.Matched, m.Reason)
		}
	}
}

func TestEvaluateReasonsForNonMatches(t *testing.T) {
	aud := baseRule(2, "aud", true, "X", dbmodel.PromptRulePositionBefore)
	aud.Audience = dbmodel.PromptAudienceAdminOnly
	pln := baseRule(3, "pln", true, "X", dbmodel.PromptRulePositionBefore)
	pln.PlanMode = dbmodel.PromptRulePlanModeSelected
	pln.PlanIDs = []int{4}
	chn := baseRule(4, "chn", true, "X", dbmodel.PromptRulePositionBefore)
	chn.ChannelMode = dbmodel.PromptRuleChannelModeInclude
	chn.ChannelIDs = []int{8}
	mdl := baseRule(5, "mdl", true, "X", dbmodel.PromptRulePositionBefore)
	mdl.ModelMode = dbmodel.PromptRuleModelModeSelected
	mdl.Models = []string{"gpt*"}
	cases := []struct {
		r    dbmodel.PromptRule
		reas string
	}{
		{baseRule(1, "off", false, "X", dbmodel.PromptRulePositionBefore), ReasonDisabled},
		{aud, ReasonAudience},
		{pln, ReasonPlan},
		{chn, ReasonChannel},
		{mdl, ReasonModel},
	}
	for _, c := range cases {
		got := Evaluate([]dbmodel.PromptRule{c.r}, Scope{PlanID: 1, RequestModel: "claude-x", ChannelID: 2})
		if len(got) != 1 || got[0].Matched || got[0].Reason != c.reas {
			t.Fatalf("%s: %#v", c.reas, got)
		}
	}
}

func TestEvaluatePlanScopes(t *testing.T) {
	sel := baseRule(1, "s", true, "T", dbmodel.PromptRulePositionBefore)
	sel.PlanMode = dbmodel.PromptRulePlanModeSelected
	sel.PlanIDs = []int{2, 4}
	if !Evaluate([]dbmodel.PromptRule{sel}, Scope{PlanID: 4})[0].Matched {
		t.Fatal("plan in list must match")
	}
	if Evaluate([]dbmodel.PromptRule{sel}, Scope{PlanID: 5})[0].Matched {
		t.Fatal("plan out of list must not match")
	}
	if Evaluate([]dbmodel.PromptRule{sel}, Scope{PlanID: 0})[0].Matched {
		t.Fatal("no-plan key must not match selected without include_no_plan")
	}
	sel.IncludeNoPlan = true
	if !Evaluate([]dbmodel.PromptRule{sel}, Scope{PlanID: 0})[0].Matched {
		t.Fatal("include_no_plan must match no-plan key")
	}
	all := baseRule(2, "a", true, "T", dbmodel.PromptRulePositionBefore) // plan_mode=all
	if !Evaluate([]dbmodel.PromptRule{all}, Scope{PlanID: 0})[0].Matched {
		t.Fatal("plan_mode=all must match no-plan key too")
	}
}

func TestEvaluateChannelAndModelScopes(t *testing.T) {
	mk := func(mode string, ids []int) dbmodel.PromptRule {
		return dbmodel.PromptRule{ID: 1, Name: "c", Enabled: true, Text: "T", Position: dbmodel.PromptRulePositionBefore,
			ChannelMode: mode, ChannelIDs: ids, PlanMode: dbmodel.PromptRulePlanModeAll, ModelMode: dbmodel.PromptRuleModelModeAll}
	}
	if !Evaluate([]dbmodel.PromptRule{mk("include", []int{7})}, Scope{ChannelID: 7})[0].Matched {
		t.Fatal("include must hit listed channel")
	}
	if Evaluate([]dbmodel.PromptRule{mk("include", []int{7})}, Scope{ChannelID: 8})[0].Matched {
		t.Fatal("include must not hit unlisted channel")
	}
	if !Evaluate([]dbmodel.PromptRule{mk("exclude", []int{7})}, Scope{ChannelID: 8})[0].Matched {
		t.Fatal("exclude must hit unlisted channel")
	}
	if Evaluate([]dbmodel.PromptRule{mk("exclude", []int{7})}, Scope{ChannelID: 7})[0].Matched {
		t.Fatal("exclude must not hit listed channel")
	}

	mm := func(models []string) dbmodel.PromptRule {
		return dbmodel.PromptRule{ID: 1, Name: "m", Enabled: true, Text: "T", Position: dbmodel.PromptRulePositionBefore,
			PlanMode: dbmodel.PromptRulePlanModeAll, ChannelMode: dbmodel.PromptRuleChannelModeAll, ModelMode: dbmodel.PromptRuleModelModeSelected, Models: models}
	}
	// 精确匹配大小写不敏感 + 1M 别名清洗。
	if !Evaluate([]dbmodel.PromptRule{mm([]string{"CLAUDE-X"})}, Scope{RequestModel: "claude-x[1m]"})[0].Matched {
		t.Fatal("model match must clean 1M alias and ignore case")
	}
	if !Evaluate([]dbmodel.PromptRule{mm([]string{"gpt-4*"})}, Scope{RequestModel: "GPT-4-turbo"})[0].Matched {
		t.Fatal("trailing-* must prefix-match case-insensitively")
	}
	if Evaluate([]dbmodel.PromptRule{mm([]string{"gpt-4*"})}, Scope{RequestModel: "claude-x"})[0].Matched {
		t.Fatal("prefix mismatch must not match")
	}
	if Evaluate([]dbmodel.PromptRule{mm(nil)}, Scope{RequestModel: "anything"})[0].Matched {
		t.Fatal("empty model list in selected mode must not match")
	}
}

func TestApplySkipAndOrderRules(t *testing.T) {
	rules := []dbmodel.PromptRule{
		baseRule(1, "on-blank", true, "   ", dbmodel.PromptRulePositionBefore),
		baseRule(2, "off", false, "OFF", dbmodel.PromptRulePositionBefore),
	}
	aud := baseRule(3, "aud", true, "AUD", dbmodel.PromptRulePositionBefore)
	aud.Audience = dbmodel.PromptAudienceAdminOnly
	rules = append(rules, aud)

	req := promptRuleTestReq("CLIENT")
	snap := Apply(req, Evaluate(rules, Scope{}))
	if *req.Messages[0].Content.Content != "CLIENT" || len(snap.Sources) != 0 || snap.Mode != "" {
		t.Fatalf("blank/off/admin-only must all be skipped: %#v %q", snap, *req.Messages[0].Content.Content)
	}

	// before 前插、after 后插；tier 越具体越外；同一请求多规则组合。
	planRule := baseRule(2, "plan", true, "P", dbmodel.PromptRulePositionBefore)
	planRule.PlanMode = dbmodel.PromptRulePlanModeSelected
	planRule.PlanIDs = []int{1}
	channelRule := baseRule(3, "channel", true, "C", dbmodel.PromptRulePositionBefore)
	channelRule.ChannelMode = dbmodel.PromptRuleChannelModeInclude
	channelRule.ChannelIDs = []int{5}
	rules = []dbmodel.PromptRule{
		baseRule(1, "global", true, "GB", dbmodel.PromptRulePositionBefore),
		planRule,
		channelRule,
	}
	req = promptRuleTestReq("CLIENT")
	snap = Apply(req, Evaluate(rules, Scope{PlanID: 1, ChannelID: 5}))
	if got := *req.Messages[0].Content.Content; got != "C\nP\nGB\nCLIENT" {
		t.Fatalf("all-before order = %q, want C\nP\nGB\nCLIENT", got)
	}
	if snap.Mode != dbmodel.PromptOverrideModeBefore || len(snap.Sources) != 3 {
		t.Fatalf("snap = %#v", snap)
	}

	afters := []dbmodel.PromptRule{
		baseRule(1, "global", true, "GA", dbmodel.PromptRulePositionAfter),
	}
	ca := baseRule(2, "channel", true, "CA", dbmodel.PromptRulePositionAfter)
	ca.ChannelMode = dbmodel.PromptRuleChannelModeInclude
	ca.ChannelIDs = []int{5}
	afters = append(afters, ca)
	req2 := promptRuleTestReq("CLIENT")
	snap2 := Apply(req2, Evaluate(afters, Scope{ChannelID: 5}))
	if got := *req2.Messages[0].Content.Content; got != "CLIENT\nGA\nCA" {
		t.Fatalf("all-after order = %q, want CLIENT\nGA\nCA", got)
	}
	if snap2.Mode != dbmodel.PromptOverrideModeAfter {
		t.Fatalf("snap2 = %#v", snap2)
	}

	mixed := []dbmodel.PromptRule{baseRule(1, "gb", true, "GB", dbmodel.PromptRulePositionBefore), baseRule(2, "ga", true, "GA", dbmodel.PromptRulePositionAfter)}
	req3 := promptRuleTestReq("")
	snap3 := Apply(req3, Evaluate(mixed, Scope{}))
	if got := *req3.Messages[0].Content.Content; got != "GB\nGA" {
		t.Fatalf("no-client mixed = %q, want GB\nGA", got)
	}
	if snap3.Mode != dbmodel.PromptOverrideMode("before+after") {
		t.Fatalf("snap3 mode = %v", snap3.Mode)
	}
}

func TestPreviewSegmentsAndText(t *testing.T) {
	ca := baseRule(2, "ca", true, "CA", dbmodel.PromptRulePositionAfter)
	ca.ChannelMode = dbmodel.PromptRuleChannelModeInclude
	ca.ChannelIDs = []int{5}
	rules := []dbmodel.PromptRule{
		baseRule(1, "gb", true, "GB", dbmodel.PromptRulePositionBefore),
		ca,
		baseRule(3, "off", false, "OFF", dbmodel.PromptRulePositionBefore),
	}
	res := Preview(rules, Scope{ChannelID: 5}, "CLIENT")
	if res.Text != "GB\nCLIENT\nCA" {
		t.Fatalf("preview text = %q, want GB\nCLIENT\nCA", res.Text)
	}
	// Matches 按（tier, sort, id）正序回每一行：gb(tier0,id1) → off(tier0,id3)
	// → ca(tier3,id2)。关闭的行在它的排序位上（不在输入切片尾，输入尾是 ca）；
	// 启用的两行必须 matched。
	if len(res.Matches) != 3 || res.Matches[1].Matched || res.Matches[1].Reason != ReasonDisabled {
		t.Fatalf("preview matches must include non-matches with reason: %#v", res.Matches)
	}
	if !res.Matches[0].Matched || !res.Matches[2].Matched ||
		res.Matches[0].Reason != ReasonMatched || res.Matches[2].Reason != ReasonMatched {
		t.Fatalf("enabled rules must match: %#v", res.Matches)
	}
	// 段序 = 阅读序：before（GB）→ client → after（CA），关闭规则不进段。
	if len(res.Segments) != 3 {
		t.Fatalf("segments = %#v", res.Segments)
	}
	if res.Segments[0].RuleID != 1 || res.Segments[1].RuleID != 0 || res.Segments[2].RuleID != 2 {
		t.Fatalf("segment rule ids = %#v", res.Segments)
	}
	if res.Segments[1].Name != clientSegmentName || res.Segments[1].Position != clientSegmentPosition {
		t.Fatalf("client segment = %#v", res.Segments[1])
	}
}

// 提示词规则作用域测试常量：VIP 方案 1、SVIP 方案 2、渠道 A 12、渠道 B 13、自定义方案 99。
const (
	testVIPPlan    = 1
	testSVIPPlan   = 2
	testChannelA   = 12
	testChannelB   = 13
	testCustomPlan = 99
)

// evalCase 是一条规则在某个 scope 下的期望结论。
type evalCase struct {
	label   string
	scope   Scope
	matched bool
	reason  string
}

func testPair(planID, channelID int) policyscope.PlanChannelTarget {
	return policyscope.PlanChannelTarget{PlanID: planID, ChannelID: channelID}
}

// testPairRule 是「只配了 plan_channels=[{VIP, A}]」的全局规则。
func testPairRule(id int, name string) dbmodel.PromptRule {
	rule := baseRule(id, name, true, "T", dbmodel.PromptRulePositionBefore)
	rule.PlanChannels = []policyscope.PlanChannelTarget{testPair(testVIPPlan, testChannelA)}
	return rule
}

// expectEval 用 Evaluate 跑单条规则，逐条断言命中与原因。
func expectEval(t *testing.T, rule dbmodel.PromptRule, cases []evalCase) {
	t.Helper()
	for _, c := range cases {
		got := Evaluate([]dbmodel.PromptRule{rule}, c.scope)
		if len(got) != 1 {
			t.Fatalf("%s: got %d rows, want 1", c.label, len(got))
		}
		if got[0].Matched != c.matched || got[0].Reason != c.reason {
			t.Fatalf("%s: matched=%v reason=%s, want matched=%v reason=%s",
				c.label, got[0].Matched, got[0].Reason, c.matched, c.reason)
		}
	}
}

// TestEvaluatePlanChannelPairsOnly：只配 pair 时只有「这一档里的这一个渠道」命中，
// 其余按方案（方案本身没有包含来源）或渠道（方案对上了、渠道不对）给原因。
func TestEvaluatePlanChannelPairsOnly(t *testing.T) {
	rule := testPairRule(1, "pair")
	expectEval(t, rule, []evalCase{
		{"pair hit", Scope{PlanID: testVIPPlan, ChannelID: testChannelA}, true, ReasonMatched},
		{"other plan", Scope{PlanID: testSVIPPlan, ChannelID: testChannelA}, false, ReasonPlan},
		{"other channel", Scope{PlanID: testVIPPlan, ChannelID: testChannelB}, false, ReasonChannel},
		{"unknown plan", Scope{PlanID: testCustomPlan, ChannelID: testChannelA}, false, ReasonPlan},
		{"no plan key", Scope{ChannelID: testChannelA}, false, ReasonPlan},
	})
}

// TestEvaluatePlanChannelPairsUnionWithLegacyScope：pair 与整方案选择、整渠道白名单
// 取并集，不是互斥关系。
func TestEvaluatePlanChannelPairsUnionWithLegacyScope(t *testing.T) {
	planUnion := testPairRule(1, "plan-union")
	planUnion.PlanMode = dbmodel.PromptRulePlanModeSelected
	planUnion.PlanIDs = []int{testCustomPlan}
	expectEval(t, planUnion, []evalCase{
		{"pair hit", Scope{PlanID: testVIPPlan, ChannelID: testChannelA}, true, ReasonMatched},
		{"plan ids hit", Scope{PlanID: testCustomPlan, ChannelID: testChannelB}, true, ReasonMatched},
		{"no source covers plan", Scope{PlanID: testSVIPPlan, ChannelID: testChannelA}, false, ReasonPlan},
	})

	channelUnion := testPairRule(2, "channel-union")
	channelUnion.ChannelMode = dbmodel.PromptRuleChannelModeInclude
	channelUnion.ChannelIDs = []int{testChannelB}
	expectEval(t, channelUnion, []evalCase{
		{"pair hit", Scope{PlanID: testVIPPlan, ChannelID: testChannelA}, true, ReasonMatched},
		{"channel include hit", Scope{PlanID: testSVIPPlan, ChannelID: testChannelB}, true, ReasonMatched},
		{"unlisted channel", Scope{PlanID: testSVIPPlan, ChannelID: testChannelA}, false, ReasonChannel},
	})
}

// TestEvaluateExclusionsWinOverIncludes：三种 exclude 对任何规则都先扣；历史
// channel_mode=exclude 也仍在 pair / plan_ids 之前生效。
func TestEvaluateExclusionsWinOverIncludes(t *testing.T) {
	exPlan := baseRule(1, "exclude-plan", true, "T", dbmodel.PromptRulePositionBefore)
	exPlan.ExcludePlanIDs = []int{testVIPPlan}
	expectEval(t, exPlan, []evalCase{
		{"excluded plan", Scope{PlanID: testVIPPlan, ChannelID: testChannelA}, false, ReasonPlan},
		{"other plan", Scope{PlanID: testSVIPPlan, ChannelID: testChannelA}, true, ReasonMatched},
	})

	exChannel := testPairRule(2, "exclude-channel")
	exChannel.PlanMode = dbmodel.PromptRulePlanModeSelected
	exChannel.PlanIDs = []int{testVIPPlan}
	exChannel.ExcludeChannelIDs = []int{testChannelA}
	expectEval(t, exChannel, []evalCase{
		{"excluded channel beats pair and plan ids", Scope{PlanID: testVIPPlan, ChannelID: testChannelA}, false, ReasonChannel},
		{"other channel still hits plan ids", Scope{PlanID: testVIPPlan, ChannelID: testChannelB}, true, ReasonMatched},
	})

	exPair := baseRule(3, "exclude-pair", true, "T", dbmodel.PromptRulePositionBefore)
	exPair.ExcludePlanChannels = []policyscope.PlanChannelTarget{testPair(testSVIPPlan, testChannelA)}
	expectEval(t, exPair, []evalCase{
		{"excluded pair", Scope{PlanID: testSVIPPlan, ChannelID: testChannelA}, false, ReasonChannel},
		{"same plan other channel", Scope{PlanID: testSVIPPlan, ChannelID: testChannelB}, true, ReasonMatched},
		{"other plan same channel", Scope{PlanID: testVIPPlan, ChannelID: testChannelA}, true, ReasonMatched},
	})

	legacyExclude := testPairRule(4, "legacy-exclude")
	legacyExclude.PlanMode = dbmodel.PromptRulePlanModeSelected
	legacyExclude.PlanIDs = []int{testVIPPlan}
	legacyExclude.ChannelMode = dbmodel.PromptRuleChannelModeExclude
	legacyExclude.ChannelIDs = []int{testChannelA}
	expectEval(t, legacyExclude, []evalCase{
		{"legacy exclude beats pair", Scope{PlanID: testVIPPlan, ChannelID: testChannelA}, false, ReasonChannel},
		{"legacy exclude leaves other channels", Scope{PlanID: testVIPPlan, ChannelID: testChannelB}, true, ReasonMatched},
	})
}

// TestEvaluateLegacyRulesUnchanged：四个新字段全空的旧规则，命中与原因与改造前
// 逐条一致（停用 → 受众 → 方案 → 渠道 → 模型）。
func TestEvaluateLegacyRulesUnchanged(t *testing.T) {
	disabled := baseRule(1, "off", false, "T", dbmodel.PromptRulePositionBefore)
	adminOnly := baseRule(2, "admin", true, "T", dbmodel.PromptRulePositionBefore)
	adminOnly.Audience = dbmodel.PromptAudienceAdminOnly
	planSel := baseRule(3, "plan", true, "T", dbmodel.PromptRulePositionBefore)
	planSel.PlanMode = dbmodel.PromptRulePlanModeSelected
	planSel.PlanIDs = []int{testVIPPlan}
	planSel.IncludeNoPlan = true
	channelInclude := baseRule(4, "channel-in", true, "T", dbmodel.PromptRulePositionBefore)
	channelInclude.ChannelMode = dbmodel.PromptRuleChannelModeInclude
	channelInclude.ChannelIDs = []int{testChannelA}
	channelExclude := baseRule(5, "channel-ex", true, "T", dbmodel.PromptRulePositionBefore)
	channelExclude.ChannelMode = dbmodel.PromptRuleChannelModeExclude
	channelExclude.ChannelIDs = []int{testChannelB}
	modelSel := baseRule(6, "model", true, "T", dbmodel.PromptRulePositionBefore)
	modelSel.ModelMode = dbmodel.PromptRuleModelModeSelected
	modelSel.Models = []string{"gpt-4*"}
	global := baseRule(7, "global", true, "T", dbmodel.PromptRulePositionBefore)

	hit := Scope{PlanID: testVIPPlan, ChannelID: testChannelA, RequestModel: "gpt-4-turbo"}
	cases := []struct {
		label string
		rule  dbmodel.PromptRule
		scope Scope
		want  string
	}{
		{"disabled", disabled, hit, ReasonDisabled},
		{"admin only", adminOnly, hit, ReasonAudience},
		{"admin only for admin", adminOnly, Scope{PlanID: testVIPPlan, ChannelID: testChannelA, RequestModel: "gpt-4-turbo", IsAdmin: true}, ReasonMatched},
		{"plan selected hit", planSel, hit, ReasonMatched},
		{"plan selected miss", planSel, Scope{PlanID: testSVIPPlan, ChannelID: testChannelA}, ReasonPlan},
		{"plan selected no plan key", planSel, Scope{ChannelID: testChannelA}, ReasonMatched},
		{"channel include hit", channelInclude, hit, ReasonMatched},
		{"channel include miss", channelInclude, Scope{PlanID: testVIPPlan, ChannelID: testChannelB}, ReasonChannel},
		{"channel exclude hit", channelExclude, hit, ReasonMatched},
		{"channel exclude miss", channelExclude, Scope{PlanID: testVIPPlan, ChannelID: testChannelB}, ReasonChannel},
		{"model hit", modelSel, hit, ReasonMatched},
		{"model miss", modelSel, Scope{PlanID: testVIPPlan, ChannelID: testChannelA, RequestModel: "claude-x"}, ReasonModel},
		{"global", global, Scope{}, ReasonMatched},
	}
	for _, c := range cases {
		got := Evaluate([]dbmodel.PromptRule{c.rule}, c.scope)
		if len(got) != 1 {
			t.Fatalf("%s: got %d rows, want 1", c.label, len(got))
		}
		if got[0].Reason != c.want || got[0].Matched != (c.want == ReasonMatched) {
			t.Fatalf("%s: matched=%v reason=%s, want reason=%s", c.label, got[0].Matched, got[0].Reason, c.want)
		}
	}
}

// TestEvaluatePairRuleSortsAtChannelTier：配了 pair 的规则按渠道层（tier 3）排序，
// sort/id 再小也压不过 tier，注入时排在整方案/全局规则外侧。
func TestEvaluatePairRuleSortsAtChannelTier(t *testing.T) {
	planRule := baseRule(9, "plan", true, "P", dbmodel.PromptRulePositionBefore)
	planRule.PlanMode = dbmodel.PromptRulePlanModeSelected
	planRule.PlanIDs = []int{testVIPPlan}
	pairRule := testPairRule(2, "pair")
	pairRule.Sort = -1
	globalRule := baseRule(1, "global", true, "G", dbmodel.PromptRulePositionBefore)

	got := Evaluate([]dbmodel.PromptRule{planRule, pairRule, globalRule}, Scope{PlanID: testVIPPlan, ChannelID: testChannelA})
	names := make([]string, 0, len(got))
	for _, m := range got {
		if !m.Matched {
			t.Fatalf("%s should match: %s", m.Rule.Name, m.Reason)
		}
		names = append(names, m.Rule.Name)
	}
	if want := []string{"global", "plan", "pair"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("order = %v, want %v", names, want)
	}
	if tier := pairRule.Tier(); tier != dbmodel.PromptRuleTierChannel {
		t.Fatalf("pair rule tier = %d, want %d", tier, dbmodel.PromptRuleTierChannel)
	}
}

// TestSourcesMatchesApplySnapshot：Sources 与 Apply 真正注入的来源逐项一致（未命中、
// 命中但文本为空都不算），空集合给空切片而不是 nil。
func TestSourcesMatchesApplySnapshot(t *testing.T) {
	withText := baseRule(1, "with-text", true, "A", dbmodel.PromptRulePositionBefore)
	blankText := baseRule(2, "blank-text", true, "   ", dbmodel.PromptRulePositionAfter)
	pairNoMatch := baseRule(3, "pair-no-match", true, "B", dbmodel.PromptRulePositionBefore)
	pairNoMatch.PlanChannels = []policyscope.PlanChannelTarget{testPair(testSVIPPlan, testChannelB)}
	rules := []dbmodel.PromptRule{withText, blankText, pairNoMatch}

	matches := Evaluate(rules, Scope{PlanID: testVIPPlan, ChannelID: testChannelA})
	snap := Apply(promptRuleTestReq("CLIENT"), matches)
	if got := Sources(matches); !reflect.DeepEqual(got, snap.Sources) {
		t.Fatalf("Sources = %v, Apply snapshot = %v", got, snap.Sources)
	}
	if got := Sources(matches); !reflect.DeepEqual(got, []string{"with-text"}) {
		t.Fatalf("Sources = %v, want [with-text]", got)
	}
	if got := Sources(nil); got == nil || len(got) != 0 {
		t.Fatalf("Sources(nil) = %#v, want empty non-nil", got)
	}
}
