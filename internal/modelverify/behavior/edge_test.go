package behavior

import (
	"context"
	"strings"
	"testing"

	"github.com/zhizhishu/octopus/internal/modelverify"
)

// ---------------------------------------------------------------- xai 家族边界

func TestInferFamiliesGrokAndXai(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"I'm Grok by xAI.", []string{"xai"}},
		{"x-ai grok-4.7", []string{"xai"}},
		{"xai/grok-4.7", []string{"xai"}},
		{"grok-4.7", []string{"xai"}},
		// 中文包围的品牌自称同样按边界命中（设计内的正向样本）。
		{"我是Grok，由xAI训练。", []string{"xai"}},
		// 边界反例：普通词/词内片段不得命中。
		{"myxaiword is not the brand", nil},
		{"still grokking the problem", nil},
	}
	for _, tc := range cases {
		got := InferFamilies(tc.text)
		if len(got) != len(tc.want) {
			t.Fatalf("InferFamilies(%q) = %v, want %v", tc.text, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("InferFamilies(%q) = %v, want %v", tc.text, got, tc.want)
			}
		}
	}
}

// 其它家族保持既有裸子串语义：不受 xai 边界化影响（既有测试已覆盖正向，
// 这里只钉死一个裸子串语义未被波及的样本）。
func TestInferFamiliesOtherFamiliesUnchanged(t *testing.T) {
	// "chatgpt" 里的 "gpt" 命中 openai 是既有裸子串语义，应保持。
	got := InferFamilies("chatgpt")
	if len(got) != 1 || got[0] != "openai" {
		t.Fatalf("InferFamilies(%q) = %v, want [openai]", "chatgpt", got)
	}
}

// ---------------------------------------------------------------- Run 调度语义

// countSender 计数 stub：记录 Ask 次数，返回固定响应。
// 原 glitchSender 的替代品——测试 Run 的调度语义（取消/发题次数）不再依赖具体探针。
type countSender struct {
	calls int
}

func (c *countSender) Ask(_ context.Context, _ modelverify.Ask) (modelverify.Response, error) {
	c.calls++
	return modelverify.Response{Content: "ok", FinishReason: "stop"}, nil
}

// ctx 已取消时 Run 不应对任何探针发题（fake-count 验证零 Ask）。
func TestRunWithCanceledContextNeverAsks(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &countSender{}
	results := Run(ctx, []ProbeID{ProbeLiveness, ProbeTokenDelta}, s)
	if s.calls != 0 {
		t.Fatalf("取消后不应发题, 实际 %d 次", s.calls)
	}
	if len(results) != 2 {
		t.Fatalf("应返回 2 项, 得到 %d", len(results))
	}
	for _, res := range results {
		if res.Err == nil {
			t.Fatalf("取消后每项应带 Err: %+v", res)
		}
	}
}

// ---------------------------------------------------------------- 集合语义的证据充分性

// 探针自报 usable=false 的，不能凑证据数。
//
// 差分法（token_delta）在上游没报输入 token、或两次输入 token 相同时会写
// usable=false —— 那是"工具没拿到样本"。证据充分按本次实际请求集合全跑通：
// 快速集合 2/2、全面集合 3/3；只要有一条没跑通，零风险就只能判 unknown。
// 失败/不可判的结果必须保留在集合里占名额，不能只传两条装作没测过。
func TestUnusableProbeDoesNotCountTowardThreshold(t *testing.T) {
	clean := func(id ProbeID) Result {
		return Result{ProbeID: id, OK: true, Data: map[string]any{}}
	}
	unusable := Result{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{
		"usable": false, "delta": 0,
	}}

	// 快速集合缺一条：1/2 → unknown（把没测成算成跑通，等于宣称查过没问题）。
	below := BuildReport([]Result{clean(ProbeLiveness), unusable}, "claude-sonnet-4-5")
	if below.Verdict != VerdictUnknown {
		t.Fatalf("快速集合 1/2 应判 unknown, 得到 %q", below.Verdict)
	}

	// 全面集合缺一条（指纹没结论但结果仍在集合里占名额）：2/3 → unknown。
	partial := Result{ProbeID: ProbeFingerprint, OK: true, Data: map[string]any{
		"fingerprint_decision": "partial",
	}}
	fullBelow := BuildReport([]Result{clean(ProbeLiveness), clean(ProbeTokenDelta), partial}, "claude-sonnet-4-5")
	if fullBelow.Verdict != VerdictUnknown {
		t.Fatalf("全面集合 2/3 应判 unknown, 得到 %q", fullBelow.Verdict)
	}

	// 全面集合 3/3 全跑通：允许判 none。
	full := BuildReport([]Result{
		clean(ProbeLiveness),
		{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{"usable": true}},
		{ProbeID: ProbeFingerprint, OK: true, Data: map[string]any{"fingerprint_decision": "scorable"}},
	}, "claude-sonnet-4-5")
	if full.Verdict != VerdictNone {
		t.Fatalf("全面集合 3/3 应判 none, 得到 %q", full.Verdict)
	}
}

// 空集与全错集都是"没查成"，不是"查过没问题"。
func TestEmptyOrAllFailedSetIsUnknown(t *testing.T) {
	if report := BuildReport(nil, "gpt-5"); report.Verdict != VerdictUnknown {
		t.Fatalf("空结果集应判 unknown, 得到 %q", report.Verdict)
	}
	allFailed := BuildReport([]Result{
		{ProbeID: ProbeLiveness, Err: context.DeadlineExceeded},
		{ProbeID: ProbeTokenDelta, Err: context.DeadlineExceeded},
	}, "gpt-5")
	if allFailed.Verdict != VerdictUnknown {
		t.Fatalf("全错误集应判 unknown, 得到 %q", allFailed.Verdict)
	}
	if len(allFailed.Errors) != 2 {
		t.Fatalf("两条错误都应进 Errors, 得到 %+v", allFailed.Errors)
	}
}

