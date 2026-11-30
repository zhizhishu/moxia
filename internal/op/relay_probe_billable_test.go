package op

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zhizhishu/octopus/internal/model"
	transformerModel "github.com/zhizhishu/octopus/internal/transformer/model"
	openaiOutbound "github.com/zhizhishu/octopus/internal/transformer/outbound/openai"
	"github.com/zhizhishu/octopus/internal/utils/tokenizer"
)

// 本文件的测试钉死 2026-10-27 生产误报修复（工具调用/推理/媒体/折叠分母）。
// 每条「不报」的用例都对应一类真实误报形态；变异自检（删掉对应修复）
// 必须能让这些用例红出来。

// toolCallBody 造一个"短正文 + 一条工具调用"的响应——智能体流量的典型形状。
func toolCallBody(content, toolArgs string) string {
	b, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"finish_reason": "tool_calls",
			"message": map[string]any{
				"role":    "assistant",
				"content": content,
				"tool_calls": []any{map[string]any{
					"id":   "call_1",
					"type": "function",
					"function": map[string]any{
						"name":      "bash",
						"arguments": toolArgs,
					},
				}},
			},
		}},
	})
	return string(b)
}

// TestRelayProbeCharTokenRatioCountsToolCallArguments 守生产那条误报：
// 13 字正文 + 一条 bash 命令 = 120 output token。只数正文会算出 0.11 字/token
// 报"灌水"；把工具参数也数进来，比值落回正常区间，不该报。
func TestRelayProbeCharTokenRatioCountsToolCallArguments(t *testing.T) {
	// 工具参数约 300 字符：(13+300)/120 ≈ 2.6，落在 1.2–10 区间。
	args := `{"command": "cd /some/project && agent-browser-cli exec --tab 1184438179 ` +
		`--file _eval/poll_task.js 2>&1 | python -c \"import json,sys; d=json.load(sys.stdin); ` +
		`print(d.get('result',{}).get('js_return') or json.dumps(d)[:600])\"", "timeoutMs": 150000}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "kimi-k3",
		InputTokens:     1000,
		OutputTokens:    120,
		TotalTokens:     1120,
		ResponseContent: toolCallBody("全绿。查基线任务出分没有。", args),
	})
	if f := findCode(res, model.ProbeCodeCharTokenRatio); f != nil {
		t.Fatalf("工具调用回复不该触发字符/token 报警，实际 %s", f.Title)
	}
}

// TestRelayProbeCharTokenRatioSkipsLowSideWithReasoning 守方向感知：
// 推理型请求（reasoning_effort）下，不可见推理的质量没有上界，低位比值
// （疑似灌水）不可判——整条跳过。
func TestRelayProbeCharTokenRatioSkipsLowSideWithReasoning(t *testing.T) {
	req := `{"model":"kimi-k3","reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "kimi-k3",
		InputTokens:     100,
		OutputTokens:    120,
		TotalTokens:     220,
		RequestContent:  req,
		ResponseContent: chatBody("短回复"),
	})
	if f := findCode(res, model.ProbeCodeCharTokenRatio); f != nil {
		t.Fatalf("推理型请求的低位比值不该报，实际 %s", f.Title)
	}
}

// TestRelayProbeCharTokenRatioSkipsBothSidesWhenThinkingRequestedWithoutDetail
// Hark 最终裁决②：请求要了思考、上游却没给 reasoning_tokens 时，**高低位、区间内**
// 一律不比值，只留中性说明（不写 Checked），因为推理到底占了多少 token 不可知。
// 高位“推理解释不了”只在没要思考或明细缺失以外的情形才成立。
func TestRelayProbeCharTokenRatioSkipsBothSidesWhenThinkingRequestedWithoutDetail(t *testing.T) {
	req := `{"model":"kimi-k3","reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`
	longText := strings.Repeat("这是一段相当长的输出内容，用来把字符/token 比值顶到上界之外。", 30)
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "kimi-k3",
		InputTokens:     100,
		OutputTokens:    30, // 近 2000 字 / 30 token ≈ 60+，远超上限 10
		TotalTokens:     130,
		RequestContent:  req,
		ResponseContent: chatBody(longText),
	})
	if f := findCode(res, model.ProbeCodeCharTokenRatio); f != nil {
		t.Fatalf("要了思考又没明细时不准比值，实际 %s", f.Title)
	}
	if f := findCode(res, probeCodeCharTokenRatioUnavailable); f == nil {
		t.Fatal("跳过时必须留中性说明")
	}
	if checkedContains(res, model.ProbeCodeCharTokenRatio) {
		t.Fatal("跳过的检查不许写 Checked")
	}

	// 对照：没要思考时高位越界照报（推理解释不了）。
	plain := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "kimi-k3",
		InputTokens:     100,
		OutputTokens:    30,
		TotalTokens:     130,
		ResponseContent: chatBody(longText),
	})
	if f := findCode(plain, model.ProbeCodeCharTokenRatio); f == nil {
		t.Fatal("没要思考时高位越界必须报出来")
	}
}

