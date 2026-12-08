package behavior

import (
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/modelverify/fingerprint"
)

// 新一代型号在**真实判定路径**上的家族/型号匹配。
//
// 只测 InferFamilies 好看不算落地：声明型号在探针里要经过
//   - fingerprint_probe.go 的 declaredCandidate（写法归一后排在参考库第几）；
//   - fingerprint_score.go 的 declaredMatches / modelMatchesDeclared（家族与型号是否相容）；
// 两处都用同一套归一与 modelcatalog.SameFamily 对照。这里逐条钉住这两个落点。

// 参考库里这批型号的 id 用点号分版本（claude-sonnet-5.5），渠道常用连字符
// （claude-sonnet-5-5）。写法差异必须被判成同一个型号，否则每次检测都会误报
// "同族换型号"。
func TestFingerprintDeclaredRankMatchesNewModelSpellings(t *testing.T) {
	for _, tc := range []struct {
		declared string
		bank     string
	}{
		{"ergo-1.0", "ergo-1.0"},
		{"minimax-m4", "minimax-m4"},
		{"qwen4-35b-a3b", "qwen4-35b-a3b"},
		{"step-5", "step-5"},
		{"claude-fable-5-2", "claude-fable-5.2"},
		{"claude-sonnet-5-5", "claude-sonnet-5.5"},
		{"claude-sonnet-5-5-20260101", "claude-sonnet-5.5"},
		{"gpt-6.2-astra", "gpt-6.2-astra"},
		{"gpt-6.2-sol", "gpt-6.2-sol"},
		{"amazon/ergo-1.0", "ergo-1.0"},
		{"openai/gpt-6.2-sol", "gpt-6.2-sol"},
		{"Claude-Sonnet-5-5", "claude-sonnet-5.5"},
	} {
		results := []fingerprint.Candidate{
			{Model: "some-other-model", Family: "other", Score: 4.9},
			{Model: tc.bank, Family: "bank", Score: 3.1},
		}
		rank, candidate := declaredCandidate(results, tc.declared)
		if rank != 2 || candidate == nil || candidate.Model != tc.bank {
			t.Fatalf("%q 应在参考库里认出 %q（第 2 名），实际 rank=%d candidate=%+v",
				tc.declared, tc.bank, rank, candidate)
		}
	}
	// 库里没有的型号不硬凑名次。
	if rank, candidate := declaredCandidate([]fingerprint.Candidate{{Model: "ergo-1.0"}}, "ergo-1.0-turbo"); rank != 0 || candidate != nil {
		t.Fatalf("库外型号不该给出名次，实际 rank=%d candidate=%+v", rank, candidate)
	}
}

