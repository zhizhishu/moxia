package anthropic

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestConvertAnthropicClientUsageSubtractsIncludedReadAndWrite(t *testing.T) {
	usage := convertAnthropicClientUsage(&transformerModel.Usage{
		PromptTokens:             100,
		CacheCreationInputTokens: 10,
		PromptTokensDetails:      &transformerModel.PromptTokensDetails{CachedTokens: 30},
	})
	if usage.InputTokens != 60 || usage.CacheReadInputTokens != 30 || usage.CacheCreationInputTokens != 10 {
		t.Fatalf("unexpected converted usage: %+v", usage)
	}
}

func TestConvertAnthropicClientUsageKeepsProviderNativeInputTokens(t *testing.T) {
	usage := convertAnthropicClientUsage(&transformerModel.Usage{
		PromptTokens:             60,
		CompletionTokens:         12,
		AnthropicUsage:           true,
		CacheCreationInputTokens: 10,
		PromptTokensDetails: &transformerModel.PromptTokensDetails{
			CachedTokens: 30,
		},
	})

	if usage.InputTokens != 60 || usage.OutputTokens != 12 || usage.CacheReadInputTokens != 30 || usage.CacheCreationInputTokens != 10 {
		t.Fatalf("unexpected provider-native usage: %#v", usage)
	}
}

func TestConvertAnthropicClientUsageSubtractsOpenAIStyleCachedInput(t *testing.T) {
	usage := convertAnthropicClientUsage(&transformerModel.Usage{
		PromptTokens:     60,
		CompletionTokens: 12,
		PromptTokensDetails: &transformerModel.PromptTokensDetails{
			CachedTokens: 30,
		},
	})

	if usage.InputTokens != 30 || usage.OutputTokens != 12 || usage.CacheReadInputTokens != 30 {
		t.Fatalf("unexpected OpenAI-style usage: %#v", usage)
	}
}

func TestMessagesStreamUsageCountsCacheOnce(t *testing.T) {
	// Each stream accounts for 100 input tokens and 5 output tokens. Only
	// separate-cache providers report the uncached portion as the prompt.
	for _, tc := range []struct {
		name, first, last  string
		prompt, hit, write int64
	}{
		{"included read, sparse details", `{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":7}}`,
			`{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"audio_tokens":3}}`, 100, 7, 0},
		{"included read and write", `{"prompt_tokens":100,"cache_read_input_tokens":30,"cache_creation_input_tokens":10}`,
			`{"completion_tokens":5}`, 100, 30, 10},
		{"separate read and write", `{"input_tokens":10,"cache_read_input_tokens":80,"cache_creation_input_tokens":10}`,
			`{"output_tokens":5}`, 10, 80, 10},
		{"explicit zero replaces read", `{"prompt_tokens":100,"prompt_cache_hit_tokens":7}`,
			`{"completion_tokens":5,"prompt_cache_hit_tokens":0}`, 100, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &MessagesInbound{}
			for _, raw := range []string{tc.first, tc.last} {
				var usage transformerModel.Usage
				if err := json.Unmarshal([]byte(raw), &usage); err != nil {
					t.Fatal(err)
				}
				in.streamChunks = append(in.streamChunks, &transformerModel.InternalLLMResponse{Usage: &usage})
			}
			resp, err := in.GetInternalResponse(context.Background())
			if err != nil || resp == nil || resp.Usage == nil {
				t.Fatalf("aggregate: %v, response=%+v", err, resp)
			}
			u := resp.Usage
			if u.TotalTokens != 105 || u.PromptTokens != tc.prompt || u.CompletionTokens != 5 ||
				u.PromptTokensDetails == nil || u.PromptTokensDetails.CachedTokens != tc.hit || u.CacheCreationInputTokens != tc.write {
				t.Fatalf("expected cache counted once: usage=%+v details=%+v", u, u.PromptTokensDetails)
			}
		})
	}
}

func TestTransformRequestKeepsThinkingOnlyMessageEffective(t *testing.T) {
	inbound := &MessagesInbound{}
	req, err := inbound.TransformRequest(context.Background(), []byte(`{
		"model":"claude-sonnet-4-5",
		"max_tokens":256,
		"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"prior reasoning","signature":"sig"}]}]
	}`))
	if err != nil {
		t.Fatalf("transform request: %v", err)
	}
	if len(req.Messages) != 1 || strings.TrimSpace(req.Messages[0].GetReasoningContent()) == "" {
		t.Fatalf("expected reasoning-only message to be preserved, got %#v", req.Messages)
	}
}

func TestTransformRequestKeepsServerToolUseEffective(t *testing.T) {
	inbound := &MessagesInbound{}
	req, err := inbound.TransformRequest(context.Background(), []byte(`{
		"model":"claude-sonnet-4-5",
		"max_tokens":256,
		"messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"srvu_1","name":"web_search","input":{"query":"octopus"}}]}]
	}`))
	if err != nil {
		t.Fatalf("transform request: %v", err)
	}
	if len(req.Messages) != 1 || len(req.Messages[0].ToolCalls) != 1 {
		t.Fatalf("expected server_tool_use to be preserved as a tool call, got %#v", req.Messages)
	}
}