// TestRelayProbeCharTokenRatioCountsAllChoices 守多 choice 求和：
// output_tokens 是全部 choice 之和，分子只数第一个会让比值必然偏低。
func TestRelayProbeCharTokenRatioCountsAllChoices(t *testing.T) {
	body := `{"choices":[` +
		`{"finish_reason":"stop","message":{"role":"assistant","content":"` + strings.Repeat("甲", 800) + `"}},` +
		`{"finish_reason":"stop","message":{"role":"assistant","content":"` + strings.Repeat("乙", 800) + `"}}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     100,
		OutputTokens:    100, // 全量 1600/100=16 > 10 触发；只数第一个=8 落区间内
		TotalTokens:     200,
		ResponseContent: body,
	})
	f := findCode(res, model.ProbeCodeCharTokenRatio)
	if f == nil {
		t.Fatal("多 choice 时分子必须求和，否则高位越界被漏掉")
	}
	if f.Confidence != model.RelayProbeConfidenceMedium {
		t.Fatalf("多 choice 应降 medium 置信，实际 %q", f.Confidence)
	}
}

// TestRelayProbeTokenizerResidualCountsToolCallsAndTools 守输入复算同源：
// 智能体请求的大头在历史 tool_calls 参数与顶层 tools——只数 message 文本
// 会系统性低估（生产实证 -43%），数全后上游报值落在容差内，不该报。
func TestRelayProbeTokenizerResidualCountsToolCallsAndTools(t *testing.T) {
	var messages []any
	// 造 200 条 assistant 工具调用历史，参数是智能体流量的大头。
	for i := 0; i < 200; i++ {
		messages = append(messages, map[string]any{
			"role":    "assistant",
			"content": fmt.Sprintf("第 %d 步", i),
			"tool_calls": []any{map[string]any{
				"function": map[string]any{
					"name":      "bash",
					"arguments": fmt.Sprintf(`{"command": "echo step-%d && ls -la /some/dir && cat README.md | head -50"}`, i),
				},
			}},
		})
	}
	tools := []any{map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "bash",
			"description": strings.Repeat("Run a bash command in the workspace and return its output. ", 40),
			"parameters":  map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string", "description": strings.Repeat("the command to run ", 30)}}},
		},
	}}
	req, _ := json.Marshal(map[string]any{"model": "kimi-k3", "messages": messages, "tools": tools})
	full, meta := requestBillableText(string(req))
	if !meta.hasTools || !meta.toolArgsCounted {
		t.Fatalf("复算应数到 tools 与工具参数，meta=%+v", meta)
	}
	local := localCountFromText(t, full)
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "kimi-k3",
		InputTokens:     local + local/10, // 上游报值偏 10%，在 35% 容差内
		OutputTokens:    20,
		TotalTokens:     local + local/10 + 20,
		RequestContent:  string(req),
		ResponseContent: chatBody("ok"),
	})
	if f := findCode(res, model.ProbeCodeTokenizerResidual); f != nil {
		t.Fatalf("数全后偏差在容差内不该报，实际 %s（diff=%v）", f.Title, f.Evidence["relative_diff"])
	}
}

// localCountFromText 在测试里复算本地分词器结果，避免把魔法数字写进测试。
func localCountFromText(t *testing.T, text string) int {
	t.Helper()
	n := tokenizer.CountTokens(text, "kimi-k3")
	if n <= 0 {
		t.Fatalf("本地分词器应能算出正数，得到 %d", n)
	}
	return n
}

// TestRelayProbeTokenizerResidualSkipsLocalEstimate 守同源门槛：
// UsageSource=local_estimate 的数字本来就是我们用同一个分词器估的，
// 再复算比对等于自己核对自己——整条跳过，偏差多大都不报。
func TestRelayProbeTokenizerResidualSkipsLocalEstimate(t *testing.T) {
	prompt := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 200)
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "claude-opus-4-6",
		UsageSource:     model.RelayLogUsageSourceLocalEstimate,
		InputTokens:     6000, // 故意 3 倍偏差
		OutputTokens:    20,
		TotalTokens:     6020,
		RequestContent:  reqBody(prompt),
		ResponseContent: chatBody("ok"),
	})
	if f := findCode(res, model.ProbeCodeTokenizerResidual); f != nil {
		t.Fatalf("本地估算的数字不该参与残差判定，实际 %s", f.Title)
	}
}

// TestRelayProbeTokenizerResidualSkipsMediaParts 守不可计算即跳过：
// 图片占多少 token 无法从存储正文恢复，不猜——整条跳过，不用低置信度硬报。
func TestRelayProbeTokenizerResidualSkipsMediaParts(t *testing.T) {
	req := `{"model":"gpt-5.6","messages":[{"role":"user","content":[` +
		`{"type":"text","text":"` + strings.Repeat("describe this image in detail ", 100) + `"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     90000, // 故意造 3 倍以上偏差
		OutputTokens:    20,
		TotalTokens:     90020,
		RequestContent:  req,
		ResponseContent: chatBody("ok"),
	})
	if f := findCode(res, model.ProbeCodeTokenizerResidual); f != nil {
		t.Fatalf("含图片部件的请求应整条跳过，实际 %s", f.Title)
	}
}

// TestRelayProbeTokenizerResidualUsesFoldedDenominator 守 Anthropic 折叠分母：
// 独占口径 input_tokens=12 只是非缓存部分，真实输入是折叠后的总量。
// 拿 12 当分母会把每条带缓存的 Anthropic 请求报成 +300000% 假残差。
func TestRelayProbeTokenizerResidualUsesFoldedDenominator(t *testing.T) {
	prompt := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 200)
	local := localCount(t, reqBody(prompt))
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:         "claude-opus-4-6",
		InputTokens:            1000, // Anthropic 独占口径：非缓存部分（缓存才是大头）
		CacheFoldedInputTokens: local + local/10,
		OutputTokens:           20,
		TotalTokens:            local + local/10 + 20,
		RequestContent:         reqBody(prompt),
		ResponseContent:        chatBody("ok"),
	})
	if f := findCode(res, model.ProbeCodeTokenizerResidual); f != nil {
		t.Fatalf("折叠分母下偏差在容差内不该报，实际 %s（diff=%v）", f.Title, f.Evidence["relative_diff"])
	}
}

