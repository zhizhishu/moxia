package gemini

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/octopus/internal/transformer/model"
)

// 别名必须归并，否则整个 thinkingConfig 被丢掉。
//
// 背景：本函数曾经只用 TrimSpace+ToLower 归一，然后直接查 model.EffortBudget。
// 客户端写 "x-high"/"extra-high"/"very-high"（别名表里的写法）时查不到，
// 于是返回 (0,false)——调用点据此**整个不发 thinkingConfig**。用户以为"比 high
// 更强"，实际拿到的可能是模型默认行为甚至无思考。GLM 早已走共享判据。
func TestReasoningToThinkingBudgetMergesAliases(t *testing.T) {
	cases := map[string]int32{
		"x-high":     geminiBudgetTopPro,
		"extra-high": geminiBudgetTopPro,
		"very-high":  geminiBudgetTopPro,
		"xhigh":      geminiBudgetTopPro,
		"extra_high": geminiBudgetTopPro,
	}
	for input, want := range cases {
		got, ok := reasoningToThinkingBudget(input, "gemini-2.5-pro")
		if !ok {
			t.Errorf("reasoningToThinkingBudget(%q): ok=false（effort 别名没被归并，thinkingConfig 会被整个丢掉）", input)
			continue
		}
		if got != want {
			t.Errorf("reasoningToThinkingBudget(%q) = %d, want %d", input, got, want)
		}
	}
}

// 上限必须分型号。
//
// 依据参考项目 registry/models/models.json：
//   gemini-2.5-pro   thinking.max = 32768
//   gemini-2.5-flash thinking.max = 24576
//
// 本仓曾经只有一个 32768 通吃，于是 xhigh/max 在 flash 上会发 32768 ——
// 超出上游允许上限。发小了只是思考少一点，发大了是 400 直接失败。
func TestReasoningToThinkingBudgetRespectsPerModelCeiling(t *testing.T) {
	cases := []struct {
		model string
		want  int32
	}{
		{"gemini-2.5-pro", geminiBudgetTopPro},
		{"gemini-2.5-flash", geminiBudgetTopFlash},
		{"gemini-2.5-flash-lite", geminiBudgetTopFlash},
		// 未知型号保守取小的：宁可思考少，不要 400
		{"gemini-future-model", geminiBudgetTopFlash},
	}
	for _, tc := range cases {
		for _, effort := range []string{"xhigh", "max"} {
			got, ok := reasoningToThinkingBudget(effort, tc.model)
			if !ok {
				t.Errorf("%s/%s: ok=false, want a budget", tc.model, effort)
				continue
			}
			if got > tc.want {
				t.Errorf("%s/%s: budget %d 超过该型号上限 %d（上游会 400）", tc.model, effort, got, tc.want)
			}
			if got != tc.want {
				t.Errorf("%s/%s: budget = %d, want %d", tc.model, effort, got, tc.want)
			}
		}
	}
}

// Gemini 把思考量与可见输出报成并列两栏（usageMetadata.candidatesTokenCount +
// thoughtsTokenCount），归一化后两者都落在内部的 completion_tokens /
// completion_tokens_details.reasoning_tokens 上。之后在 op 层已经不可能从数字上分辨
// “思考算在里面”还是“并列”，所以转换时必须留下解释标记。
//
// 注意后半段的“即使这次没思考”两个用例：并列是**协议的形状**，不是样本的属性。
// 若只在 thoughtsTokenCount>0 时才打标，那些本次没思考的 Gemini 请求就会被
// 当成 OpenAI 口径（“有 reasoning 明细 => completion 含思考”），下游一扣就把
// 可见输出扣成负数。
func TestConvertGeminiToLLMResponseMarksSeparateReasoningTokens(t *testing.T) {
	const candidates = `"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}]`
	cases := []struct {
		name     string
		usage    string
		wantReas int64
	}{
		{"with thoughts", `{"promptTokenCount":10,"candidatesTokenCount":7,"thoughtsTokenCount":120,"totalTokenCount":137}`, 120},
		{"explicit zero thoughts", `{"promptTokenCount":10,"candidatesTokenCount":7,"thoughtsTokenCount":0,"totalTokenCount":17}`, 0},
		// 官方在“没有思考”时干脆不写这个字段：同样必须打标。
		{"missing thoughts field", `{"promptTokenCount":10,"candidatesTokenCount":7,"totalTokenCount":17}`, 0},
	}
	for _, tc := range cases {
		for _, isStream := range []bool{false, true} {
			name := tc.name
			if isStream {
				name += "/stream"
			}
			t.Run(name, func(t *testing.T) {
				var resp model.GeminiGenerateContentResponse
				if err := json.Unmarshal([]byte(`{`+candidates+`,"usageMetadata":`+tc.usage+`}`), &resp); err != nil {
					t.Fatalf("unmarshal gemini response: %v", err)
				}
				got := convertGeminiToLLMResponse(&resp, isStream)
				if got.Usage == nil {
					t.Fatal("usage must be converted")
				}
				if !got.Usage.SeparateReasoningTokens {
					t.Fatalf("%q: Gemini 的 thoughts 与 candidates 是并列口径，标记必须打上", tc.name)
				}
				// 标记不得改变任何 token 数字：candidates 就是可见输出，不叠 thoughts。
				if got.Usage.CompletionTokens != 7 || got.Usage.PromptTokens != 10 {
					t.Fatalf("%q: tokens changed: prompt=%d completion=%d", tc.name, got.Usage.PromptTokens, got.Usage.CompletionTokens)
				}
				var reasoning int64
				if got.Usage.CompletionTokensDetails != nil {
					reasoning = got.Usage.CompletionTokensDetails.ReasoningTokens
				}
				if reasoning != tc.wantReas {
					t.Fatalf("%q: reasoning tokens = %d, want %d", tc.name, reasoning, tc.wantReas)
				}
			})
		}
	}
}

// 标记是 json:"-" 的内部解释字段：它绝不能出现在任何出站/日志 usage JSON 里。
// 这里把整个 Usage 序列化并按键集合卡住，多一个键就等于改了协议形状。
func TestUsageJSONShapeUnchangedByReasoningProvenance(t *testing.T) {
	usage := &model.Usage{
		PromptTokens:            12,
		CompletionTokens:        34,
		TotalTokens:             46,
		SeparateReasoningTokens: true,
	}
	raw, err := json.Marshal(usage)
	if err != nil {
		t.Fatalf("marshal usage: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("unmarshal usage: %v", err)
	}
	for key := range wire {
		switch key {
		case "prompt_tokens", "completion_tokens", "total_tokens", "prompt_tokens_details", "completion_tokens_details":
		default:
			t.Fatalf("usage json gained an unexpected key %q: %s", key, raw)
		}
	}
	if len(wire) != 5 {
		t.Fatalf("usage json shape changed: %s", raw)
	}
}
