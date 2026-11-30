package fingerprint_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/modelverify/behavior"
	"github.com/zhizhishu/octopus/internal/modelverify/fingerprint"
)

// 指纹探针「输出额度被思考吃光」的判定。
//
// 默认开思考的模型（GLM / DeepSeek 等）即使探针要求关思考，上游也可能直接无视：
// 推理把单题 4096 的输出额度用完后，正文要么是空的、要么被 length 截断。这类
// 样本本来就不该进分布比对，但用户以前只看到一句「证据不足」，看不出原因，
// 也就想不到「去把这个渠道的思考关掉」。
//
// 四个场景 + 两条条件边界：
//   - 三题全命中（含"空正文但没报 usage"也命中）→ 结论直接点名关思考；
//   - 一题正常、两题命中 → 正常那题照常排名（不给置信度），另两题各自带原因；
//   - 两题命中、剩一题未过形态门 → 判定仍 not_model、不给排名，结论先提示后解释；
//   - 三题都正常（含"length 但正文完整、无思考用量"不命中）→ 不出现任何耗尽提示。
//
// 逐题原因在原始结果与下发视图（ToView 之后）各核一遍。视图断言只证明数据确实
// 下发到了视图，不是渲染验证——渲染走前端，不归本测试管。
const (
	// wantBudgetSample 必须与 fingerprint 包的 thinkingBudgetSample 同字：
	// 文案漂移会让用户看到两种说法，所以这里钉死原文。
	wantBudgetSample = "思考吃光输出额度"
	// wantBudgetConclusion 对应 thinkingBudgetConclusion。
	wantBudgetConclusion = "上游开着思考，把输出额度吃光，指纹无法判断；请确认该渠道能关思考"
	// wantShapeExplanation 是 not_model 分支原有的形态解释，必须原样保留。
	wantShapeExplanation = "回答不像模型手写：相邻数字的变化方式更像脚本生成、排序或打乱过的数字，未生成排名"

	// wantChallenges 与 behavior 的 fingerprintChallenges 一致：置信度校准的前提。
	wantChallenges = 3
	// wantMaxTokens 与 behavior 的 fingerprintMaxTokens 一致：本次改动不许动额度。
	wantMaxTokens = 4096
)

// TestFingerprintThinkingBudgetAllInvalid：三题全命中 → 命中条件的三种写法各走
// 一条（空正文+正用量、空正文+无用量、非空正文+正用量），结论必须点名原因。
func TestFingerprintThinkingBudgetAllInvalid(t *testing.T) {
	texts := goldenReplies(t)
	replies := []modelverify.Response{
		// 1) 最常见的那种：正文空、结束原因是 length、思考用量占满额度。
		{Content: "", FinishReason: "length", Usage: modelverify.Usage{Reasoning: wantMaxTokens}},
		// 2) 边界：正文空、上游没报 usage —— 没有用量也不能当正常回答。
		{Content: "", FinishReason: "length"},
		// 3) 正文非空但撞上 length 且报了思考用量：半截正文同样不可比。
		{Content: pick(texts, 0), FinishReason: "length", Usage: modelverify.Usage{Reasoning: 2048}},
	}
	assertAllBudgetInvalid(t, replies)
}

// TestFingerprintThinkingBudgetAllEmptyWithUsage：三题全是同一种写法——正文空、
// 结束原因 length、思考用量把 4096 输出额度占满。这是上游无视关思考时最常见的
// 形态，必须单独钉住：上面那条混合边界用例里有一题正文非空，覆盖不到"三题都空"。
func TestFingerprintThinkingBudgetAllEmptyWithUsage(t *testing.T) {
	exhausted := modelverify.Response{
		Content:      "",
		FinishReason: "length",
		Usage:        modelverify.Usage{Reasoning: wantMaxTokens},
	}
	assertAllBudgetInvalid(t, []modelverify.Response{exhausted, exhausted, exhausted})
}