// TestRelayProbeTokenizerResidualConfidenceFactors 守置信度：
// 有 tools 已计入（服务商模板包装不可算）+ 非 o200k 家族（本地分词器不同族）
// → medium，且因子机器可读。
func TestRelayProbeTokenizerResidualConfidenceFactors(t *testing.T) {
	var messages []any
	messages = append(messages, map[string]any{"role": "user", "content": strings.Repeat("check the workspace state ", 100)})
	tools := []any{map[string]any{"type": "function", "function": map[string]any{
		"name": "bash", "description": strings.Repeat("Run commands. ", 20),
	}}}
	req, _ := json.Marshal(map[string]any{"model": "kimi-k3", "messages": messages, "tools": tools})
	full, _ := requestBillableText(string(req))
	local := localCountFromText(t, full)
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "kimi-k3", // 非 o200k 家族
		InputTokens:     local * 3, // 200% 偏差，必须报
		OutputTokens:    20,
		TotalTokens:     local*3 + 20,
		RequestContent:  string(req),
		ResponseContent: chatBody("ok"),
	})
	f := findCode(res, model.ProbeCodeTokenizerResidual)
	if f == nil {
		t.Fatal("3 倍偏差必须报出来")
	}
	if f.Confidence != model.RelayProbeConfidenceMedium {
		t.Fatalf("有界干扰下应为 medium 置信，实际 %q", f.Confidence)
	}
	factors, _ := f.Evidence["confidence_factors"].([]string)
	joined := fmt.Sprint(factors)
	for _, want := range []string{"upstream_templated_tools", "tokenizer_family_mismatch"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("置信因子缺 %s，实际 %v", want, factors)
		}
	}
	if f.Evidence["upstream_input_folded"] == nil || f.Evidence["counted_parts"] == nil {
		t.Fatalf("证据缺 folded 分母或 counted_parts：%v", f.Evidence)
	}
}

// TestRelayProbeEmptyOutputReasoningFieldNotEmpty 守第二个推理字段：
// OpenRouter/Ollama 风格把推理放在 message.reasoning，只认 reasoning_content
// 会把纯推理回复误报成"空回复计了费"。
func TestRelayProbeEmptyOutputReasoningFieldNotEmpty(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"","reasoning":"让我想想这个问题……"}}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     100,
		OutputTokens:    80,
		TotalTokens:     180,
		ResponseContent: body,
	})
	if f := findCode(res, model.ProbeCodeEmptyOutputWithTokens); f != nil {
		t.Fatalf("reasoning 字段是真实产出，不该报空回复，实际 %s", f.Title)
	}
}

// TestRelayProbeEmptyOutputRefusalNotEmpty 守拒答：拒答文本是模型逐字吐出的
// 真实产出，content 为空不等于没有输出。
func TestRelayProbeEmptyOutputRefusalNotEmpty(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":null,"refusal":"抱歉，这个忙我帮不了。"}}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     100,
		OutputTokens:    40,
		TotalTokens:     140,
		ResponseContent: body,
	})
	if f := findCode(res, model.ProbeCodeEmptyOutputWithTokens); f != nil {
		t.Fatalf("拒答是真实产出，不该报空回复，实际 %s", f.Title)
	}
}

// TestRelayProbeEmptyOutputStrippedMediaNotEmpty 守落库剥媒体：日志里媒体数据
// 被换成占位符，占位符在 = 当时确有媒体产出，不能报"空回复计了费"。
func TestRelayProbeEmptyOutputStrippedMediaNotEmpty(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"[image data omitted for storage]"}}]}}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-image-1",
		InputTokens:     100,
		OutputTokens:    900,
		TotalTokens:     1000,
		ResponseContent: body,
	})
	if f := findCode(res, model.ProbeCodeEmptyOutputWithTokens); f != nil {
		t.Fatalf("被剥离的媒体是真实产出，不该报空回复，实际 %s", f.Title)
	}
}

// --- 思考明细 / 用量矛盾（Hark 最终裁决） ---------------------------------

