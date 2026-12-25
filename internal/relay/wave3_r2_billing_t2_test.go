package relay

import (
	"context"
	"math"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	anthropicInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	authropicOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/authropic"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func TestWave3R2ChatToAnthropicMissingCachedKeyKeepsPreviousAndExplicitZeroClears(t *testing.T) {
	const modelName = "wave3-r2-chat-anthropic-cache-presence"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20, CacheRead: 2, CacheWrite: 15})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	ctx := context.Background()
	cases := []struct {
		name       string
		details    string
		wantCached int64
	}{
		{"audio_only_details_omits_cached_key", `{"audio_tokens":3}`, 7},
		{"empty_details_omits_cached_key", `{}`, 7},
		{"explicit_zero_with_audio_tokens", `{"audio_tokens":3,"cached_tokens":0}`, 0},
		{"explicit_zero", `{"cached_tokens":0}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := &openaiOutbound.ChatOutbound{}
			in := &anthropicInbound.MessagesInbound{}
			events := []string{
				`{"id":"chatcmpl_r2_presence","object":"chat.completion.chunk","created":1,"model":"gpt-5.5","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":1,"total_tokens":101,"prompt_tokens_details":{"cached_tokens":7}}}`,
				`{"id":"chatcmpl_r2_presence","object":"chat.completion.chunk","created":1,"model":"gpt-5.5","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
				`{"id":"chatcmpl_r2_presence","object":"chat.completion.chunk","created":1,"model":"gpt-5.5","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":` + tc.details + `}}`,
			}
			for _, event := range events {
				internal, err := out.TransformStream(ctx, []byte(event))
				if err != nil {
					t.Fatalf("chat outbound TransformStream: %v", err)
				}
				if internal == nil {
					continue
				}
				if _, err := in.TransformStream(ctx, internal); err != nil {
					t.Fatalf("anthropic inbound TransformStream: %v", err)
				}
			}
			internalResp, err := in.GetInternalResponse(ctx)
			if err != nil || internalResp == nil || internalResp.Usage == nil {
				t.Fatalf("aggregate response: %v %#v", err, internalResp)
			}
			u := internalResp.Usage
			if u.PromptTokensDetails == nil {
				t.Fatalf("missing prompt token details: %+v", u)
			}
			if u.PromptTokensDetails.CachedTokens != tc.wantCached {
				t.Fatalf("cached tokens=%d want %d (details=%s)", u.PromptTokensDetails.CachedTokens, tc.wantCached, tc.details)
			}
			if u.PromptTokens != 100 || u.CompletionTokens != 5 {
				t.Fatalf("other usage drifted: %+v", u)
			}

			m := &RelayMetrics{RequestModel: modelName}
			m.SetInternalResponse(internalResp, modelName)
			wantInputCost := float64(100-tc.wantCached)*10e-6 + float64(tc.wantCached)*2e-6
			if m.Stats.CacheHitToken != tc.wantCached || m.Stats.InputToken != 100 || m.Stats.OutputToken != 5 {
				t.Fatalf("stats drifted: input=%d output=%d cacheHit=%d want cacheHit=%d",
					m.Stats.InputToken, m.Stats.OutputToken, m.Stats.CacheHitToken, tc.wantCached)
			}
			if math.Abs(m.Stats.InputCost-wantInputCost) > 1e-12 {
				t.Fatalf("input cost=%v want %v", m.Stats.InputCost, wantInputCost)
			}
			wantCacheCost := float64(tc.wantCached) * 2e-6
			if math.Abs(m.BillingSnapshot.FinalCacheReadCost-wantCacheCost) > 1e-12 {
				t.Fatalf("cache read cost=%v want %v", m.BillingSnapshot.FinalCacheReadCost, wantCacheCost)
			}
		})
	}
}