// assertAllBudgetInvalid 是「三题全都因思考吃光输出额度而无效」的共享断言：
// 判 unscorable、三题都不采信、不给排名与概率、报告 0 分、视图判 unknown，
// 总原因与逐题原因都点名去关思考。混合边界与纯耗尽两种输入共用同一套口径，
// 避免将来只改一条用例就把另一条漏掉。
func assertAllBudgetInvalid(t *testing.T, replies []modelverify.Response) {
	t.Helper()
	res, view := runBudgetProbe(t, replies)

	if got := dataString(res.Data, "fingerprint_decision"); got != fingerprint.DecisionUnscorable {
		t.Fatalf("三题都无效应判 unscorable，实际 %q", got)
	}
	if got := dataInt(res.Data, "fingerprint_used_outputs"); got != 0 {
		t.Fatalf("一条都没用上，实际 used_outputs=%d", got)
	}
	if res.Data["fingerprint_probability"] != nil {
		t.Fatalf("没有有效样本却给了概率: %v", res.Data["fingerprint_probability"])
	}
	if candidates, _ := res.Data["fingerprint_candidates"].([]map[string]any); len(candidates) != 0 {
		t.Fatalf("没有有效样本不该给排名，实际 %d 条", len(candidates))
	}
	if !dataBool(res.Data, "insufficient_evidence") {
		t.Fatal("无效样本必须标 insufficient_evidence")
	}
	assertReason(t, res, wantBudgetConclusion)
	assertViewReason(t, view, wantBudgetConclusion)
	assertPerChallengeReason(t, res, []int{0, 1, 2}, nil)
	assertViewPerChallengeReason(t, view, []int{0, 1, 2})
	if view.Verdict != behavior.VerdictUnknown {
		t.Fatalf("三题都没测成应判 unknown（不能读成清白），实际 %q", view.Verdict)
	}
}

// TestFingerprintThinkingBudgetMajority：一题正常 + 两题命中 →
// 正常那题照常参与排名（不足三条所以不给置信度），另两题各自带原因。
func TestFingerprintThinkingBudgetMajority(t *testing.T) {
	texts := goldenReplies(t)
	replies := []modelverify.Response{
		// 第 1 题正常：照常解析、照常进排名。
		{Content: pick(texts, 0), FinishReason: "stop"},
		// 第 2 题：正文是 reasoning_content 回落的（探针层按空样本处理），
		// 结束原因是 length —— 回落标记本身就是额度被思考吃光的证据。
		{Content: pick(texts, 1), ContentFromReasoning: true, FinishReason: "length"},
		// 第 3 题：正文非空，但上游报了思考用量又撞上 length —— 半截正文不可比。
		{Content: pick(texts, 2), FinishReason: "length", Usage: modelverify.Usage{Reasoning: 2048}},
	}
	res, view := runBudgetProbe(t, replies)

	if got := dataString(res.Data, "fingerprint_decision"); got != fingerprint.DecisionPartial {
		t.Fatalf("一题有效应判 partial，实际 %q（reason=%s）", got, dataString(res.Data, "fingerprint_reason"))
	}
	if got := dataInt(res.Data, "fingerprint_used_outputs"); got != 1 {
		t.Fatalf("只该采信 1 条，实际 used_outputs=%d", got)
	}
	candidates, _ := res.Data["fingerprint_candidates"].([]map[string]any)
	if len(candidates) == 0 {
		t.Fatal("有一条有效样本时应给出排名")
	}
	if got := dataString(res.Data, "fingerprint_prediction"); got == "" {
		t.Fatal("有排名就必须给出最像的候选")
	}
	if res.Data["fingerprint_probability"] != nil {
		t.Fatalf("不足三条不该给概率: %v", res.Data["fingerprint_probability"])
	}
	// 关思考提示在前，"为什么只剩一条"在后——两句都得留。
	wantReason := wantBudgetConclusion + "；只有 1 条有效回答，给出的是排名而非置信度"
	assertReason(t, res, wantReason)
	assertViewReason(t, view, wantReason)
	// 第 1 题照常采信；第 2、3 题带原因且不采信。
	assertPerChallengeReason(t, res, []int{1, 2}, []int{0})
	assertViewPerChallengeReason(t, view, []int{1, 2})
}