// 这批型号必须能在判定层"对上"或"对不上"，而不是永远落到"认不出家族、无法比较"。
func TestFingerprintFindingsRecognizeNewModelFamilies(t *testing.T) {
	p := 0.95
	cases := []struct {
		declared    string
		predicted   string
		family      string
		familyName  string
		wantScore   int
		wantContain string
	}{
		// 型号与家族都对上：0 分，且必须写明不能作为正品证明。
		{"ergo-1.0", "ergo-1.0", "ergo", "Amazon Ergo", 0, "不能作为正品证明"},
		{"gpt-6.2-sol", "gpt-6.2-sol", "gpt", "GPT", 0, "不能作为正品证明"},
		// 写法不同（连字符 vs 点号）+ 参考库标签 claude：同一个型号。
		{"claude-fable-5-2", "claude-fable-5.2", "claude", "Claude", 0, "不能作为正品证明"},
		{"claude-sonnet-5-5", "claude-sonnet-5.5", "claude", "Claude", 0, "不能作为正品证明"},
		// 同族不同型号且分差明显：同族降级分，不是跨族不符。
		{"step-5", "step-5-preview", "step", "Step", fingerprintDowngradeScore, "同属"},
		{"qwen4-35b-a3b", "qwen4-max", "qwen", "Qwen", fingerprintDowngradeScore, "同属"},
		// 声明 ergo 却最像 Claude：跨族不符（能识别才有这条结论）。
		{"ergo-1.0", "claude-opus-4.6", "claude", "Claude", fingerprintMismatchScore, "不符"},
	}
	for _, tc := range cases {
		res := fingerprintResult("scorable", tc.predicted, tc.family, tc.familyName, &p,
			fingerprint.Candidate{Model: tc.predicted, DisplayName: tc.predicted, Family: tc.family, FamilyName: tc.familyName, Score: 4.8},
			fingerprint.Candidate{Model: "other", DisplayName: "other", Family: tc.family, FamilyName: tc.familyName, Score: 2.0},
		)
		findings := fingerprintFindings(res, tc.declared)
		if len(findings) != 1 {
			t.Fatalf("%s: 应有 1 条判定，实际 %d", tc.declared, len(findings))
		}
		if findings[0].Score != tc.wantScore {
			t.Fatalf("%s: score = %d, want %d（%s）", tc.declared, findings[0].Score, tc.wantScore, findings[0].Title)
		}
		if tc.wantContain != "" && !strings.Contains(findings[0].Title, tc.wantContain) {
			t.Fatalf("%s: 提示语应含 %q，实际: %s", tc.declared, tc.wantContain, findings[0].Title)
		}
		if tc.wantScore == 0 && tc.wantContain == "不能作为正品证明" {
			if got := findings[0].Title; strings.Contains(got, "无法比较") {
				t.Fatalf("%s: 家族已识别，不该说无法比较: %s", tc.declared, got)
			}
		}
	}
}

// 端到端：真跑一遍指纹探针（同一份真模型回答），声明换成新家族型号，
// 结论必须真的"跨族不符"，而不是"认不出声明家族、无法比较"。
func TestFingerprintProbeEndToEndNewFamilyDeclared(t *testing.T) {
	texts := goldenReplies(t)
	sender := &scriptedSender{respond: func(call int) string { return texts[call%len(texts)] }}

	res := runFingerprint(t.Context(), sender, "ergo-1.0")
	if res.Err != nil {
		t.Fatalf("探针执行失败: %v", res.Err)
	}
	if got := stringOf(res.Data, "fingerprint_decision"); got != fingerprint.DecisionScorable {
		t.Fatalf("真模型回答应判 scorable，实际 %q", got)
	}
	// declaredCandidate 走的是参考库真实名次：ergo-1.0 在库里，必须有名次。
	rank, _ := res.Data["fingerprint_declared_rank"].(int)
	if rank < 1 {
		t.Fatalf("声明型号在参考库里，应给出名次，实际 %v", res.Data["fingerprint_declared_rank"])
	}
	if got := stringOf(res.Data, "fingerprint_declared_model"); got == "" {
		t.Fatal("应带上参考库里对应的型号名")
	}

	findings := fingerprintFindings(res, "ergo-1.0")
	if len(findings) != 1 {
		t.Fatalf("应有 1 条判定，实际 %d", len(findings))
	}
	if strings.Contains(findings[0].Title, "无法比较") {
		t.Fatalf("ergo 家族已可识别，不该落到无法比较: %s", findings[0].Title)
	}
	// 真跑出来的榜首是 Claude：声明 Amazon Ergo → 要么盯住跨族不符（分差够大），
	// 要么说"难以区分"（分差不够）。两者都必须点名声明型号，而不是一句无法比较。
	if !strings.Contains(findings[0].Title, "ergo-1.0") {
		t.Fatalf("结论应点名声明型号: %s", findings[0].Title)
	}
	switch findings[0].Score {
	case 0, fingerprintMismatchScore:
	default:
		t.Fatalf("结论只能是跨族不符或难以区分（0 分），实际 %d（%s）", findings[0].Score, findings[0].Title)
	}
}