// logBodyFromInternal 复刻 relay/metrics.go 落库那一步的形状：保留 usage、
// 不改写 Choices、不手工填任何字段。
func logBodyFromInternal(t *testing.T, resp *transformerModel.InternalLLMResponse) string {
	t.Helper()
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("内部响应应可序列化：%v", err)
	}
	return string(b)
}

// responsesLogBody 走真实 /v1/responses 出站转换入口，再按落库形状序列化。
func responsesLogBody(t *testing.T, body string) string {
	t.Helper()
	resp, err := (&openaiOutbound.ResponseOutbound{}).TransformResponse(context.Background(),
		&http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))})
	if err != nil {
		t.Fatalf("responses 转换应成功：%v", err)
	}
	return logBodyFromInternal(t, resp)
}

// responsesFixture 造一份 /v1/responses 报文：72 个可见字 + 850 个输出 token。
func responsesFixture(text string, reasoningTokens int) string {
	usage := `{"input_tokens":12,"output_tokens":850,"total_tokens":862`
	if reasoningTokens > 0 {
		usage += fmt.Sprintf(`,"output_tokens_details":{"reasoning_tokens":%d}`, reasoningTokens)
	}
	usage += `}`
	return fmt.Sprintf(`{"id":"resp_1","object":"response","created_at":1,"model":"gpt-5.6",`+
		`"status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant",`+
		`"status":"completed","content":[{"type":"output_text","text":%q}]}],"usage":%s}`,
		text, usage)
}

const xhighRequest = `{"model":"gpt-5.6","reasoning":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}]}`

// TestRelayProbeResponsesReasoningDetailRatio 守 Hark 最终裁决：
// 有思考明细就扣（850-800=50，72/50=1.44 落区间 → 评估过、无告警）；
// 没明细就跳过并出中性说明（不写 Checked、不可疑）。
func TestRelayProbeResponsesReasoningDetailRatio(t *testing.T) {
	visible := strings.Repeat("字", 72)

	// ① 无思考明细 → 跳过 + info，比值不 Checked。
	noDetail := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     12,
		OutputTokens:    850,
		TotalTokens:     862,
		RequestContent:  xhighRequest,
		ResponseContent: responsesLogBody(t, responsesFixture(visible, 0)),
	})
	if f := findCode(noDetail, model.ProbeCodeCharTokenRatio); f != nil {
		t.Fatalf("没有思考明细时不许报比值异常，实际 %s", f.Title)
	}
	note := findCode(noDetail, probeCodeCharTokenRatioUnavailable)
	if note == nil {
		t.Fatal("没有思考明细时必须留 info 说明，不许静默跳过")
	}
	if note.Severity != relayProbeSeverityInfo || note.Confidence != "" {
		t.Fatalf("说明应为 info 且没有置信度，实际 %q/%q", note.Severity, note.Confidence)
	}
	if !strings.Contains(note.Title, "上游未给思考明细，用量对比不评估") {
		t.Fatalf("说明文案必须写清原因，实际 %q", note.Title)
	}
	if note.Evidence["chars"] != 72 || note.Evidence["output_tokens"] != 850 {
		t.Fatalf("说明要摆原始数字，实际 %v", note.Evidence)
	}
	if checkedContains(noDetail, model.ProbeCodeCharTokenRatio) {
		t.Fatal("跳过核对时不许把比值写进 Checked")
	}

	// ② 明细 800 → 分母 50，72/50=1.44 落区间：评估过、无告警、无说明。
	withDetail := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     12,
		OutputTokens:    850,
		TotalTokens:     862,
		RequestContent:  xhighRequest,
		ResponseContent: responsesLogBody(t, responsesFixture(visible, 800)),
	})
	if len(withDetail.Findings) != 0 {
		t.Fatalf("72 字对 50 个可见 token 属正常，不该有任何结论，实际 %v", withDetail.Findings)
	}
	if !checkedContains(withDetail, model.ProbeCodeCharTokenRatio) {
		t.Fatal("区间内也算评估过，Checked 里必须有比值这一项")
	}

	// ③ 明细 846 → 可见 4，72/4=18 越上界：必须报，且证据能复算。
	outOfRange := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     12,
		OutputTokens:    850,
		TotalTokens:     862,
		RequestContent:  xhighRequest,
		ResponseContent: responsesLogBody(t, responsesFixture(visible, 846)),
	})
	f := findCode(outOfRange, model.ProbeCodeCharTokenRatio)
	if f == nil {
		t.Fatal("扣掉推理后比值越界必须报出来")
	}
	if f.Evidence["output_tokens"] != 850 || f.Evidence["reasoning_tokens"] != 846 ||
		f.Evidence["visible_output_tokens"] != 4 {
		t.Fatalf("证据要能复算 850-846=4，实际 %v", f.Evidence)
	}
}