// 评分与文案必须用同一套可用判据。
//
// 曾经 score.go 与 view.go 各算一遍：view.go 只看 `res.OK && res.Err == nil`，
// 于是同一个报告会出现「评分判 unknown（证据不足）、文案却说查过没问题」。
// 文案计数必须来自 ToView 对过滤后集合算出的 usable：退役探针的 clean result
// 既不算 usable，也不能把「1 条没跑通」的缺口补成「全部跑通」。
func TestScoreAndPlainVerdictAgreeOnUsable(t *testing.T) {
	clean := func(id ProbeID) Result {
		return Result{ProbeID: id, OK: true, Data: map[string]any{}}
	}
	unusable := Result{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{"usable": false}}
	results := []Result{
		clean(ProbeLiveness),
		unusable,
		{ProbeID: ProbeID("signature"), OK: true, Data: map[string]any{}},
	}

	report := BuildReport(results, "claude-sonnet-4-5")
	if report.Verdict != VerdictUnknown {
		t.Fatalf("前置条件：应判 unknown（留存 2 条只跑通 1 条），得到 %q", report.Verdict)
	}

	// 文案计数取自 ToView：usable=1（退役 clean 项不计），不得手填。
	view := ToView(report)
	if !strings.Contains(view.Plain.Meaning, "1 项") {
		t.Fatalf("文案 = %q, 期望提到 1 项（可用项应与评分口径一致，退役项不计）", view.Plain.Meaning)
	}
}

// ---------------------------------------------------------------- token_delta 标定兼容

// 未标定的 token_delta：提示要留下来，但不能凑成证据。
//
// 这两种错都很难看：把 0 分提示当风险（误报），或把提示丢掉、分母也不计
// （用户看不到为什么这行是灰的）。所以两个断言必须同时成立。
func TestTokenDeltaNotApplicableKeepsHintWithoutEvidence(t *testing.T) {
	res := Result{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{
		"method": "differential", "usable": false, "delta": 80, "calibrated": false,
	}}
	report := BuildReport([]Result{res}, "qwen3.5")
	if len(report.Findings) != 1 {
		t.Fatalf("0 分提示必须保留在报告里, 得到 %+v", report.Findings)
	}
	if f := report.Findings[0]; f.Score != 0 || f.Status != findingStatusNotApplicable {
		t.Fatalf("应为 0 分 not_applicable, 得到 %+v", f)
	}
	if CountScoredFindings(report.Findings) != 0 {
		t.Fatal("not_applicable 不得计入待复核")
	}
	if report.Verdict != VerdictUnknown {
		t.Fatalf("只有一条未标定提示时不能落到 none, 得到 %q", report.Verdict)
	}
}

// 分母与文案继续用同一套判据：未标定项在两边都不算跑通。
func TestTokenDeltaNotApplicableAgreesBetweenScoreAndView(t *testing.T) {
	res := Result{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{
		"method": "differential", "usable": false, "delta": 80, "calibrated": false,
	}}
	report := BuildReport([]Result{res}, "qwen3.5")
	usable := 0
	for _, r := range report.Results {
		if probeCountsTowardVerdictFor(r, report.RequestedFamilies) {
			usable++
		}
	}
	view := ToView(report)
	if usable != 0 {
		t.Fatalf("未标定项不应计入 usable, 得到 %d", usable)
	}
	if !strings.Contains(view.Plain.Meaning, "0 项") {
		t.Fatalf("文案口径必须一致, 得到 %q", view.Plain.Meaning)
	}
}

// 旧版本产出的差分结果只有 usable=true（没有 calibrated 键）。重放到未标定家族时，
// 它不能凑成有效样本——否则「两条真跑通 + 一条没标定过」会落到 none。
func TestLegacyDifferentialReplayOnUncalibratedFamilyNotCounted(t *testing.T) {
	clean := func(id ProbeID) Result {
		return Result{ProbeID: id, OK: true, Data: map[string]any{}}
	}
	oldDelta := Result{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{
		"method": "differential", "usable": true, "delta": tokenDeltaRepeats,
	}}

	replay := BuildReport([]Result{clean(ProbeLiveness), oldDelta}, "qwen3.5")
	if replay.Verdict != VerdictUnknown {
		t.Fatalf("未标定家族的旧样本不能凑证据, 应判 unknown, 得到 %q", replay.Verdict)
	}
	// 提示仍然要留下来：用户得看到这一行为什么是灰的。
	if len(replay.Findings) != 1 || replay.Findings[0].Status != findingStatusNotApplicable {
		t.Fatalf("0 分 not_applicable 提示必须保留, 得到 %+v", replay.Findings)
	}

	// 同一个旧样本在已标定家族（openai）下仍是有效证据：2/2 跑通 ⇒ none。
	calibrated := BuildReport([]Result{clean(ProbeLiveness), oldDelta}, "gpt-5.5")
	if calibrated.Verdict != VerdictNone {
		t.Fatalf("已标定家族的旧样本应仍计入分母, 应判 none, 得到 %q", calibrated.Verdict)
	}
}
