package modeltest

import "testing"

// 61a01374 在正文为空时把 reasoning_content 回落进 Content。回落本身要留
// （身份、复述系统提示词这类文本探针靠它才不采到空样本），但必须标来源：
// 数字类探针（hlwy 取值分布、随机数指纹）见 ContentFromReasoning=true 就得
// 把这格当无效——思维链里的数字不是一次「取值」的答案。
func TestProbeResponseContentSource(t *testing.T) {
	t.Run("正文空时回落并标来源", func(t *testing.T) {
		out := ProbeResponseFrom(openAIProbeResponse("", "思考全文"))
		if out.Content != "思考全文" {
			t.Fatalf("Content = %q, want reasoning 回落", out.Content)
		}
		if !out.ContentFromReasoning {
			t.Fatal("回落进 Content 时必须标 ContentFromReasoning=true（数字探针据此排除该样本）")
		}
		if out.ReasoningContent != "思考全文" {
			t.Fatalf("ReasoningContent = %q, 字段本身必须保持原样", out.ReasoningContent)
		}
	})

	t.Run("正文非空时不回落也不标来源", func(t *testing.T) {
		out := ProbeResponseFrom(openAIProbeResponse("正文", "思考"))
		if out.Content != "正文" {
			t.Fatalf("Content = %q, want 正文（不回落）", out.Content)
		}
		if out.ContentFromReasoning {
			t.Fatal("正文非空时 ContentFromReasoning 必须为 false（否则正常样本会被数字探针丢掉）")
		}
		if out.ReasoningContent != "思考" {
			t.Fatalf("ReasoningContent = %q, want 思考", out.ReasoningContent)
		}
	})
}