// TestRelayProbeReasoningIntentNegatives 显式关闭都不算意图：照旧用原比值逻辑报灌水。
func TestRelayProbeReasoningIntentNegatives(t *testing.T) {
	requests := map[string]string{
		"reasoning_effort none":    `{"model":"kimi-k3","reasoning_effort":"none","messages":[]}`,
		"reasoning.effort none":    `{"model":"kimi-k3","reasoning":{"effort":"none"},"messages":[]}`,
		"reasoning.enabled false":  `{"model":"kimi-k3","reasoning":{"enabled":false},"messages":[]}`,
		"thinking.type disabled":   `{"model":"kimi-k3","thinking":{"type":"disabled"},"messages":[]}`,
		"thinking.enabled false":   `{"model":"kimi-k3","thinking":{"enabled":false},"messages":[]}`,
		"enable_thinking false":    `{"model":"kimi-k3","enable_thinking":false,"messages":[]}`,
		"adaptive_thinking false":  `{"model":"kimi-k3","adaptive_thinking":false,"messages":[]}`,
		"thinking_budget zero":     `{"model":"kimi-k3","thinking_budget":0,"messages":[]}`,
		"unknown reasoning object": `{"model":"kimi-k3","reasoning":{"foo":1},"messages":[]}`,
		"malformed effort type":    `{"model":"kimi-k3","reasoning_effort":5,"messages":[]}`,
	}
	for name, req := range requests {
		t.Run(name, func(t *testing.T) {
			res := ComputeRelayLogProbes(RelayProbeInput{
				RequestedModel:  "kimi-k3",
				InputTokens:     100,
				OutputTokens:    120,
				TotalTokens:     220,
				RequestContent:  req,
				ResponseContent: chatBody(strings.Repeat("字", 10)),
			})
			if findCode(res, probeCodeCharTokenRatioUnavailable) != nil {
				t.Fatal("显式关闭思考时不该出「不可用」说明")
			}
			if findCode(res, model.ProbeCodeCharTokenRatio) == nil {
				t.Fatal("显式关闭思考时要照旧用原比值逻辑（这里应报灌水）")
			}
		})
	}
}

// TestRelayProbeReasoningIntentPositives 显式开启思考时，没明细就只出 info。
func TestRelayProbeReasoningIntentPositives(t *testing.T) {
	requests := map[string]string{
		"reasoning_effort high":        `{"model":"kimi-k3","reasoning_effort":"high","messages":[]}`,
		"reasoning_effort minimal":     `{"model":"kimi-k3","reasoning_effort":"minimal","messages":[]}`,
		"reasoning_effort xhigh":       `{"model":"kimi-k3","reasoning_effort":"xhigh","messages":[]}`,
		"reasoning.effort high":        `{"model":"kimi-k3","reasoning":{"effort":"high"},"messages":[]}`,
		"thinking enabled with budget": `{"model":"kimi-k3","thinking":{"type":"enabled","budget_tokens":1024},"messages":[]}`,
		"thinking type adaptive":       `{"model":"kimi-k3","thinking":{"type":"adaptive"},"messages":[]}`,
		"thinking_budget positive":     `{"model":"kimi-k3","thinking_budget":1024,"messages":[]}`,
		"enable_thinking true":         `{"model":"kimi-k3","enable_thinking":true,"messages":[]}`,
		"adaptive_thinking true":       `{"model":"kimi-k3","adaptive_thinking":true,"messages":[]}`,
	}
	for name, req := range requests {
		t.Run(name, func(t *testing.T) {
			res := ComputeRelayLogProbes(RelayProbeInput{
				RequestedModel:  "kimi-k3",
				InputTokens:     100,
				OutputTokens:    120,
				TotalTokens:     220,
				RequestContent:  req,
				ResponseContent: chatBody(strings.Repeat("字", 10)),
			})
			if findCode(res, model.ProbeCodeCharTokenRatio) != nil {
				t.Fatal("要了思考又没明细时不可判，不许报灌水")
			}
			if findCode(res, probeCodeCharTokenRatioUnavailable) == nil {
				t.Fatal("要了思考又没明细时必须留 info 说明")
			}
		})
	}
}

