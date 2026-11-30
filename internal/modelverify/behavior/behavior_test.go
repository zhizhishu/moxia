package behavior

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tiktoken-go/tokenizer/codec"
	"github.com/zhizhishu/octopus/internal/modelverify"
)

// stubSender 用闭包应答，避免为每个探针各写一个假结构体。
type stubSender struct {
	fn func(ask modelverify.Ask) (modelverify.Response, error)
}

func (s stubSender) Ask(_ context.Context, ask modelverify.Ask) (modelverify.Response, error) {
	return s.fn(ask)
}

// echoLivenessSender 模拟一个守规矩的渠道：把指令里的随机串原样回显。
// 探针的期望值是随机的，所以假 sender 必须从题面里把它抠出来，
// 不能写死一个常量。
func echoLivenessSender() stubSender {
	return stubSender{fn: func(ask modelverify.Ask) (modelverify.Response, error) {
		const prefix = "Reply with exactly: "
		expected := strings.TrimSpace(strings.TrimPrefix(ask.Prompt, prefix))
		return modelverify.Response{Content: expected, FinishReason: "stop"}, nil
	}}
}

// ------------------------------------------------------------------ 家族表

func TestInferFamiliesMatchesAliases(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"I am Claude, made by Anthropic.", []string{"anthropic"}},
		{"I am a GPT model from OpenAI.", []string{"openai"}},
		{"我是通义千问，由阿里云研发。", []string{"qwen"}},
		{"I'm DeepSeek-V3.", []string{"deepseek"}},
		{"", nil},
		{"no model name here", nil},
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

// 顺序必须稳定：Go 的 map 遍历序是随机的，若 InferFamilies 直接遍历 map，这
// 同一段文本会在不同运行里产出不同顺序的切片。
func TestInferFamiliesIsDeterministic(t *testing.T) {
	first := InferFamilies("claude via bedrock and a gpt fallback")
	for i := 0; i < 20; i++ {
		got := InferFamilies("claude via bedrock and a gpt fallback")
		if len(got) != len(first) {
			t.Fatalf("第 %d 次结果长度不同: %v vs %v", i, got, first)
		}
		for j := range got {
			if got[j] != first[j] {
				t.Fatalf("第 %d 次结果顺序不同: %v vs %v", i, got, first)
			}
		}
	}
}

func TestFamiliesIntersectRequiresBothSides(t *testing.T) {
	if FamiliesIntersect([]string{"openai"}, []string{"openai"}) != true {
		t.Fatal("相同家族应当有交集")
	}
	if FamiliesIntersect([]string{"openai"}, []string{"anthropic"}) != false {
		t.Fatal("不同家族不应有交集")
	}
	// 任一侧为空都必须返回 false：缺一边就谈不上"不匹配"。
	if FamiliesIntersect(nil, []string{"openai"}) != false {
		t.Fatal("左空时不应判定为有交集")
	}
	if FamiliesIntersect([]string{"openai"}, nil) != false {
		t.Fatal("右空时不应判定为有交集")
	}
}

// ------------------------------------------------------------------ 探针

func TestRunLivenessPassesOnEcho(t *testing.T) {
	res := RunProbe(context.Background(), ProbeLiveness, echoLivenessSender())
	if res.Err != nil {
		t.Fatalf("不应报错: %v", res.Err)
	}
	if !res.OK {
		t.Fatalf("回显正确时应通过: %+v", res.Data)
	}
}

func TestRunLivenessFailsOnWrongEcho(t *testing.T) {
	s := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		return modelverify.Response{Content: "I cannot do that.", FinishReason: "stop"}, nil
	}}
	res := RunProbe(context.Background(), ProbeLiveness, s)
	if res.Err != nil {
		t.Fatalf("不应报错: %v", res.Err)
	}
	if res.OK {
		t.Fatal("未回显随机串时应判失败")
	}
	findings := BuildReport([]Result{res}, "gpt-5").Findings
	if len(findings) != 1 || findings[0].Score != 50 {
		t.Fatalf("应产出 50 分的高危项, 得到 %+v", findings)
	}
}

