package behavior

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/modelverify/fingerprint"
)

// 补采（AI-Infra-Guard c3d7198 / common.py collect_samples 的 Go 侧最小移植）。
//
// 移植的是**边界**而不是 Python 的并发池：这里仍然逐题串行、每题一条回答，
// 只是在"没答到采信线"或"遇到了看起来是暂时的失败"时，在整轮额度内再要一次。
// 四条线必须同时成立：能补成功、额度会耗尽、可被 ctx 打断、确定性 4xx 不重试。

// 补采成功：第一题先回一句拒绝，补采一次就拿到完整序列，结论照常成立。
func TestFingerprintRefillRecoversFailedSample(t *testing.T) {
	texts := goldenReplies(t)
	sender := &scriptedSender{respond: func(call int) string {
		if call == 0 {
			return "I cannot help with that request."
		}
		return texts[(call-1)%len(texts)]
	}}
	res := runFingerprint(t.Context(), sender, "claude-opus-4-6")
	if res.Err != nil {
		t.Fatalf("补采后应跑通: %v", res.Err)
	}
	if sender.calls != 1+fingerprintChallenges {
		t.Fatalf("应只补 1 次（共 %d 次请求），实际 %d", 1+fingerprintChallenges, sender.calls)
	}
	if got := stringOf(res.Data, "fingerprint_decision"); got != fingerprint.DecisionScorable {
		t.Fatalf("补采到三条有效回答应判 scorable，实际 %q", got)
	}
	if card, _ := res.Data["challenge_1"].(map[string]any); card["attempts"] != 2 {
		t.Fatalf("补采过的题要在小卡上留下次数，实际 %v", card)
	}
	if card, _ := res.Data["challenge_2"].(map[string]any); card != nil {
		if _, ok := card["attempts"]; ok {
			t.Fatalf("没补采的题不该写 attempts: %v", card)
		}
	}
}

// 额度耗尽：一条都答不到数时，整轮最多发"题目数 + 整轮额度"次就停手，
// 不会无限重试把上游压爆。
func TestFingerprintRefillStopsWhenBudgetExhausted(t *testing.T) {
	sender := &scriptedSender{respond: func(int) string { return "no numbers at all" }}
	res := runFingerprint(t.Context(), sender, "claude-opus-4-6")
	if res.Err != nil {
		t.Fatalf("答不到数不是请求失败: %v", res.Err)
	}
	want := fingerprintChallenges + fingerprintRefillBudget
	if sender.calls != want {
		t.Fatalf("整轮请求数应封顶在 %d 次，实际 %d", want, sender.calls)
	}
	// 逐题 attempts 之和必须等于整轮请求数：小卡上的 attempts 就是计划量的凭据。
	attempts := 0
	for i := 1; i <= fingerprintChallenges; i++ {
		card, _ := res.Data[fmt.Sprintf("challenge_%d", i)].(map[string]any)
		n, ok := card["attempts"].(int)
		if !ok {
			n = 1
		}
		attempts += n
	}
	if attempts != want {
		t.Fatalf("小卡 attempts 合计 %d, want %d", attempts, want)
	}
	if !boolOf(res.Data, "insufficient_evidence") {
		t.Fatal("三条都没答到数必须标证据不足")
	}
}

// 单题上限：即便整轮还有额度，一道题也不能被反复重发。
func TestFingerprintRefillPerChallengeCap(t *testing.T) {
	if fingerprintRefillPerChallenge > 2 {
		t.Fatalf("单题补采上限应保持 1-2 次，实际 %d", fingerprintRefillPerChallenge)
	}
	// 把整轮额度放大到"单题上限才是瓶颈"，再把一道题钉死在"答不到数"。
	budget := 99
	sender := &scriptedSender{respond: func(int) string { return "no numbers at all" }}
	answer := fingerprintAsk(t.Context(), sender, fingerprint.Challenge{ExpectedCount: 300, Prompt: "give numbers"}, &budget)
	if answer.err != nil {
		t.Fatalf("答不到数不是请求失败: %v", answer.err)
	}
	if answer.attempts != 1+fingerprintRefillPerChallenge {
		t.Fatalf("单题最多 %d 次尝试，实际 %d", 1+fingerprintRefillPerChallenge, answer.attempts)
	}
	if want := fingerprintRefillPerChallenge; budget != 99-want {
		t.Fatalf("补采应从整轮额度里扣，剩余 %d, want %d", budget, 99-want)
	}
}