// TestRelayProbePureReasoningSkipsWithInfo 纯推理（正文无可见字）既不报比值，
// 也不报空回复，且比值不 Checked。
func TestRelayProbePureReasoningSkipsWithInfo(t *testing.T) {
	reasoningOnly := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"",` +
		`"reasoning_content":"` + strings.Repeat("想", 100) + `"}}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "kimi-k3",
		InputTokens:     100,
		OutputTokens:    120,
		TotalTokens:     220,
		RequestContent:  xhighRequest,
		ResponseContent: reasoningOnly,
	})
	if findCode(res, model.ProbeCodeCharTokenRatio) != nil {
		t.Fatal("纯推理回复不该报比值异常")
	}
	if findCode(res, model.ProbeCodeEmptyOutputWithTokens) != nil {
		t.Fatal("纯推理回复有真实产出，不该报空回复")
	}
	if checkedContains(res, model.ProbeCodeCharTokenRatio) {
		t.Fatal("跳过核对时不许把比值写进 Checked")
	}
	if findCode(res, probeCodeCharTokenRatioUnavailable) == nil {
		t.Fatal("跳过必须留说明")
	}

	// 只有 usage 明细、没有推理文字：同样不报空回复。
	res = ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     12,
		OutputTokens:    850,
		TotalTokens:     862,
		RequestContent:  xhighRequest,
		ResponseContent: responsesLogBody(t, responsesFixture("", 800)),
	})
	if findCode(res, model.ProbeCodeEmptyOutputWithTokens) != nil {
		t.Fatalf("usage 报了推理量就说明有产出，不该报空回复：%v", res.Findings)
	}
	if checkedContains(res, model.ProbeCodeCharTokenRatio) {
		t.Fatal("没有可见文本时比值不可判，不许写 Checked")
	}
	// 原因必须真实：这里是没有可数正文，不是"扣不出来"（800 < 850 其实扣得动）。
	emptyNote := findCode(res, probeCodeCharTokenRatioUnavailable)
	if emptyNote == nil || emptyNote.Evidence["skip_reason"] != "no_visible_text" {
		t.Fatalf("空正文的原因应为 no_visible_text，实际 %+v", emptyNote)
	}

	// 扣完是零：跳过 + 说明，不硬报。
	zeroed := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     12,
		OutputTokens:    850,
		TotalTokens:     862,
		RequestContent:  xhighRequest,
		ResponseContent: responsesLogBody(t, responsesFixture(strings.Repeat("字", 72), 850)),
	})
	if findCode(zeroed, model.ProbeCodeCharTokenRatio) != nil {
		t.Fatal("扣完是零时不许报比值异常")
	}
	note := findCode(zeroed, probeCodeCharTokenRatioUnavailable)
	if note == nil || note.Evidence["skip_reason"] != "reasoning_detail_not_subtractable" {
		t.Fatalf("扣完是零时应说明明细不可扣，实际 %+v", note)
	}
}