func TestWave3R2ChatToAnthropicSparseLaterFrameKeepsExplicitZeroPromptPresence(t *testing.T) {
	const modelName = "wave3-r2-chat-anthropic-prompt-zero-presence"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	ctx := context.Background()
	out := &openaiOutbound.ChatOutbound{}
	in := &anthropicInbound.MessagesInbound{}
	events := []string{
		`{"id":"chatcmpl_r2_prompt_zero","object":"chat.completion.chunk","created":1,"model":"gpt-5.5","choices":[{"index":0,"delta":{"role":"assistant","content":"hello world from the parsed stream"}}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`,
		`{"id":"chatcmpl_r2_prompt_zero","object":"chat.completion.chunk","created":1,"model":"gpt-5.5","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"completion_tokens":0,"total_tokens":0}}`,
	}
	for _, event := range events {
		internal, err := out.TransformStream(ctx, []byte(event))
		if err != nil {
			t.Fatalf("chat outbound TransformStream: %v", err)
		}
		if internal == nil {
			continue
		}
		if _, err := in.TransformStream(ctx, internal); err != nil {
			t.Fatalf("anthropic inbound TransformStream: %v", err)
		}
	}
	internalResp, err := in.GetInternalResponse(ctx)
	if err != nil || internalResp == nil || internalResp.Usage == nil {
		t.Fatalf("aggregate response: %v %#v", err, internalResp)
	}
	if internalResp.Usage.PromptTokens != 0 || !internalResp.Usage.PromptTokensPresent {
		t.Fatalf("explicit prompt=0 presence lost across sparse frame: %+v", internalResp.Usage)
	}

	reqText := "a request that must not be estimated back into input tokens"
	m := &RelayMetrics{
		RequestModel: modelName,
		InternalRequest: &transformerModel.InternalLLMRequest{
			Model: modelName,
			Messages: []transformerModel.Message{{
				Role:    "user",
				Content: transformerModel.MessageContent{Content: &reqText},
			}},
		},
	}
	m.SetInternalResponse(internalResp, modelName)
	if m.Stats.InputToken != 0 || m.Stats.InputCost != 0 {
		t.Fatalf("explicit prompt=0 was estimated back to input=%d cost=%v", m.Stats.InputToken, m.Stats.InputCost)
	}
	if m.Stats.OutputToken <= 0 {
		t.Fatalf("expected local completion estimate for zero-completion content, got %d", m.Stats.OutputToken)
	}
}

func TestWave3R2AnthropicOutboundExplicitZeroInputPresenceThroughParseAndBilling(t *testing.T) {
	const modelName = "wave3-r2-anthropic-prompt-zero-presence"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	ctx := context.Background()
	out := &authropicOutbound.MessageOutbound{}
	in := &anthropicInbound.MessagesInbound{}
	events := []string{
		`{"type":"message_start","message":{"id":"msg_r2_prompt_zero","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello world from the anthropic stream"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":0}}`,
		`{"type":"message_stop"}`,
	}
	for _, event := range events {
		internal, err := out.TransformStream(ctx, []byte(event))
		if err != nil {
			t.Fatalf("anthropic outbound TransformStream: %v", err)
		}
		if internal == nil {
			continue
		}
		if _, err := in.TransformStream(ctx, internal); err != nil {
			t.Fatalf("anthropic inbound TransformStream: %v", err)
		}
	}
	internalResp, err := in.GetInternalResponse(ctx)
	if err != nil || internalResp == nil || internalResp.Usage == nil {
		t.Fatalf("aggregate response: %v %#v", err, internalResp)
	}
	if internalResp.Usage.PromptTokens != 0 || !internalResp.Usage.PromptTokensPresent {
		t.Fatalf("explicit anthropic input_tokens=0 presence lost: %+v", internalResp.Usage)
	}

	reqText := "a request that must not be estimated back into input tokens"
	m := &RelayMetrics{
		RequestModel: modelName,
		InternalRequest: &transformerModel.InternalLLMRequest{
			Model: modelName,
			Messages: []transformerModel.Message{{
				Role:    "user",
				Content: transformerModel.MessageContent{Content: &reqText},
			}},
		},
	}
	m.SetInternalResponse(internalResp, modelName)
	if m.Stats.InputToken != 0 || m.Stats.InputCost != 0 {
		t.Fatalf("explicit anthropic input_tokens=0 was estimated back to input=%d cost=%v", m.Stats.InputToken, m.Stats.InputCost)
	}
	if m.Stats.OutputToken <= 0 {
		t.Fatalf("expected local completion estimate for zero-completion content, got %d", m.Stats.OutputToken)
	}
}