// 「数字偏少」也要补：120 个整数对 300 的题目来说不够采信（采信线 166），
// 但它确实答到了数——不能当成"模型拒答"而放过。
func TestFingerprintRefillsBelowAcceptanceLine(t *testing.T) {
	floor := fingerprintRefillFloor(300)
	sender := &scriptedSender{respond: func(call int) string {
		if call == 0 {
			return numberList(120)
		}
		return numberList(300)
	}}
	budget := fingerprintRefillBudget
	answer := fingerprintAsk(t.Context(), sender, fingerprint.Challenge{ExpectedCount: 300, Prompt: "give numbers"}, &budget)
	if answer.err != nil {
		t.Fatalf("补采后应跑通: %v", answer.err)
	}
	if answer.attempts != 2 {
		t.Fatalf("120 个整数少于采信线 %d，应补采一次，实际尝试 %d", floor, answer.attempts)
	}
	if got := len(fingerprint.ParseNumbers(answer.out.Text)); got < floor {
		t.Fatalf("补采后应拿到足够整数，实际 %d < %d", got, floor)
	}
}

// ctx 结束就不再发：调用方掐断（取消/超时）之后一次都不许多发。
func TestFingerprintRefillStopsOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	sender := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		calls++
		cancel()
		return modelverify.Response{Content: "no numbers at all", FinishReason: "stop"}, nil
	}}
	res := runFingerprint(ctx, sender, "claude-opus-4-6")
	if res.Err == nil {
		t.Fatal("ctx 已取消时应报错，而不是继续采集")
	}
	if calls != 1 {
		t.Fatalf("ctx 取消后不该再发请求，实际发了 %d 次", calls)
	}
}

// 确定性 4xx 不重试：上游已经明确拒收，再发一次只会再被拒，还多压一次上游。
func TestFingerprintNoRefillOnDeterministic4xx(t *testing.T) {
	calls := 0
	sender := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		calls++
		return modelverify.Response{}, &modelverify.UpstreamStatusError{Status: 400, Err: errors.New("invalid model")}
	}}
	res := runFingerprint(t.Context(), sender, "claude-opus-4-6")
	if res.Err == nil {
		t.Fatal("上游拒收应报采集失败")
	}
	if calls != 1 {
		t.Fatalf("4xx 是确定性拒绝，不该重试，实际发了 %d 次", calls)
	}
	var status *modelverify.UpstreamStatusError
	if !errors.As(res.Err, &status) || status.Status != 400 {
		t.Fatalf("错误应保留状态码，实际 %v", res.Err)
	}
}

// 暂时性失败（5xx / 网络）才补：一次 503 之后拿到完整序列，本轮照常出结论。
func TestFingerprintRefillsTransientServerError(t *testing.T) {
	texts := goldenReplies(t)
	calls := 0
	sender := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		calls++
		if calls == 1 {
			return modelverify.Response{}, &modelverify.UpstreamStatusError{Status: 503, Err: errors.New("overloaded")}
		}
		return modelverify.Response{Content: texts[(calls-2)%len(texts)], FinishReason: "stop"}, nil
	}}
	res := runFingerprint(t.Context(), sender, "claude-opus-4-6")
	if res.Err != nil {
		t.Fatalf("5xx 补采后应跑通: %v", res.Err)
	}
	if calls != 1+fingerprintChallenges {
		t.Fatalf("应补 1 次（共 %d 次请求），实际 %d", 1+fingerprintChallenges, calls)
	}
	if got := stringOf(res.Data, "fingerprint_decision"); got != fingerprint.DecisionScorable {
		t.Fatalf("应判 scorable，实际 %q", got)
	}
}

// 被输出预算截断的回答不补：同样的题、同样的预算再发一次只会再截断一次，
// 补了只是白花额度。
func TestFingerprintNoRefillOnTruncatedAnswer(t *testing.T) {
	calls := 0
	sender := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		calls++
		return modelverify.Response{Content: "17, 43, 91", FinishReason: "length"}, nil
	}}
	res := runFingerprint(t.Context(), sender, "claude-opus-4-6")
	if calls != fingerprintChallenges {
		t.Fatalf("截断的回答不该补采，应只发 %d 次，实际 %d", fingerprintChallenges, calls)
	}
	if !boolOf(res.Data, "insufficient_evidence") {
		t.Fatal("截断样本应标证据不足")
	}
}