// TestRelayProbeExplicitZeroReasoningDetailEvaluatesNormally 显式 reasoning_tokens=0
// 是"明细存在、但没有思考量"，不是缺明细：分母不动，按原逻辑正常核（并写 Checked）。
func TestRelayProbeExplicitZeroReasoningDetailEvaluatesNormally(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"` +
		strings.Repeat("字", 10) + `"}}],` +
		`"usage":{"prompt_tokens":100,"completion_tokens":120,"total_tokens":220,` +
		`"completion_tokens_details":{"reasoning_tokens":0}}}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     100,
		OutputTokens:    120,
		TotalTokens:     220,
		ResponseContent: body,
	})
	if f := findCode(res, probeCodeCharTokenRatioUnavailable); f != nil {
		t.Fatalf("显式 0 是明细存在，不该出「不可用」说明，实际 %s", f.Title)
	}
	f := findCode(res, model.ProbeCodeCharTokenRatio)
	if f == nil {
		t.Fatal("分母不变时 10 字 / 120 token 仍是灌水，必须报")
	}
	if f.Evidence["output_tokens"] != 120 {
		t.Fatalf("显式 0 不许扣分母，实际 %v", f.Evidence["output_tokens"])
	}
	if !checkedContains(res, model.ProbeCodeCharTokenRatio) {
		t.Fatal("正常评估过就要写 Checked")
	}
}

// TestRelayProbeUnsolicitedReasoningTextKeepsOriginalNumerator 没要思考、也没有明细时
// 完全保留原逻辑：正文里的推理文字仍计入分子，所以这个比值落在区间内、不该报警。
// （若把推理文字从分子剔除，会算出 0.08 并误报灌水。）
func TestRelayProbeUnsolicitedReasoningTextKeepsOriginalNumerator(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant",` +
		`"content":"` + strings.Repeat("字", 10) + `",` +
		`"reasoning_content":"` + strings.Repeat("想", 350) + `"}}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     100,
		OutputTokens:    120,
		TotalTokens:     220,
		ResponseContent: body,
	})
	if f := findCode(res, model.ProbeCodeCharTokenRatio); f != nil {
		t.Fatalf("推理文字仍计入分子时比值正常，不该报，实际 %s", f.Title)
	}
	if f := findCode(res, probeCodeCharTokenRatioUnavailable); f != nil {
		t.Fatalf("没要思考也没明细时不该出说明，实际 %s", f.Title)
	}
}

// TestRelayProbeEmptyDetailsObjectDoesNotMaskOutputDetails 空的（或只含别的字段的）
// completion_tokens_details 不得遮住 output_tokens_details 里的显式推理量。
func TestRelayProbeEmptyDetailsObjectDoesNotMaskOutputDetails(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"` +
		strings.Repeat("字", 72) + `"}}],` +
		`"usage":{"prompt_tokens":12,"completion_tokens":850,"total_tokens":862,` +
		`"completion_tokens_details":{},` +
		`"output_tokens_details":{"reasoning_tokens":800}}}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     12,
		OutputTokens:    850,
		TotalTokens:     862,
		ResponseContent: body,
	})
	if f := findCode(res, probeCodeCharTokenRatioUnavailable); f != nil {
		t.Fatalf("明细在 output_tokens_details 里，不该当缺明细，实际 %s", f.Title)
	}
	if !checkedContains(res, model.ProbeCodeCharTokenRatio) {
		t.Fatal("扣得动就要评估，Checked 里必须有比值")
	}
	if f := findCode(res, model.ProbeCodeCharTokenRatio); f != nil {
		t.Fatalf("72/50=1.44 属正常，不该报，实际 %s", f.Title)
	}
}

// TestRelayProbeReasoningTextFieldsCountIndependently 没要思考、也没有明细时，
// reasoning_content 与 reasoning 仍是**两份独立**文字（原行为）。只数一份会让
// 原本 high-side 的比值掉到刻度内，把已有结论悄悄抹掉。
func TestRelayProbeReasoningTextFieldsCountIndependently(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant",` +
		`"content":"` + strings.Repeat("字", 10) + `",` +
		`"reasoning_content":"` + strings.Repeat("想", 350) + `",` +
		`"reasoning":"` + strings.Repeat("思", 350) + `"}}]}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     100,
		OutputTokens:    30,
		TotalTokens:     130,
		ResponseContent: body,
	})
	f := findCode(res, model.ProbeCodeCharTokenRatio)
	if f == nil {
		t.Fatal("两份推理文字都算进分子时比值 700+/30 远超上界，必须报")
	}
	// 700+10 字 / 30 token ≈ 23.7：只数一份只有 12，severity 会落在 low。
	if f.Severity != model.RelayProbeSeverityMedium {
		t.Fatalf("两份推理文字都计入时 23+ 字/token 属明显越界（medium），实际 %s", f.Severity)
	}
}

// TestRelayProbeThinkingWithoutDetailStillNotesZeroOutput 要了思考、没给明细时，
// 即使上游把输出总量也省成 0，也必须留下"本项未评估"的说明（不许静默）。
func TestRelayProbeThinkingWithoutDetailStillNotesZeroOutput(t *testing.T) {
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		RequestContent:  xhighRequest,
		ResponseContent: `{"choices":[]}`,
	})
	note := findCode(res, probeCodeCharTokenRatioUnavailable)
	if note == nil {
		t.Fatal("输出总量为 0 时也必须留中性说明")
	}
	if note.Evidence["skip_reason"] != "reasoning_detail_missing" {
		t.Fatalf("原因应为缺明细，实际 %v", note.Evidence)
	}
	if checkedContains(res, model.ProbeCodeCharTokenRatio) {
		t.Fatal("没做的检查不许写 Checked")
	}
}

// TestRelayProbeBlankThinkingBlockKeepsSilence 没要思考、也没有明细时，空的 thinking
// 块 / 空的 reasoning_content 不是推理产出：原来的无结论行为必须保留（不出说明）。
func TestRelayProbeBlankThinkingBlockKeepsSilence(t *testing.T) {
	for name, body := range map[string]string{
		"anthropic 空 thinking 块": `{"content":[{"type":"thinking","thinking":"   "}]}`,
		"空 reasoning_content":    `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"","reasoning_content":""}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			res := ComputeRelayLogProbes(RelayProbeInput{
				RequestedModel:  "gpt-5.6",
				InputTokens:     100,
				OutputTokens:    120,
				TotalTokens:     220,
				ResponseContent: body,
			})
			if f := findCode(res, probeCodeCharTokenRatioUnavailable); f != nil {
				t.Fatalf("空 thinking 块不该出说明，实际 %s", f.Title)
			}
			if f := findCode(res, model.ProbeCodeCharTokenRatio); f != nil {
				t.Fatalf("没有可数正文时不该有比值结论，实际 %s", f.Title)
			}
		})
	}
}

// TestRelayProbeReasoningIntentNullAndPrecedence 守两个易错边界：
//  1. JSON null 不是显式关闭：effort=high + enabled:null 仍是正意图；
//  2. enabled:false 优先于同对象里的正向档位（effort=high 不能推翻关闭）。
func TestRelayProbeReasoningIntentNullAndPrecedence(t *testing.T) {
	cases := []struct {
		name              string
		request           string
		wantSkipAsNotEval bool
	}{
		{
			name:              "enabled 为 null 不抹掉 effort high",
			request:           `{"model":"kimi-k3","reasoning_effort":"high","reasoning":{"enabled":null},"messages":[]}`,
			wantSkipAsNotEval: true,
		},
		{
			name:              "enabled false 优先于嵌套 effort high",
			request:           `{"model":"kimi-k3","reasoning":{"enabled":false,"effort":"high"},"messages":[]}`,
			wantSkipAsNotEval: false,
		},
		{
			name:              "enable_thinking 为 null 不算关闭",
			request:           `{"model":"kimi-k3","reasoning":{"effort":"xhigh","enable_thinking":null},"messages":[]}`,
			wantSkipAsNotEval: true,
		},
		{
			name:              "thinking_budget 为 null 不表态",
			request:           `{"model":"kimi-k3","thinking":{"budget_tokens":null},"messages":[]}`,
			wantSkipAsNotEval: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := ComputeRelayLogProbes(RelayProbeInput{
				RequestedModel:  "kimi-k3",
				InputTokens:     100,
				OutputTokens:    120,
				TotalTokens:     220,
				RequestContent:  tc.request,
				ResponseContent: chatBody(strings.Repeat("字", 10)),
			})
			note := findCode(res, probeCodeCharTokenRatioUnavailable)
			alarm := findCode(res, model.ProbeCodeCharTokenRatio)
			if tc.wantSkipAsNotEval {
				if note == nil {
					t.Fatal("这是正意图又没明细，应跳过并留说明")
				}
				if alarm != nil {
					t.Fatalf("跳过时不许报比值，实际 %s", alarm.Title)
				}
				return
			}
			if note != nil {
				t.Fatalf("不算意图时不该出说明，实际 %s", note.Title)
			}
			if alarm == nil {
				t.Fatal("不算意图时照旧用原比值逻辑（这里应报灌水）")
			}
		})
	}
}

