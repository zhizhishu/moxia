package anthropic

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func transformResponseForTest(t *testing.T, message *transformerModel.Message) ([]MessageContentBlock, string) {
	t.Helper()
	inbound := &MessagesInbound{}
	raw, err := inbound.TransformResponse(context.Background(), &transformerModel.InternalLLMResponse{
		ID:     "msg_test",
		Object: "chat.completion",
		Model:  "claude-sonnet-4-5",
		Choices: []transformerModel.Choice{{
			Index:   0,
			Message: message,
		}},
	})
	if err != nil {
		t.Fatalf("TransformResponse: %v", err)
	}
	var parsed Message
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal response %s: %v", raw, err)
	}
	return parsed.Content, string(raw)
}

func aggregateStreamForTest(t *testing.T, chunks []*transformerModel.InternalLLMResponse) ([]MessageContentBlock, string) {
	t.Helper()
	inbound := &MessagesInbound{streamChunks: chunks}
	aggregated, err := inbound.GetInternalResponse(context.Background())
	if err != nil {
		t.Fatalf("GetInternalResponse: %v", err)
	}
	if aggregated == nil {
		t.Fatal("GetInternalResponse returned nil")
	}
	raw, err := inbound.TransformResponse(context.Background(), aggregated)
	if err != nil {
		t.Fatalf("TransformResponse: %v", err)
	}
	var parsed Message
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal response %s: %v", raw, err)
	}
	return parsed.Content, string(raw)
}

func findMessageBlock(blocks []MessageContentBlock, blockType string) *MessageContentBlock {
	for i := range blocks {
		if blocks[i].Type == blockType {
			return &blocks[i]
		}
	}
	return nil
}

// TestTransformResponsePreservesSignatureOnlyThinking covers C-P0-6 for the
// non-stream path: display:"omitted" returns thinking:"" plus a signature, and
// dropping that block loses thinking continuity. The explicit empty thinking
// field must stay in the JSON, while unrelated empty text stays omitted.
func TestTransformResponsePreservesSignatureOnlyThinking(t *testing.T) {
	sig := "EosnCkYICxIMMb3LzNrMuTESTSIG"
	blocks, raw := transformResponseForTest(t, &transformerModel.Message{
		Role:               "assistant",
		ReasoningSignature: &sig,
	})

	if len(blocks) != 1 {
		t.Fatalf("signature-only response content = %#v, want exactly one thinking block", blocks)
	}
	if blocks[0].Type != "thinking" {
		t.Fatalf("block type = %q, want thinking", blocks[0].Type)
	}
	if blocks[0].Thinking == nil || *blocks[0].Thinking != "" {
		t.Fatalf("thinking = %#v, want an explicit empty string", blocks[0].Thinking)
	}
	if blocks[0].Signature == nil || *blocks[0].Signature != sig {
		t.Fatalf("signature = %#v, want %q", blocks[0].Signature, sig)
	}
	if !strings.Contains(raw, `"thinking":""`) {
		t.Fatalf("explicit empty thinking field missing from response: %s", raw)
	}
}

// TestTransformResponseKeepsEmptyTextOmitted guards the unrelated empty-text
// behavior: an empty text value alone produces no text block.
func TestTransformResponseKeepsEmptyTextOmitted(t *testing.T) {
	empty := ""
	blocks, raw := transformResponseForTest(t, &transformerModel.Message{
		Role:    "assistant",
		Content: transformerModel.MessageContent{Content: &empty},
	})
	if len(blocks) != 0 {
		t.Fatalf("empty text must not produce a block, got %#v", blocks)
	}
	if strings.Contains(raw, `"text":""`) {
		t.Fatalf("empty text leaked into the response: %s", raw)
	}
}

// TestTransformResponseUnsignedThinkingKeepsExistingFallback guards the
// pre-existing behavior for reasoning text with no signature: the thinking block
// survives with the Claude magic sentinel rather than being dropped.
func TestTransformResponseUnsignedThinkingKeepsExistingFallback(t *testing.T) {
	reasoning := "plain reasoning"
	blocks, _ := transformResponseForTest(t, &transformerModel.Message{
		Role:             "assistant",
		ReasoningContent: &reasoning,
	})

	thinking := findMessageBlock(blocks, "thinking")
	if thinking == nil {
		t.Fatalf("unsigned thinking text was dropped: %#v", blocks)
	}
	if thinking.Thinking == nil || *thinking.Thinking != reasoning {
		t.Fatalf("thinking = %#v, want %q", thinking.Thinking, reasoning)
	}
	if thinking.Signature == nil || *thinking.Signature != anthropicRedactedThinkingMagicSignature {
		t.Fatalf("signature fallback = %#v", thinking.Signature)
	}
}