// TestFingerprintThinkingBudgetKeepsShapeVerdict：两题命中、剩下那题明显不像模型
// 手写 → 判定仍是 not_model、仍不给排名，但结论先给关思考提示、再补形态解释。
func TestFingerprintThinkingBudgetKeepsShapeVerdict(t *testing.T) {
	exhausted := modelverify.Response{
		Content:      "",
		FinishReason: "length",
		Usage:        modelverify.Usage{Reasoning: wantMaxTokens},
	}
	replies := []modelverify.Response{
		// 第 1 题：线性同余脚本凑出来的数字，形态不像模型手写。
		{Content: scriptedNumbers(300), FinishReason: "stop"},
		exhausted,
		exhausted,
	}
	res, view := runBudgetProbe(t, replies)

	if got := dataString(res.Data, "fingerprint_decision"); got != fingerprint.DecisionNotModel {
		t.Fatalf("形态不通过应保持 not_model，实际 %q（reason=%s）", got, dataString(res.Data, "fingerprint_reason"))
	}
	if candidates, _ := res.Data["fingerprint_candidates"].([]map[string]any); len(candidates) != 0 {
		t.Fatalf("not_model 不给排名，实际 %d 条", len(candidates))
	}
	if res.Data["fingerprint_probability"] != nil {
		t.Fatalf("not_model 不该给概率: %v", res.Data["fingerprint_probability"])
	}
	if !dataBool(res.Data, "insufficient_evidence") {
		t.Fatal("not_model 必须标 insufficient_evidence")
	}
	wantReason := wantBudgetConclusion + "；" + wantShapeExplanation
	assertReason(t, res, wantReason)
	assertViewReason(t, view, wantReason)
	// 报告标题必须连“为什么没排名”的具体依据一起留下来：只剩下“像脚本生成”时，
	// 用户看不出到底是排序、打乱还是程序随机数——主卡不得丢掉后端给的这段补充原因。
	for _, must := range []string{"相邻数字", "排序", "打乱"} {
		if !strings.Contains(view.Findings[0].Title, must) {
			t.Fatalf("报告标题丢了具体依据 %q：%s", must, view.Findings[0].Title)
		}
	}
	// 脚本那题数字够、被采信（形态门是另一层）；另两题带额度原因。
	assertPerChallengeReason(t, res, []int{1, 2}, []int{0})
	assertViewPerChallengeReason(t, view, []int{1, 2})
}

// TestFingerprintThinkingBudgetNormal：三题都正常 → 正常思考用量、以及"length 但
// 正文完整且没报用量"都不许被误判成耗尽额度；视图里也不许出现该提示。
func TestFingerprintThinkingBudgetNormal(t *testing.T) {
	texts := goldenReplies(t)
	replies := []modelverify.Response{
		{Content: pick(texts, 0), FinishReason: "stop"},
		// 边界：length + 正文非空 + 没报思考用量 + 无回落标记 → 不命中，照常采信。
		{Content: pick(texts, 1), FinishReason: "length"},
		// 有思考用量但没撞上限（stop）→ 也不命中。
		{Content: pick(texts, 2), FinishReason: "stop", Usage: modelverify.Usage{Reasoning: 1024}},
	}
	res, view := runBudgetProbe(t, replies)

	if got := dataString(res.Data, "fingerprint_decision"); got != fingerprint.DecisionScorable {
		t.Fatalf("三题都有效应判 scorable，实际 %q（reason=%s）", got, dataString(res.Data, "fingerprint_reason"))
	}
	if got := dataInt(res.Data, "fingerprint_used_outputs"); got != wantChallenges {
		t.Fatalf("三题都应采信（含 length 但正文完整那条），实际 used_outputs=%d", got)
	}
	if res.Data["fingerprint_probability"] == nil {
		t.Fatal("三条有效回答应给出概率")
	}
	assertPerChallengeReason(t, res, nil, []int{0, 1, 2})
	assertViewPerChallengeReason(t, view, nil)
	if _, ok := view.Results[0].Data["reason"]; ok {
		t.Fatalf("正常结论不该带结果行原因: %v", view.Results[0].Data["reason"])
	}
	// 视图里逐字段扫子串：不靠整句相等，任何字段都不许出现耗尽额度提示。
	for key, value := range view.Results[0].Data {
		text, ok := value.(string)
		if !ok {
			continue
		}
		if strings.Contains(text, wantBudgetSample) || strings.Contains(text, wantBudgetConclusion) {
			t.Fatalf("视图字段 %s 不该出现耗尽额度提示，实际 %q", key, text)
		}
	}
}

// budgetSender 按次序返回预设回答，并记下每题带出去的输出预算。
type budgetSender struct {
	replies   []modelverify.Response
	calls     int
	maxTokens []int
}

func (s *budgetSender) Ask(_ context.Context, ask modelverify.Ask) (modelverify.Response, error) {
	index := s.calls
	s.calls++
	if ask.MaxTokens != nil {
		s.maxTokens = append(s.maxTokens, *ask.MaxTokens)
	}
	if index >= len(s.replies) {
		return modelverify.Response{}, fmt.Errorf("探针多发了第 %d 题，测试只准备了 %d 条回答", index+1, len(s.replies))
	}
	return s.replies[index], nil
}