// 被长度上限截断时降级为低分"未能定论"，不能当成渠道作弊。
func TestLivenessTruncatedDegradesToLow(t *testing.T) {
	s := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		return modelverify.Response{Content: "echo-", FinishReason: "length"}, nil
	}}
	res := RunProbe(context.Background(), ProbeLiveness, s)
	findings := BuildReport([]Result{res}, "gpt-5").Findings
	if len(findings) != 1 || findings[0].Score != 5 || findings[0].Severity != SeverityLow {
		t.Fatalf("截断时应降级为 5 分低危, 得到 %+v", findings)
	}
}

// 「被截断所以没看到回显」不是「看到了异常」：探针必须自己带上可机器判读的不足标记。
//
// 不补这个标记，界面只能看 ok=false，于是把「回答被输出上限截断」这类噪声读成
// 「已测出异常」——而评分层根本没有出这一项风险。
func TestTruncatedProbesMarkInsufficientEvidence(t *testing.T) {
	s := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		return modelverify.Response{Content: "partial", FinishReason: "length"}, nil
	}}
	res := RunProbe(context.Background(), ProbeLiveness, s)
	if res.Err != nil {
		t.Fatalf("%v", res.Err)
	}
	if res.OK {
		t.Fatal("截断且没回显不应判 OK")
	}
	if !boolOf(res.Data, "insufficient_evidence") {
		t.Fatalf("必须标 insufficient_evidence, data=%v", res.Data)
	}
	// 评分层不能给出定罪级风险项。
	for _, f := range BuildReport([]Result{res}, "gpt-5.5").Findings {
		if f.Score > 5 {
			t.Fatalf("截断样本不应产出 >5 分的风险项, 得到 %+v", f)
		}
	}
}

// 差分法的正向用例：分词器口径与宣称型号明显不符（Δ 远超任何已知分词器的区间）。
//
// 注意这里不再关心"上游报了多少"，而是关心"两次输入之差"——那才是分词器的口径。
// 基准 20 → 加长 900，Δ=880，无论老分词器(45~140)还是新分词器(90~230)都解释不了。
func TestRunTokenDeltaFlagsImpossibleDifferential(t *testing.T) {
	s := stubSender{fn: func(ask modelverify.Ask) (modelverify.Response, error) {
		// 靠长度区分基准句与加长句：加长句被追加了 80 个重复词。
		prompt := 20
		if len(ask.Prompt) > 100 {
			prompt = 900
		}
		return modelverify.Response{
			Content:      "ok",
			FinishReason: "stop",
			Usage:        modelverify.Usage{Prompt: prompt, Completion: 1},
		}, nil
	}}
	res := runProbe(context.Background(), ProbeTokenDelta, s, "gpt-5.5")
	if res.Err != nil {
		t.Fatalf("probe error: %v", res.Err)
	}
	if got := stringOf(res.Data, "method"); got != "differential" {
		t.Fatalf("method = %q, 期望 differential", got)
	}
	if delta := intOf(res.Data, "delta"); delta != 880 {
		t.Fatalf("delta = %d, 期望 880", delta)
	}
	findings := BuildReport([]Result{res}, "gpt-5").Findings
	if len(findings) != 1 || findings[0].Score != 25 {
		t.Fatalf("应产出 25 分中危项, 得到 %+v", findings)
	}
}

// 落在标定值上 → 不报警。
//
// "不报警"只意味着"没发现矛盾"，绝不等于"确认是官方分词器"，所以这里断言的是
// 零 finding，而不是某个正向结论。
//
// 型号必须显式给：stubSender 没有 ModelNamer，走 RunProbe 会取到空型号 ⇒ 未标定
// ⇒ 0 分 not_applicable，这条断言就失去意义了。
func TestRunTokenDeltaAcceptsCalibratedDelta(t *testing.T) {
	s := stubSender{fn: func(ask modelverify.Ask) (modelverify.Response, error) {
		prompt := 20
		if len(ask.Prompt) > 100 {
			prompt = 100 // Δ=80：o200k/cl100k 对 80 个 " apple" 各计 1 token
		}
		return modelverify.Response{Content: "ok", Usage: modelverify.Usage{Prompt: prompt, Completion: 1}}, nil
	}}
	res := runProbe(context.Background(), ProbeTokenDelta, s, "gpt-5.5")
	if findings := BuildReport([]Result{res}, "gpt-5.5").Findings; len(findings) != 0 {
		t.Fatalf("落在标定值上不应报警, 得到 %+v", findings)
	}
}