// TestTransformResponseDecodesRedactedThinking covers C-P0-6 for redacted
// thinking data: the internal marker must be decoded back into a
// redacted_thinking block, never emitted as thinking.signature.
func TestTransformResponseDecodesRedactedThinking(t *testing.T) {
	const blob = "EvcBCkgIAxABGAIiQredactedBlobPayload=="
	sig := transformerModel.EncodeRedactedThinkingSignature(blob)
	blocks, raw := transformResponseForTest(t, &transformerModel.Message{
		Role:               "assistant",
		ReasoningSignature: &sig,
	})

	redacted := findMessageBlock(blocks, "redacted_thinking")
	if redacted == nil {
		t.Fatalf("redacted thinking block missing: %#v", blocks)
	}
	if redacted.Data != blob {
		t.Fatalf("redacted_thinking data = %q, want %q", redacted.Data, blob)
	}
	if findMessageBlock(blocks, "thinking") != nil {
		t.Fatalf("redacted data must not also appear as a thinking block: %#v", blocks)
	}
	if strings.Contains(raw, transformerModel.ReasoningSigRedactedPrefix) {
		t.Fatalf("redacted marker leaked into the response: %s", raw)
	}
}

// TestTransformResponseDropsForeignThinkingSignatures covers the provenance
// boundary: Gemini/OpenAI ciphertext must not be emitted as a Claude
// thinking.signature. The foreign reasoning body is stripped with it.
func TestTransformResponseDropsForeignThinkingSignatures(t *testing.T) {
	cases := []struct {
		name string
		sig  string
	}{
		{"gemini", transformerModel.TagGeminiThoughtSignature("gemini-raw-signature")},
		{"openai", transformerModel.TagOpenAIEncryptedContent("openai-encrypted-content")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig := tc.sig
			reasoning := "foreign reasoning body"
			answer := "answer"
			blocks, raw := transformResponseForTest(t, &transformerModel.Message{
				Role:               "assistant",
				ReasoningContent:   &reasoning,
				ReasoningSignature: &sig,
				Content:            transformerModel.MessageContent{Content: &answer},
			})

			if findMessageBlock(blocks, "thinking") != nil || findMessageBlock(blocks, "redacted_thinking") != nil {
				t.Fatalf("foreign signature was disguised as Claude thinking: %#v", blocks)
			}
			if len(blocks) != 1 || blocks[0].Type != "text" || blocks[0].Text == nil || *blocks[0].Text != answer {
				t.Fatalf("answer text must survive the foreign-signature drop: %#v", blocks)
			}
			if strings.Contains(raw, "foreign reasoning body") || strings.Contains(raw, "rs-gemini:") || strings.Contains(raw, "rs-openai-enc:") {
				t.Fatalf("foreign reasoning/signature leaked into the response: %s", raw)
			}
			if strings.Contains(raw, "ANTHROPIC_MAGIC_STRING") {
				t.Fatalf("foreign reasoning must not be replaced by the Claude magic signature: %s", raw)
			}
		})
	}
}

// TestStreamAggregationSignatureOnlyThinking covers C-P0-6 for the
// stream -> non-stream aggregate: a signature-only delta must survive
// GetInternalResponse + TransformResponse and still produce the empty-text
// thinking block.
func TestStreamAggregationSignatureOnlyThinking(t *testing.T) {
	sig := "EosnCkYICxIMMb3LzNrMuTESTSIG"
	blocks, raw := aggregateStreamForTest(t, []*transformerModel.InternalLLMResponse{
		{
			ID:    "msg_stream",
			Model: "claude-sonnet-4-5",
			Choices: []transformerModel.Choice{{
				Index: 0,
				Delta: &transformerModel.Message{Role: "assistant"},
			}},
		},
		{
			Choices: []transformerModel.Choice{{
				Index: 0,
				Delta: &transformerModel.Message{ReasoningSignature: &sig},
			}},
		},
	})

	thinking := findMessageBlock(blocks, "thinking")
	if thinking == nil {
		t.Fatalf("signature-only stream lost its thinking block: %#v", blocks)
	}
	if thinking.Thinking == nil || *thinking.Thinking != "" {
		t.Fatalf("aggregated thinking = %#v, want an explicit empty string", thinking.Thinking)
	}
	if thinking.Signature == nil || *thinking.Signature != sig {
		t.Fatalf("aggregated signature = %#v, want %q", thinking.Signature, sig)
	}
	if !strings.Contains(raw, `"thinking":""`) {
		t.Fatalf("explicit empty thinking field missing from aggregate: %s", raw)
	}
}

// TestStreamAggregationDecodesRedactedThinking covers the redacted variant of the
// same stream -> non-stream path.
func TestStreamAggregationDecodesRedactedThinking(t *testing.T) {
	const blob = "EvcBCkgIAxABGAIiQredactedStreamBlob=="
	sig := transformerModel.EncodeRedactedThinkingSignature(blob)
	blocks, raw := aggregateStreamForTest(t, []*transformerModel.InternalLLMResponse{
		{
			ID:    "msg_stream_redacted",
			Model: "claude-sonnet-4-5",
			Choices: []transformerModel.Choice{{
				Index: 0,
				Delta: &transformerModel.Message{Role: "assistant", ReasoningSignature: &sig},
			}},
		},
	})

	redacted := findMessageBlock(blocks, "redacted_thinking")
	if redacted == nil {
		t.Fatalf("redacted stream lost its data block: %#v", blocks)
	}
	if redacted.Data != blob {
		t.Fatalf("redacted data = %q, want %q", redacted.Data, blob)
	}
	if strings.Contains(raw, transformerModel.ReasoningSigRedactedPrefix) {
		t.Fatalf("redacted marker leaked into the aggregate: %s", raw)
	}
}