func TestTransformRequestPreservesClaudeContextManagement(t *testing.T) {
	inbound := &MessagesInbound{}
	req, err := inbound.TransformRequest(context.Background(), []byte(`{
		"model":"claude-opus-4-8",
		"max_tokens":64000,
		"service_tier":"auto",
		"betas":["custom-beta-2026-06-08"," "],
		"thinking":{"type":"adaptive"},
		"output_config":{"effort":"high"},
		"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},
		"tools":[],
		"messages":[{"role":"user","content":"ping"}]
	}`))
	if err != nil {
		t.Fatalf("transform request: %v", err)
	}
	if req.ServiceTier == nil || *req.ServiceTier != "auto" {
		t.Fatalf("expected service_tier auto, got %#v", req.ServiceTier)
	}
	if !req.AdaptiveThinking || req.ReasoningEffort != EffortHigh {
		t.Fatalf("expected adaptive high thinking, effort=%q adaptive=%t", req.ReasoningEffort, req.AdaptiveThinking)
	}
	if !strings.Contains(string(req.AnthropicContextManagement), "clear_thinking_20251015") {
		t.Fatalf("expected context_management to be preserved, got %s", string(req.AnthropicContextManagement))
	}
	if !strings.Contains(string(req.AnthropicThinking), `"adaptive"`) {
		t.Fatalf("expected raw thinking to be preserved, got %s", string(req.AnthropicThinking))
	}
	if !strings.Contains(string(req.AnthropicOutputConfig), `"effort"`) {
		t.Fatalf("expected raw output_config to be preserved, got %s", string(req.AnthropicOutputConfig))
	}
	if !req.AnthropicToolsPresent {
		t.Fatalf("expected empty Anthropic tools field presence to be preserved")
	}
	if len(req.TransformOptions.AnthropicBetas) != 1 || req.TransformOptions.AnthropicBetas[0] != "custom-beta-2026-06-08" {
		t.Fatalf("expected body betas to be lifted, got %#v", req.TransformOptions.AnthropicBetas)
	}
}

func TestTransformStreamFinalizesMessageStopOnDoneWithoutUsage(t *testing.T) {
	inbound := &MessagesInbound{}
	content := "hello"
	if _, err := inbound.TransformStream(context.Background(), &transformerModel.InternalLLMResponse{
		ID:     "chatcmpl_no_usage",
		Object: "chat.completion.chunk",
		Model:  "gpt-5.5",
		Choices: []transformerModel.Choice{{
			Index: 0,
			Delta: &transformerModel.Message{
				Role:    "assistant",
				Content: transformerModel.MessageContent{Content: &content},
			},
		}},
	}); err != nil {
		t.Fatalf("content stream: %v", err)
	}

	finishReason := "stop"
	finish, err := inbound.TransformStream(context.Background(), &transformerModel.InternalLLMResponse{
		ID:     "chatcmpl_no_usage",
		Object: "chat.completion.chunk",
		Model:  "gpt-5.5",
		Choices: []transformerModel.Choice{{
			Index:        0,
			FinishReason: &finishReason,
		}},
	})
	if err != nil {
		t.Fatalf("finish stream: %v", err)
	}
	if !strings.Contains(string(finish), "event:content_block_stop") {
		t.Fatalf("expected content block stop before done, got %s", string(finish))
	}

	done, err := inbound.TransformStream(context.Background(), &transformerModel.InternalLLMResponse{Object: "[DONE]"})
	if err != nil {
		t.Fatalf("done stream: %v", err)
	}
	got := string(done)
	for _, want := range []string{"event:message_delta", `"stop_reason":"end_turn"`, "event:message_stop"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected done stream to contain %q, got %s", want, got)
		}
	}

	again, err := inbound.TransformStream(context.Background(), &transformerModel.InternalLLMResponse{Object: "[DONE]"})
	if err != nil {
		t.Fatalf("second done stream: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("expected second done to avoid duplicate message_stop, got %s", string(again))
	}
}

func TestTransformStreamUsageChunkStillFinalizesBeforeDone(t *testing.T) {
	inbound := &MessagesInbound{}
	content := "hello"
	if _, err := inbound.TransformStream(context.Background(), &transformerModel.InternalLLMResponse{
		ID:     "chatcmpl_usage",
		Object: "chat.completion.chunk",
		Model:  "gpt-5.5",
		Choices: []transformerModel.Choice{{
			Index: 0,
			Delta: &transformerModel.Message{
				Role:    "assistant",
				Content: transformerModel.MessageContent{Content: &content},
			},
		}},
	}); err != nil {
		t.Fatalf("content stream: %v", err)
	}

	finishReason := "stop"
	if _, err := inbound.TransformStream(context.Background(), &transformerModel.InternalLLMResponse{
		ID:     "chatcmpl_usage",
		Object: "chat.completion.chunk",
		Model:  "gpt-5.5",
		Choices: []transformerModel.Choice{{
			Index:        0,
			FinishReason: &finishReason,
		}},
	}); err != nil {
		t.Fatalf("finish stream: %v", err)
	}

	usage, err := inbound.TransformStream(context.Background(), &transformerModel.InternalLLMResponse{
		ID:     "chatcmpl_usage",
		Object: "chat.completion.chunk",
		Model:  "gpt-5.5",
		Usage: &transformerModel.Usage{
			PromptTokens:     12,
			CompletionTokens: 3,
		},
	})
	if err != nil {
		t.Fatalf("usage stream: %v", err)
	}
	got := string(usage)
	for _, want := range []string{"event:message_delta", `"input_tokens":12`, `"output_tokens":3`, "event:message_stop"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected usage stream to contain %q, got %s", want, got)
		}
	}

	done, err := inbound.TransformStream(context.Background(), &transformerModel.InternalLLMResponse{Object: "[DONE]"})
	if err != nil {
		t.Fatalf("done stream: %v", err)
	}
	if len(done) != 0 {
		t.Fatalf("expected done after usage finalization to be empty, got %s", string(done))
	}
}