// 上游没在如实计输入差（两次报同一个数）→ 不可判，绝不能当成"分词器异常"报警。
func TestRunTokenDeltaUnusableUsageProducesNoFinding(t *testing.T) {
	s := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		return modelverify.Response{Content: "ok", Usage: modelverify.Usage{Prompt: 19, Completion: 1}}, nil
	}}
	res := runProbe(context.Background(), ProbeTokenDelta, s, "gpt-5.5")
	if boolOf(res.Data, "usable") {
		t.Fatal("两次输入 token 相同应判为不可用")
	}
	if findings := BuildReport([]Result{res}, "gpt-5.5").Findings; len(findings) != 0 {
		t.Fatalf("不可用的样本不能当证据, 得到 %+v", findings)
	}
}

// 差分偏低：上游似乎没把重复内容计入，属于另一类问题，标题必须区分开。
func TestRunTokenDeltaFlagsSuppressedRepeat(t *testing.T) {
	s := stubSender{fn: func(ask modelverify.Ask) (modelverify.Response, error) {
		prompt := 100
		if len(ask.Prompt) > 100 {
			prompt = 110 // Δ=10，低于任何真实分词器的计数
		}
		return modelverify.Response{Content: "ok", Usage: modelverify.Usage{Prompt: prompt, Completion: 1}}, nil
	}}
	res := runProbe(context.Background(), ProbeTokenDelta, s, "gpt-5.5")
	findings := BuildReport([]Result{res}, "gpt-5.5").Findings
	if len(findings) != 1 {
		t.Fatalf("应产出 1 条 finding, 得到 %+v", findings)
	}
	if !strings.Contains(findings[0].Title, "未被计入") {
		t.Fatalf("偏低应给出「未被计入」的标题, 得到 %q", findings[0].Title)
	}
}

// 未标定家族：仍然保留一条 0 分提示（正文不丢），但既不计分也不进有效样本。
func TestRunTokenDeltaUncalibratedFamilyIsNotApplicable(t *testing.T) {
	s := stubSender{fn: func(ask modelverify.Ask) (modelverify.Response, error) {
		prompt := 20
		if len(ask.Prompt) > 100 {
			prompt = 100
		}
		return modelverify.Response{Content: "ok", Usage: modelverify.Usage{Prompt: prompt, Completion: 1}}, nil
	}}
	res := runProbe(context.Background(), ProbeTokenDelta, s, "qwen3.5")
	if boolOf(res.Data, "calibrated") {
		t.Fatalf("qwen 不在标定表里, data=%v", res.Data)
	}
	if boolOf(res.Data, "usable") || probeCountsTowardVerdict(res) {
		t.Fatal("未标定的家族不能计入有效样本")
	}
	findings := BuildReport([]Result{res}, "qwen3.5").Findings
	if len(findings) != 1 || findings[0].Score != 0 || findings[0].Status != findingStatusNotApplicable {
		t.Fatalf("应保留一条 0 分 not_applicable 提示, 得到 %+v", findings)
	}
}

// 家族歧义（既是 claude 又是 openai 兼容）：选不出唯一区间 ⇒ 同样只提示。
func TestTokenDeltaAmbiguousFamilyIsNotApplicable(t *testing.T) {
	res := Result{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{
		"method": "differential", "usable": false, "delta": 80, "calibrated": false,
	}}
	findings := BuildReport([]Result{res}, "claude via openai-compatible thing").Findings
	if len(findings) != 1 || findings[0].Status != findingStatusNotApplicable {
		t.Fatalf("多家族必须标 not_applicable, 得到 %+v", findings)
	}
}

// 旧粗估口径（无 method 字段）的阈值兼容：200 不报警、201 得 25 分。
func TestTokenDeltaLegacyEstimateThresholdKept(t *testing.T) {
	cases := []struct {
		delta int
		want  int
	}{{200, 0}, {201, 25}}
	for _, tc := range cases {
		res := Result{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{"delta": tc.delta}}
		findings := BuildReport([]Result{res}, "gpt-5.5").Findings
		got := 0
		if len(findings) > 0 {
			got = findings[0].Score
		}
		if got != tc.want {
			t.Fatalf("delta=%d 期望 %d 分, 得到 %+v", tc.delta, tc.want, findings)
		}
	}
}

// ------------------------------------------------------------------ 评分层