// runBudgetProbe 跑一遍指纹探针，并守住"3 题、每题 4096"这条额度前提没被改动。
func runBudgetProbe(t *testing.T, replies []modelverify.Response) (behavior.Result, behavior.ViewReport) {
	t.Helper()
	sender := &budgetSender{replies: replies}
	res := behavior.RunProbe(t.Context(), behavior.ProbeFingerprint, sender)
	if res.Err != nil {
		t.Fatalf("探针执行失败: %v", res.Err)
	}
	if sender.calls != wantChallenges {
		t.Fatalf("应发 %d 题，实际 %d", wantChallenges, sender.calls)
	}
	if len(sender.maxTokens) != wantChallenges {
		t.Fatalf("每题都要带输出预算，实际 %v", sender.maxTokens)
	}
	for i, got := range sender.maxTokens {
		if got != wantMaxTokens {
			t.Fatalf("第 %d 题的输出预算应保持 %d，实际 %d", i+1, wantMaxTokens, got)
		}
	}
	view := behavior.ToView(behavior.BuildReport([]behavior.Result{res}, "claude-opus-4-6"))
	return res, view
}

// assertReason 校验结果行原因与指纹结论字段都等于 want（措辞逐字钉死）。
func assertReason(t *testing.T, res behavior.Result, want string) {
	t.Helper()
	if got := dataString(res.Data, "reason"); got != want {
		t.Fatalf("结果行原因应为 %q，实际 %q", want, got)
	}
	if got := dataString(res.Data, "fingerprint_reason"); got != want {
		t.Fatalf("指纹结论应为 %q，实际 %q", want, got)
	}
}

// assertViewReason：原因必须活到下发视图里（数据下发的证明，不是渲染验证）。
func assertViewReason(t *testing.T, view behavior.ViewReport, want string) {
	t.Helper()
	if len(view.Results) != 1 {
		t.Fatalf("视图应带 1 条探针结果，实际 %d", len(view.Results))
	}
	if got := dataString(view.Results[0].Data, "reason"); got != want {
		t.Fatalf("下发视图里的原因应为 %q，实际 %q", want, got)
	}
	// 判定层必须跟着换口径：以前多数题耗尽时这里还写着"指纹样本不足，仅供参考"
	// 或"三次回答的取值习惯最接近 X"，用户照着做也不知道该去关思考。
	// 必须是低严重度、0 分、标题就是同一句完整原因——不产风险分，也不许换个说法再说一遍。
	if f := view.Findings; len(f) != 1 || f[0].Probe != behavior.ProbeFingerprint ||
		f[0].Severity != behavior.SeverityLow || f[0].Score != 0 || f[0].Title != want {
		t.Fatalf("指纹报告应为低严重度、0 分，标题 %q；实际 %+v", want, f)
	}
	// 报告总分也必须是 0：耗尽额度不产风险分，这条谁都不许改。
	if view.Score != 0 {
		t.Fatalf("耗尽额度不该产风险分，报告总分应为 0，实际 %d", view.Score)
	}
}

// assertPerChallengeReason 在原始结果里校验逐题原因与采信状态；正常题必须连键
// 都没有（不许写 reason: ""）。题目小卡与样本小卡口径必须一致。
func assertPerChallengeReason(t *testing.T, res behavior.Result, wantReason, wantAccepted []int) {
	t.Helper()
	samples, _ := res.Data["fingerprint_samples"].([]map[string]any)
	if len(samples) != wantChallenges {
		t.Fatalf("应有 %d 张样本小卡，实际 %d", wantChallenges, len(samples))
	}
	for i := 0; i < wantChallenges; i++ {
		sample := samples[i]
		want := ""
		if containsInt(wantReason, i) {
			want = wantBudgetSample
		}
		if got := dataString(sample, "reason"); got != want {
			t.Fatalf("第 %d 题的原因应为 %q，实际 %q（%v）", i+1, want, got, sample)
		}
		if _, ok := sample["reason"]; !ok && want != "" {
			t.Fatalf("第 %d 题命中却没写 reason 键: %v", i+1, sample)
		}
		if _, ok := sample["reason"]; ok && want == "" {
			t.Fatalf("第 %d 题没命中却写了 reason 键: %v", i+1, sample)
		}
		if accepted, _ := sample["accepted"].(bool); accepted != containsInt(wantAccepted, i) {
			t.Fatalf("第 %d 题的采信状态应为 %v，实际 %v（%v）",
				i+1, containsInt(wantAccepted, i), accepted, sample)
		}
		card, ok := res.Data[fmt.Sprintf("challenge_%d", i+1)].(map[string]any)
		if !ok {
			t.Fatalf("第 %d 题的题目小卡缺失: %v", i+1, res.Data[fmt.Sprintf("challenge_%d", i+1)])
		}
		if got := dataString(card, "reason"); got != want {
			t.Fatalf("第 %d 题题目小卡的原因应为 %q，实际 %q", i+1, want, got)
		}
		if _, ok := card["reason"]; ok && want == "" {
			t.Fatalf("第 %d 题题目小卡没命中却写了 reason 键: %v", i+1, card)
		}
	}
}

