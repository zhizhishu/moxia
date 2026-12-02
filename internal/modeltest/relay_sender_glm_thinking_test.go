package modeltest

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/octopus/internal/transformer/inbound"

	"github.com/zhizhishu/octopus/internal/modelverify"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
)

// zhipu-detect-1129：智谱官方 GLM 默认开思考，探针不显式压灭时 content 采空。
// 1) GLM 模型的探针请求体必须带 reasoning_effort=none（出站翻译成 thinking disabled）；
// 2) 非 GLM 模型不得注入；
// 3) 鹈鹕创作档（creativeThinking）的 high 优先，不被覆盖；
// 4) 响应只有 reasoning_content 时 Content 回落；两者皆有则 Content 保持原文。

func buildOpenAIProbeBody(t *testing.T, s *RelaySender, prompt string) map[string]json.RawMessage {
	t.Helper()
	spec, err := s.buildRelayRequest(modelverify.Ask{Prompt: prompt})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(spec.body, &body); err != nil {
		t.Fatalf("parse body: %v", err)
	}
	return body
}

func readJSONString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("read string: %v", err)
	}
	return s
}

func TestProbeGLMRequestDisablesThinking(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeOpenAIChat)
	s.requestModel = "glm-4.5"
	body := buildOpenAIProbeBody(t, s, "hi")
	raw, ok := body["reasoning_effort"]
	if !ok {
		t.Fatal("GLM probe request must carry reasoning_effort")
	}
	if got := readJSONString(t, raw); got != "none" {
		t.Fatalf("reasoning_effort = %q, want none", got)
	}
}

func TestProbeZAIModelDisablesThinking(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeOpenAIChat)
	s.requestModel = "zai-glm-5-3"
	body := buildOpenAIProbeBody(t, s, "hi")
	if got := readJSONString(t, body["reasoning_effort"]); got != "none" {
		t.Fatalf("reasoning_effort = %q, want none（zai 前缀同属 GLM 家族）", got)
	}
}

func TestProbeNonGLMLeavesThinkingAlone(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeOpenAIChat)
	s.requestModel = "gpt-4o-mini"
	body := buildOpenAIProbeBody(t, s, "hi")
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatal("non-GLM probe request must not inject reasoning_effort")
	}
}

func TestProbeCreativeThinkingWinsOverGLMNone(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeOpenAIChat)
	s.requestModel = "glm-4.5"
	s.SetCreativeThinkingDefaults(true)
	body := buildOpenAIProbeBody(t, s, "画一只鹈鹕")
	if got := readJSONString(t, body["reasoning_effort"]); got != "high" {
		t.Fatalf("reasoning_effort = %q, want high（创作档思考优先）", got)
	}
}

func openAIProbeResponse(content, reasoning string) *transformermodel.InternalLLMResponse {
	msg := &transformermodel.Message{Role: "assistant"}
	if content != "" {
		msg.Content.Content = &content
	}
	if reasoning != "" {
		msg.ReasoningContent = &reasoning
	}
	return &transformermodel.InternalLLMResponse{
		Choices: []transformermodel.Choice{{Message: msg}},
	}
}

func TestProbeResponseFallsBackToReasoningContent(t *testing.T) {
	out := ProbeResponseFrom(openAIProbeResponse("", "思考全文"))
	if out.Content != "思考全文" {
		t.Fatalf("Content = %q, want reasoning 回落", out.Content)
	}
	if out.ReasoningContent != "思考全文" {
		t.Fatalf("ReasoningContent = %q, 字段本身必须保持原样", out.ReasoningContent)
	}
}

func TestProbeResponseKeepsContentWhenBothPresent(t *testing.T) {
	out := ProbeResponseFrom(openAIProbeResponse("正文", "思考"))
	if out.Content != "正文" {
		t.Fatalf("Content = %q, want 正文（不回落）", out.Content)
	}
}

func TestProbeResponseContentOnlyUnchanged(t *testing.T) {
	out := ProbeResponseFrom(openAIProbeResponse("正文", ""))
	if out.Content != "正文" || out.ReasoningContent != "" {
		t.Fatalf("Content/ReasoningContent = %q/%q", out.Content, out.ReasoningContent)
	}
}