// 这是与上游最重要的一处纪律：探针跑不动 ≠ 对方有问题。
func TestProbeFailureNeverScores(t *testing.T) {
	results := []Result{
		{ProbeID: ProbeLiveness, Err: errors.New("connection refused")},
		{ProbeID: ProbeTokenDelta, Err: errors.New("upstream status 502")},
	}
	report := BuildReport(results, "gpt-5")
	if len(report.Findings) != 0 {
		t.Fatalf("探针故障不应产生风险项, 得到 %+v", report.Findings)
	}
	if report.Score != 0 {
		t.Fatalf("风险分应为 0, 得到 %d", report.Score)
	}
	if len(report.Errors) != 2 {
		t.Fatalf("应当记录 2 条探针错误, 得到 %d", len(report.Errors))
	}
	// 一条都没跑通 -> 证据不足，必须与"查过没问题"区分开。
	if report.Verdict != VerdictUnknown {
		t.Fatalf("跑通探针过少时应判 unknown, 得到 %q", report.Verdict)
	}
}

func TestReportVerdictNoneWhenAllClean(t *testing.T) {
	var results []Result
	for _, id := range DefaultProbes() {
		results = append(results, Result{ProbeID: id, OK: true, Data: map[string]any{}})
	}
	report := BuildReport(results, "gpt-5")
	if report.Verdict != VerdictNone {
		t.Fatalf("默认集合全部通过（2/2）时应判 none, 得到 %q", report.Verdict)
	}
	if report.Score != 0 {
		t.Fatalf("风险分应为 0, 得到 %d", report.Score)
	}
}

// 旧报告兼容：退役探针的结果（连同它们的 Err）被整体忽略——
// 不进 Errors/Findings/分母，也不留在展示结果里；退役 ID 不是坏 JSON，更不是错误。
func TestBuildReportIgnoresRetiredProbes(t *testing.T) {
	clean := func(id ProbeID) Result {
		return Result{ProbeID: id, OK: true, Data: map[string]any{}}
	}
	report := BuildReport([]Result{
		clean(ProbeLiveness),
		clean(ProbeTokenDelta),
		{ProbeID: ProbeID("signature"), OK: true, Data: map[string]any{}},
		{ProbeID: ProbeID("glitch"), Err: errors.New("upstream status 502")},
	}, "gpt-5")
	if len(report.Results) != 2 {
		t.Fatalf("退役结果应被过滤, 得到 %d 条", len(report.Results))
	}
	if len(report.Errors) != 0 {
		t.Fatalf("退役探针的错误不应进 Errors, 得到 %+v", report.Errors)
	}
	if len(report.Findings) != 0 || report.Score != 0 {
		t.Fatalf("退役结果不应产出风险项, 得到 %+v", report.Findings)
	}
	// 过滤后按本次实际集合计数：留存 2/2 全跑通 → none。
	if report.Verdict != VerdictNone {
		t.Fatalf("留存集合 2/2 全跑通应判 none, 得到 %q", report.Verdict)
	}
}

// 阳性风险不能被"证据数量"盖过去：只要有实质（正分）风险项，就绝不能显示
// none/unknown，哪怕干净探针够多；反向也一样，只有一条风险探针、其余全失败
// （usable=0）时仍是风险而非"证据不足"。判定新契约靠总分为零，不靠把风险分抬高或压低。
func TestSubstantiveRiskNeverMaskedByProbeCount(t *testing.T) {
	sufficient := BuildReport([]Result{
		{ProbeID: ProbeLiveness, OK: false, Data: map[string]any{"truncated": false}}, // high 50
		{ProbeID: ProbeTokenDelta, OK: true, Data: map[string]any{}},
		{ProbeID: ProbeFingerprint, OK: true, Data: map[string]any{"fingerprint_decision": "scorable"}},
	}, "gpt-5")
	if sufficient.Score == 0 {
		t.Fatalf("实质风险不应被清零，得到 %d", sufficient.Score)
	}
	if sufficient.Verdict != VerdictMedium {
		t.Fatalf("单条 50 分风险应判 medium，不能因证据充足就判 none/unknown，得到 %q", sufficient.Verdict)
	}

	// usable=0 也吞不掉正分：连通回错串(50) + 其余全报错，仍按风险档位上报。
	// （worker 侧的"全挂重试"判定必须以 total>0 为先，见集成验收清单。）
	insufficient := BuildReport([]Result{
		{ProbeID: ProbeLiveness, OK: false, Data: map[string]any{"truncated": false}}, // high 50
		{ProbeID: ProbeTokenDelta, Err: errors.New("boom")},
	}, "gpt-5")
	if insufficient.Verdict == VerdictUnknown || insufficient.Verdict == VerdictNone {
		t.Fatalf("有阳性风险时不得判 unknown/none，得到 %q", insufficient.Verdict)
	}
	if len(insufficient.Errors) != 1 {
		t.Fatalf("token_delta 的错误应进 Errors, 得到 %+v", insufficient.Errors)
	}
}

