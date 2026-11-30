package behavior

import (
	"testing"

	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/modelverify/fingerprint"
)

// 指纹探针只能读正文（与参考项目 lm-detector 同口径）：答案若来自
// reasoning_content 回落，那串数字就不是「凭第一反应取值」的样本。这里要求
// 采集层把它当空样本；三条都如此时结论必须是证据不足，而不是拿思维链里的数
// 排出一个「最像」的候选。
func TestFingerprintRejectsReasoningFallback(t *testing.T) {
	sender := stubSender{fn: func(modelverify.Ask) (modelverify.Response, error) {
		return modelverify.Response{
			Content:              numberList(300),
			ContentFromReasoning: true,
			FinishReason:         "stop",
		}, nil
	}}
	res := runFingerprint(t.Context(), sender, "claude-opus-4-6")
	if res.Err != nil {
		t.Fatalf("探针执行失败: %v", res.Err)
	}
	outputs, _ := res.Data["outputs"].([]fingerprint.Output)
	if len(outputs) != fingerprintChallenges {
		t.Fatalf("应采集 %d 条样本，实际 %d", fingerprintChallenges, len(outputs))
	}
	for i, o := range outputs {
		if o.Text != "" {
			t.Fatalf("第 %d 条回答来自思维链回落，采集层必须当空样本，实际 %q", i+1, o.Text)
		}
	}
	// 题位、题号、期望数量必须保留：判定层靠它们解释「缺的是哪一条」。
	if ids, _ := res.Data["challenge_ids"].([]string); len(ids) != fingerprintChallenges {
		t.Fatalf("题号必须保留，实际 %v", res.Data["challenge_ids"])
	}
	samples, _ := res.Data["fingerprint_samples"].([]map[string]any)
	if len(samples) != fingerprintChallenges {
		t.Fatalf("样本小卡应保留 %d 条，实际 %v", fingerprintChallenges, res.Data["fingerprint_samples"])
	}
	for _, s := range samples {
		if parsed, _ := s["parsed"].(int); parsed != 0 {
			t.Fatalf("空样本不该解析出数字，实际 parsed=%v（%v）", s["parsed"], s)
		}
		if accepted, _ := s["accepted"].(bool); accepted {
			t.Fatalf("空样本不该被采信: %v", s)
		}
	}
	if used, _ := res.Data["fingerprint_used_outputs"].(int); used != 0 {
		t.Fatalf("used_outputs = %d, want 0", used)
	}
	if got := stringOf(res.Data, "fingerprint_decision"); got != fingerprint.DecisionUnscorable {
		t.Fatalf("三条全无效应判 unscorable，实际 %q", got)
	}
	if !boolOf(res.Data, "insufficient_evidence") {
		t.Fatalf("证据不足必须标 insufficient_evidence，data=%v", res.Data)
	}
}