// TestRelayProbeReasoningDetailToleratesBadUnrelatedFields 别的字段写成非法类型时，
// 不许连累 reasoning 明细的读取：total_tokens 是乱字符串也要能拿到 800 并扣。
func TestRelayProbeReasoningDetailToleratesBadUnrelatedFields(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"` +
		strings.Repeat("字", 72) + `"}}],` +
		`"usage":{"prompt_tokens":{"bad":1},"completion_tokens":850,` +
		`"total_tokens":"not-a-number",` +
		`"completion_tokens_details":{"reasoning_tokens":800}}}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     12,
		OutputTokens:    850,
		TotalTokens:     862,
		RequestContent:  xhighRequest,
		ResponseContent: body,
	})
	if len(res.Findings) != 0 {
		t.Fatalf("72/(850-800)=1.44 属正常，不该有结论，实际 %v", res.Findings)
	}
	if !checkedContains(res, model.ProbeCodeCharTokenRatio) {
		t.Fatal("明细读到了就该扣并评估，Checked 里必须有比值")
	}
}

// TestRelayProbeExplicitZeroDetailEvaluatesWithoutSuppression 显式 reasoning_tokens:0
// 是明细而不是缺明细：分母不扣，也不许因为正文里有推理文字就把低位静默跳过。
func TestRelayProbeExplicitZeroDetailEvaluatesWithoutSuppression(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant",` +
		`"content":"` + strings.Repeat("字", 10) + `",` +
		`"reasoning_content":"` + strings.Repeat("想", 5) + `"}}],` +
		`"usage":{"prompt_tokens":100,"completion_tokens":120,"total_tokens":220,` +
		`"completion_tokens_details":{"reasoning_tokens":0}}}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:  "gpt-5.6",
		InputTokens:     100,
		OutputTokens:    120,
		TotalTokens:     220,
		RequestContent:  xhighRequest,
		ResponseContent: body,
	})
	if f := findCode(res, probeCodeCharTokenRatioUnavailable); f != nil {
		t.Fatalf("显式 0 是明细，不该出说明，实际 %s", f.Title)
	}
	f := findCode(res, model.ProbeCodeCharTokenRatio)
	if f == nil {
		t.Fatal("明细为 0 时低位仍可判（15 字 / 120 token），必须报")
	}
	if f.Evidence["output_tokens"] != 120 {
		t.Fatalf("显式 0 不扣分母，实际 %v", f.Evidence["output_tokens"])
	}
	if _, ok := f.Evidence["visible_output_tokens"]; ok {
		t.Fatalf("显式 0 不该出现扣减后的分母：%v", f.Evidence)
	}
}

// TestRelayProbeGeminiThoughtsAreNotSubtracted Gemini 归一化后 reasoning/thoughts
// 明细也落在 completion_tokens_details，但 candidatesTokenCount 本来就不含 thoughts。
// 这种出站协议只能用明细证明“上游报了思考量”，不能再从输出数扣一次。
func TestRelayProbeGeminiThoughtsAreNotSubtracted(t *testing.T) {
	body := `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"` +
		strings.Repeat("字", 72) + `"}}],` +
		`"usage":{"prompt_tokens":12,"completion_tokens":72,"total_tokens":862,` +
		`"completion_tokens_details":{"reasoning_tokens":778}}}`
	res := ComputeRelayLogProbes(RelayProbeInput{
		RequestedModel:          "gemini-3-pro",
		InputTokens:             12,
		OutputTokens:            72,
		TotalTokens:             862,
		ResponseContent:         body,
		ReasoningTokensSeparate: true,
	})
	if f := findCode(res, probeCodeCharTokenRatioUnavailable); f != nil {
		t.Fatalf("Gemini thoughts 不许二次扣减，实际留了不可用说明：%s", f.Title)
	}
	f := findCode(res, model.ProbeCodeCharTokenRatio)
	if f == nil {
		t.Fatal("72/72 必须按原比值正常评估并报警，不能因 thoughts 明细跳过")
	}
	if f.Evidence["output_tokens"] != 72 {
		t.Fatalf("Gemini 分母必须仍是 candidates 72，实际 %v", f.Evidence)
	}
	if _, ok := f.Evidence["visible_output_tokens"]; ok {
		t.Fatalf("Gemini 不该出现扣减后的分母：%v", f.Evidence)
	}
}