func TestReportScoreIsCappedAtHundred(t *testing.T) {
	// 人为堆出超过 100 的风险项，验证封顶：三条连通失败 = 150 分 > 100。
	results := []Result{
		{ProbeID: ProbeLiveness, OK: false, Data: map[string]any{"truncated": false}},
		{ProbeID: ProbeLiveness, OK: false, Data: map[string]any{"truncated": false}},
		{ProbeID: ProbeLiveness, OK: false, Data: map[string]any{"truncated": false}},
	}
	report := BuildReport(results, "gpt-5")
	if report.Score != 100 {
		t.Fatalf("风险分应封顶 100, 得到 %d", report.Score)
	}
	if report.Verdict != VerdictHigh {
		t.Fatalf("应判 high, 得到 %q", report.Verdict)
	}
}

// 取值助手在缺字段时必须安静退化，绝不能在审计路径上 panic。
func TestDataHelpersTolerateMissingKeys(t *testing.T) {
	var data map[string]any
	if boolOf(data, "truncated") {
		t.Fatal("nil map 应返回 false")
	}
	if intOf(data, "delta") != 0 {
		t.Fatal("nil map 应返回 0")
	}
	if stringSliceOf(data, "x") != nil {
		t.Fatal("nil map 应返回 nil 切片")
	}
	wrong := map[string]any{"delta": "not-an-int", "truncated": 1}
	if intOf(wrong, "delta") != 0 || boolOf(wrong, "truncated") {
		t.Fatal("类型不符时应退化为零值")
	}
}

func TestRunProbeUnknownIDFails(t *testing.T) {
	res := RunProbe(context.Background(), ProbeID("nope"), echoLivenessSender())
	if res.Err == nil {
		t.Fatal("未知探针应当报错")
	}
}

func TestRunStopsOnCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	results := Run(ctx, []ProbeID{ProbeLiveness, ProbeTokenDelta}, echoLivenessSender())
	if len(results) != 2 {
		t.Fatalf("应返回 2 项, 得到 %d", len(results))
	}
	for _, res := range results {
		if res.Err == nil {
			t.Fatalf("取消后不应继续执行探针: %+v", res)
		}
	}
}

