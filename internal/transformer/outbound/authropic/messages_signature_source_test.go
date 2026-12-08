package authropic

import (
	"strings"
	"testing"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func assistantParamForTest(t *testing.T, msgs []anthropicModel.MessageParam) anthropicModel.MessageParam {
	t.Helper()
	for _, msg := range msgs {
		if msg.Role == "assistant" {
			return msg
		}
	}
	t.Fatalf("no assistant message in %#v", msgs)
	return anthropicModel.MessageParam{}
}

func findContentBlock(blocks []anthropicModel.MessageContentBlock, blockType string) *anthropicModel.MessageContentBlock {
	for i := range blocks {
		if blocks[i].Type == blockType {
			return &blocks[i]
		}
	}
	return nil
}

// TestAnthropicOutboundEchoesBareClaudeSignatureOnlyThinking pins the bare
// Claude echo convention: display:"omitted" responses carry thinking:"" plus a
// signature, and a Claude -> Responses -> Claude turn reaches this transformer as
// a bare (untagged) ReasoningSignature because the Responses inbound copies
// encrypted_content verbatim. It must be re-emitted unchanged, with the explicit
// empty thinking text, not dropped as "empty reasoning".
func TestAnthropicOutboundEchoesBareClaudeSignatureOnlyThinking(t *testing.T) {
	sig := "EosnCkYICxIMMb3LzNrMuTESTSIG"
	req := &model.InternalLLMRequest{
		Model: "claude-sonnet-4-5",
		Messages: []model.Message{
			{Role: "user", Content: model.MessageContent{Content: stringPtr("continue")}},
			{Role: "assistant", ReasoningSignature: &sig},
		},
	}

	assistant := assistantParamForTest(t, convertToAnthropicRequest(req).Messages)
	thinking := findContentBlock(assistant.Content.MultipleContent, "thinking")
	if thinking == nil {
		t.Fatalf("bare Claude signature-only thinking was dropped: %#v", assistant.Content.MultipleContent)
	}
	if thinking.Thinking == nil || *thinking.Thinking != "" {
		t.Fatalf("signature-only thinking must carry an explicit empty thinking field, got %#v", thinking.Thinking)
	}
	if thinking.Signature == nil || *thinking.Signature != sig {
		t.Fatalf("bare Claude signature = %#v, want %q", thinking.Signature, sig)
	}
}

// TestAnthropicOutboundReplaysRedactedThinkingSignatureOnly covers the other
// Anthropic-native signature kind: a redacted-marked ReasoningSignature must
// become a redacted_thinking block carrying the decoded data, even when there is
// no visible thinking text.
func TestAnthropicOutboundReplaysRedactedThinkingSignatureOnly(t *testing.T) {
	const blob = "EvcBCkgIAxABGAIiQredactedBlobPayload=="
	sig := model.EncodeRedactedThinkingSignature(blob)
	answer := "visible answer"
	req := &model.InternalLLMRequest{
		Model: "claude-sonnet-4-5",
		Messages: []model.Message{
			{Role: "user", Content: model.MessageContent{Content: stringPtr("continue")}},
			{
				Role:               "assistant",
				ReasoningSignature: &sig,
				Content:            model.MessageContent{Content: &answer},
			},
		},
	}

	blocks := assistantParamForTest(t, convertToAnthropicRequest(req).Messages).Content.MultipleContent
	redacted := findContentBlock(blocks, "redacted_thinking")
	if redacted == nil {
		t.Fatalf("redacted thinking was dropped: %#v", blocks)
	}
	if redacted.Data != blob {
		t.Fatalf("redacted_thinking data = %q, want %q", redacted.Data, blob)
	}
	if findContentBlock(blocks, "thinking") != nil {
		t.Fatalf("redacted marker must not also be emitted as thinking: %#v", blocks)
	}
	if findContentBlock(blocks, "text") == nil {
		t.Fatalf("visible text must survive alongside redacted thinking: %#v", blocks)
	}

	// Signature-only redacted turn (no visible content): the fallback path must
	// still emit the redacted_thinking block.
	req.Messages[1].Content = model.MessageContent{}
	blocks = assistantParamForTest(t, convertToAnthropicRequest(req).Messages).Content.MultipleContent
	if len(blocks) != 1 || blocks[0].Type != "redacted_thinking" || blocks[0].Data != blob {
		t.Fatalf("signature-only redacted thinking was dropped: %#v", blocks)
	}
}

// TestAnthropicOutboundDropsForeignReasoningSignatures pins that a Gemini
// thoughtSignature or an OpenAI encrypted_content blob is never emitted as a
// Claude thinking.signature. The foreign reasoning text is stripped too: sending
// another provider's ciphertext (or its thinking body) as Claude provenance is
// the cross-protocol mix-up the source tags exist to prevent.
func TestAnthropicOutboundDropsForeignReasoningSignatures(t *testing.T) {
	cases := []struct {
		name string
		sig  string
	}{
		{"gemini thoughtSignature", model.TagGeminiThoughtSignature("gemini-raw-signature")},
		{"openai encrypted_content", model.TagOpenAIEncryptedContent("openai-encrypted-content")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig := tc.sig
			reasoning := "foreign reasoning body"
			answer := "answer"
			req := &model.InternalLLMRequest{
				Model: "claude-sonnet-4-5",
				Messages: []model.Message{
					{Role: "user", Content: model.MessageContent{Content: stringPtr("continue")}},
					{
						Role:               "assistant",
						ReasoningContent:   &reasoning,
						ReasoningSignature: &sig,
						Content:            model.MessageContent{Content: &answer},
						ToolCalls: []model.ToolCall{{
							ID:       "toolu_1",
							Type:     "function",
							Function: model.FunctionCall{Name: "lookup", Arguments: `{}`},
						}},
					},
				},
			}

			blocks := assistantParamForTest(t, convertToAnthropicRequest(req).Messages).Content.MultipleContent
			if findContentBlock(blocks, "thinking") != nil || findContentBlock(blocks, "redacted_thinking") != nil {
				t.Fatalf("foreign signature must not become Claude thinking: %#v", blocks)
			}
			for _, block := range blocks {
				if block.Signature != nil {
					t.Fatalf("foreign signature leaked into a %q block: %q", block.Type, *block.Signature)
				}
				if block.Thinking != nil && strings.Contains(*block.Thinking, "foreign reasoning body") {
					t.Fatalf("foreign reasoning body was replayed as Claude thinking: %#v", blocks)
				}
			}
			if findContentBlock(blocks, "text") == nil || findContentBlock(blocks, "tool_use") == nil {
				t.Fatalf("text/tool_use blocks must survive the foreign-signature drop: %#v", blocks)
			}

			// The text-only assistant path must apply the same gate. The answer may be
			// represented as a plain string or as a text block; both are valid here.
			req.Messages[1].ToolCalls = nil
			assistant := assistantParamForTest(t, convertToAnthropicRequest(req).Messages)
			blocks = assistant.Content.MultipleContent
			if findContentBlock(blocks, "thinking") != nil || findContentBlock(blocks, "redacted_thinking") != nil {
				t.Fatalf("foreign signature leaked on the text-only path: %#v", blocks)
			}
			if findContentBlock(blocks, "text") == nil && (assistant.Content.Content == nil || *assistant.Content.Content != answer) {
				t.Fatalf("answer must survive on the text-only path: %#v", assistant.Content)
			}
		})
	}
}