// assertViewPerChallengeReason 在**下发视图**（JSON 往返之后）再核一遍逐题原因。
func assertViewPerChallengeReason(t *testing.T, view behavior.ViewReport, wantReason []int) {
	t.Helper()
	if len(view.Results) != 1 {
		t.Fatalf("视图应带 1 条探针结果，实际 %d", len(view.Results))
	}
	data := view.Results[0].Data
	samples, _ := data["fingerprint_samples"].([]any)
	if len(samples) != wantChallenges {
		t.Fatalf("视图里应有 %d 张样本小卡，实际 %d", wantChallenges, len(samples))
	}
	for i := 0; i < wantChallenges; i++ {
		sample, _ := samples[i].(map[string]any)
		if sample == nil {
			t.Fatalf("视图第 %d 张样本小卡形态异常: %v", i+1, samples[i])
		}
		want := ""
		if containsInt(wantReason, i) {
			want = wantBudgetSample
		}
		if got := dataString(sample, "reason"); got != want {
			t.Fatalf("视图第 %d 题的原因应为 %q，实际 %q", i+1, want, got)
		}
		card, _ := data[fmt.Sprintf("challenge_%d", i+1)].(map[string]any)
		if card == nil {
			t.Fatalf("视图第 %d 题的题目小卡缺失", i+1)
		}
		if got := dataString(card, "reason"); got != want {
			t.Fatalf("视图第 %d 题题目小卡的原因应为 %q，实际 %q", i+1, want, got)
		}
	}
}

// goldenReplies 读参考实现跑出来的真模型回答（第一组）。真模型回答必须能照常
// 过关，否则就分不清"过不了门"是上游开着思考还是我们误伤。
func goldenReplies(t *testing.T) []string {
	t.Helper()
	blob, err := os.ReadFile("testdata/g_full.json")
	if err != nil {
		t.Fatalf("读取黄金数据失败: %v", err)
	}
	var golden []struct {
		Texts []string `json:"texts"`
	}
	if err := json.Unmarshal(blob, &golden); err != nil || len(golden) == 0 || len(golden[0].Texts) == 0 {
		t.Fatalf("黄金数据不可用: %v", err)
	}
	return golden[0].Texts
}

// scriptedNumbers 用线性同余凑一串"脚本生成"的数字：形态与真模型回答差别很大，
// 会被序列形态把关挡成 not_model（口径同 behavior 的脚本回答测试）。
func scriptedNumbers(n int) string {
	out := make([]byte, 0, n*4)
	value := 7
	for i := 0; i < n; i++ {
		if i > 0 {
			out = append(out, ',')
		}
		value = (value*37 + 11) % 355
		v := value + 1
		if v < 10 {
			out = append(out, byte('0'+v))
		} else if v < 100 {
			out = append(out, byte('0'+v/10), byte('0'+v%10))
		} else {
			out = append(out, byte('0'+v/100), byte('0'+(v/10)%10), byte('0'+v%10))
		}
	}
	return string(out)
}

// pick 按下标取黄金正文（黄金组可能只有一条，取模避免越界）。
func pick(texts []string, index int) string {
	return texts[index%len(texts)]
}

// 取值助手与 behavior 包内部口径一致：缺字段/类型不符安静退化成零值，绝不 panic。
func dataString(data map[string]any, key string) string {
	v, _ := data[key].(string)
	return v
}

func dataInt(data map[string]any, key string) int {
	v, _ := data[key].(int)
	return v
}

func dataBool(data map[string]any, key string) bool {
	v, ok := data[key].(bool)
	return ok && v
}

func containsInt(xs []int, want int) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