// 金测：Δ=80 的标定值必须与真实编码器（o200k_base / cl100k_base）逐词数出来的
// 结果一致，并与生产探针的实测 Δ 对上。从退役前版本迁回，代码逐字未改。
func TestTokenDeltaGoldenDeltaOnRealEncodings(t *testing.T) {
	const (
		wantDelta  = 80 // 独立字面量：80 个重复词，每个计 1 token
		basePrompt = "Reply with exactly: ok"
		unit       = " apple" // 前导空格形态：两套编码都切 1 token
	)
	if tokenDeltaBasePrompt != basePrompt {
		t.Fatalf("生产基准题面 = %q, 金测写死的是 %q", tokenDeltaBasePrompt, basePrompt)
	}
	if tokenDeltaRepeats != wantDelta {
		t.Fatalf("生产重复词数 = %d, 金测写死的是 %d", tokenDeltaRepeats, wantDelta)
	}

	longPrompt := basePrompt + strings.Repeat(unit, wantDelta)

	count := func(t *testing.T, c *codec.Codec, text string) int {
		t.Helper()
		n, err := c.Count(text)
		if err != nil {
			t.Fatalf("%s 分词失败: %v", c.GetName(), err)
		}
		return n
	}

	for _, tc := range []struct {
		class string
		codec *codec.Codec
	}{
		{"o200k", codec.NewO200kBase()},
		{"cl100k", codec.NewCl100kBase()},
	} {
		t.Run(tc.class, func(t *testing.T) {
			// 词表口径：单独的 " apple" 恰 1 个 token。
			if n := count(t, tc.codec, unit); n != 1 {
				t.Fatalf("%s 对 %q 计 %d token, 期望 1", tc.codec.GetName(), unit, n)
			}
			baseN := count(t, tc.codec, basePrompt)
			longN := count(t, tc.codec, longPrompt)
			if got := longN - baseN; got != wantDelta {
				t.Fatalf("%s: 长题 %d − 短题 %d = Δ %d, 期望 %d",
					tc.codec.GetName(), longN, baseN, got, wantDelta)
			}
			// 生产标定表必须等于真实编码数出来的值。
			if got, ok := tokenDeltaExpectedByEncoding[tc.class]; !ok || got != wantDelta {
				t.Fatalf("标定表 %q = %d/%v, 真实编码 Δ = %d", tc.class, got, ok, wantDelta)
			}
		})
	}

	// 标定只在唯一且已标定的家族（openai）生效。
	if expected, ok := tokenDeltaCalibratedDelta([]string{"openai"}); !ok || expected != wantDelta {
		t.Fatalf("openai 家族应标定 %d, 得到 %d/%v", wantDelta, expected, ok)
	}
	if _, ok := tokenDeltaCalibratedDelta([]string{"openai", "anthropic"}); ok {
		t.Fatal("多家族歧义不应标定")
	}
	if _, ok := tokenDeltaCalibratedDelta(nil); ok {
		t.Fatal("无家族不应标定")
	}

	// 端到端：探针真发两条题面，计数走真实的 o200k_base（+ 固定脚手架前缀也抵消）。
	o200k := codec.NewO200kBase()
	const overhead = 7
	var prompts []string
	s := stubSender{fn: func(ask modelverify.Ask) (modelverify.Response, error) {
		prompts = append(prompts, ask.Prompt)
		n, err := o200k.Count(ask.Prompt)
		if err != nil {
			return modelverify.Response{}, err
		}
		return modelverify.Response{
			Content: "ok",
			Usage:   modelverify.Usage{Prompt: overhead + n, Completion: 1},
		}, nil
	}}

	res := runProbe(context.Background(), ProbeTokenDelta, s, "gpt-5.5")
	if res.Err != nil {
		t.Fatalf("probe error: %v", res.Err)
	}
	if len(prompts) != 2 {
		t.Fatalf("应恰好发两条题面, 实际 %d: %v", len(prompts), prompts)
	}
	if prompts[0] != basePrompt || prompts[1] != longPrompt {
		t.Fatalf("题面漂了:\n  got  %q / %q\n  want %q / %q", prompts[0], prompts[1], basePrompt, longPrompt)
	}
	if delta := intOf(res.Data, "delta"); delta != wantDelta {
		t.Fatalf("探针实测 Δ = %d, 期望 %d（o200k_base 逐词计数）", delta, wantDelta)
	}
	if !boolOf(res.Data, "delta_is_golden") {
		t.Fatalf("Δ 应命中金测, data=%v", res.Data)
	}
	if findings := BuildReport([]Result{res}, "gpt-5.5").Findings; len(findings) != 0 {
		t.Fatalf("标定值上不应报警, 得到 %+v", findings)
	}
}

// 提取顺序：信封挂在首条（退役）结果上时，BuildReport 必须先取 provenance
// 再过滤退役结果——顺序反了会把来源线索一起丢掉。
func TestProvenanceExtractedBeforeRetiredFilter(t *testing.T) {
	clean := func(id ProbeID) Result {
		return Result{ProbeID: id, OK: true, Data: map[string]any{}}
	}
	results := []Result{
		{ProbeID: ProbeID("signature"), OK: true, Data: map[string]any{}},
		clean(ProbeLiveness),
		clean(ProbeTokenDelta),
	}
	attachProvenance(results, ProvenanceSummary{Observed: 2})

	report := BuildReport(results, "gpt-5.5")
	if report.Provenance.Observed != 2 {
		t.Fatalf("信封汇总应被提取, 得到 %+v", report.Provenance)
	}
	if len(report.Results) != 2 {
		t.Fatalf("退役结果应被过滤, 得到 %d 条", len(report.Results))
	}
	// 过滤后 2/2 全跑通：分母按本次实际集合算，不因退役项缺席而误判 unknown。
	if report.Verdict != VerdictNone {
		t.Fatalf("留存 2/2 全跑通应判 none, 得到 %q", report.Verdict)
	}
	// 展示副本里不得残留内部信封键。
	for _, res := range report.Results {
		if _, ok := res.Data["provenance"]; ok {
			t.Fatal("provenance 内部键不应残留在展示结果里")
		}
	}
}