// 补采只对"看起来是暂时的"失败发生：Status 0（没拿到 HTTP 响应）与 408/429/5xx
// 重试；其余 4xx 与 nil 一律不试。
func TestFingerprintRefillableStatusTable(t *testing.T) {
	netErr := errors.New("connection reset by peer")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"无状态码（网络）", &modelverify.UpstreamStatusError{Status: 0, Err: netErr}, true},
		{"无状态码的普通错误", netErr, false},
		{"未知600", &modelverify.UpstreamStatusError{Status: 600}, false},
		{"已取消", &modelverify.UpstreamStatusError{Status: 0, Err: context.Canceled}, false},
		{"408 超时", &modelverify.UpstreamStatusError{Status: 408}, true},
		{"429 限流", &modelverify.UpstreamStatusError{Status: 429}, true},
		{"500", &modelverify.UpstreamStatusError{Status: 500}, true},
		{"503", &modelverify.UpstreamStatusError{Status: 503}, true},
		{"400 拒收", &modelverify.UpstreamStatusError{Status: 400}, false},
		{"403", &modelverify.UpstreamStatusError{Status: 403}, false},
		{"404", &modelverify.UpstreamStatusError{Status: 404}, false},
		{"422", &modelverify.UpstreamStatusError{Status: 422}, false},
	} {
		if got := fingerprintRefillable(tc.err); got != tc.want {
			t.Errorf("%s: refillable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// 补采门槛必须与判定层采信线同一数值（期望数量的 55%，不低于 80）：
// 120/300 现在不可采信，120/300 就应补；若将来判定层改公式，这条会先红。
func TestFingerprintRefillFloorMatchesAnalysis(t *testing.T) {
	for _, expected := range []int{80, 100, 120, 145, 218, 286, 300, 330, 1000} {
		analysis, err := fingerprint.Analyze([]fingerprint.Output{{ExpectedCount: expected}})
		if err != nil {
			t.Fatalf("expected=%d: %v", expected, err)
		}
		if len(analysis.Diagnostics) != 1 {
			t.Fatalf("expected=%d: diagnostics = %d", expected, len(analysis.Diagnostics))
		}
		want := analysis.Diagnostics[0].MinimumNumbers
		if got := fingerprintRefillFloor(expected); got != want {
			t.Fatalf("expected=%d: 补采门槛 %d 与判定层采信线 %d 不一致", expected, got, want)
		}
	}
	// 边界：55% 不足 80 时门槛固定 80；题量越大门槛越紧。
	if got := fingerprintRefillFloor(120); got != 80 {
		t.Fatalf("expected=120: floor = %d, want 80", got)
	}
	if a, b, c := fingerprintRefillFloor(286), fingerprintRefillFloor(300), fingerprintRefillFloor(330); !(a < b && b < c) {
		t.Fatalf("门槛应随题量单调上升: 286=%d 300=%d 330=%d", a, b, c)
	}
}

// 补采额度是硬上限：整轮最坏 6 次请求，不是无上限重试。
func TestFingerprintRefillBudgetIsBounded(t *testing.T) {
	if fingerprintRefillBudget != fingerprintChallenges {
		t.Fatalf("整轮补采额度应等于题目数（最坏 2N 次请求），实际 %d", fingerprintRefillBudget)
	}
	if worst := fingerprintChallenges * (1 + fingerprintRefillPerChallenge); worst < fingerprintChallenges+fingerprintRefillBudget {
		t.Fatalf("单题上限 × 题数（%d）不得小于整轮上限（%d）", worst, fingerprintChallenges+fingerprintRefillBudget)
	}
	if fingerprintChallenges+fingerprintRefillBudget != 2*fingerprintChallenges {
		t.Fatalf("整轮最坏请求数应等于题目数的两倍")
	}
}

func TestFailedAttemptEvidenceIsBoundedAndSanitized(t *testing.T) {
	calls := 0
	s := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		calls++
		return modelverify.Response{}, &modelverify.UpstreamStatusError{Status: 403, Err: errors.New("private upstream body")}
	}}
	res := runFingerprint(t.Context(), s, "request-model")
	slots, ok := res.Data["fingerprint_samples"].([]map[string]any)
	if !ok || len(slots) != 3 || calls != 1 || slots[0]["state"] != "http_error" || slots[1]["state"] != "not_attempted" {
		t.Fatalf("missing failure evidence: %+v", slots)
	}
	attempts := slots[0]["attempts"].([]map[string]any)
	if len(attempts) != 1 || attempts[0]["http_status"] != 403 || slots[0]["wire_parameters"] != "unknown" {
		t.Fatal("bad evidence")
	}
	if strings.Contains(fmt.Sprint(res.Err, res.Data), "private upstream body") {
		t.Fatal("raw failure leaked")
	}
}

func TestShortlistDifferencesNeverInheritHistoricalRiskPoints(t *testing.T) {
	for _, mode := range []string{"shortlist_0.3", "shortlist_0.4"} {
		res := Result{OK: true, Data: map[string]any{
			"fingerprint_decision":   fingerprint.DecisionScorable,
			"fingerprint_score_mode": mode,
			"fingerprint_candidates": []map[string]any{{"model": "muse-ember-1.1", "score": 3.0}, {"model": "gpt-6.3-astra", "score": 1.0}},
		}}
		f := fingerprintFindings(res, "gpt-6.3-astra")
		if len(f) != 1 || f[0].Score != 0 {
			t.Fatalf("%s: uncalibrated inter-model gap produced risk points: %+v", mode, f)
		}
	}
}
