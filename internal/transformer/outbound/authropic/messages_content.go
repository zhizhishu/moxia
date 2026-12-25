package authropic

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/samber/lo"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/mime"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

// claudeToolIDSanitizer matches any character not allowed in a Claude
// tool_use.id / tool_result.tool_use_id (Claude requires ^[a-zA-Z0-9_-]+$).
var claudeToolIDSanitizer = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// sanitizeClaudeToolID replaces characters a non-compliant upstream may put in a
// tool id (e.g. '/', '.', ':') with '_', so Claude does not reject the request.
// The mapping is deterministic, so a tool_use.id and its paired
// tool_result.tool_use_id — both derived from the same original id — stay equal
// and the pairing is preserved. Empty ids are left as-is (a synthetic replacement
// would risk mismatching the pair), mirroring CLIProxyAPI's SanitizeClaudeToolID.
func sanitizeClaudeToolID(id string) string {
	if id == "" {
		return ""
	}
	return claudeToolIDSanitizer.ReplaceAllString(id, "_")
}

func sanitizeClaudeToolIDPtr(id *string) *string {
	if id == nil {
		return nil
	}
	s := sanitizeClaudeToolID(*id)
	return &s
}

// toolUseInput returns a valid Claude tool_use.input. Claude requires input to be
// a JSON object, so arguments are used verbatim only when they are a valid JSON
// object; empty, syntactically invalid, or non-object arguments (including a codex
// freeform/custom tool's non-JSON payload) collapse to "{}" instead of being sent
// as-is and rejected — the same guard the reference relays use (CLIProxyAPI checks
// gjson.Valid && IsObject, axonhub SafeJSONRawMessage).
func toolUseInput(arguments string) json.RawMessage {
	if arguments != "" && json.Valid([]byte(arguments)) {
		if trimmed := strings.TrimSpace(arguments); len(trimmed) > 0 && trimmed[0] == '{' {
			return json.RawMessage(arguments)
		}
	}
	return json.RawMessage("{}")
}

func anthropicToolBlockType(toolCall model.ToolCall) string {
	if toolCall.ServerToolUse {
		return "server_tool_use"
	}
	return "tool_use"
}

func convertToolResultBlock(msg model.Message) anthropicModel.MessageContentBlock {
	block := anthropicModel.MessageContentBlock{
		Type:         "tool_result",
		ToolUseID:    sanitizeClaudeToolIDPtr(msg.ToolCallID),
		CacheControl: convertCacheControl(msg.CacheControl),
		IsError:      msg.ToolCallIsError,
	}

	if msg.Content.Content != nil {
		block.Content = &anthropicModel.MessageContent{
			Content: msg.Content.Content,
		}
	} else if len(msg.Content.MultipleContent) > 0 {
		blocks := make([]anthropicModel.MessageContentBlock, 0, len(msg.Content.MultipleContent))
		for _, part := range msg.Content.MultipleContent {
			switch part.Type {
			case "text":
				text := part.Text
				if text == nil {
					text = lo.ToPtr("")
				}
				blocks = append(blocks, anthropicModel.MessageContentBlock{
					Type: "text",
					Text: text,
				})
			case "image_url":
				if imageBlock := convertImageURLToBlock(part); imageBlock != nil {
					blocks = append(blocks, *imageBlock)
				}
			case "file":
				if docBlock := convertFileToDocumentBlock(part); docBlock != nil {
					blocks = append(blocks, *docBlock)
				}
			case "input_audio":
				// Audio inside a tool_result has no Anthropic equivalent either;
				// degrade to a visible placeholder instead of dropping it.
				if audioBlock := convertAudioToPlaceholderBlock(part); audioBlock != nil {
					blocks = append(blocks, *audioBlock)
				}
			}
		}

		if len(blocks) > 0 {
			block.Content = &anthropicModel.MessageContent{
				MultipleContent: blocks,
			}
		}
	}

	if block.Content == nil {
		block.Content = &anthropicModel.MessageContent{
			Content: lo.ToPtr(""),
		}
	}

	return block
}

func convertUserMessage(msg model.Message) []anthropicModel.MessageParam {
	content := buildMessageContent(msg)
	return []anthropicModel.MessageParam{{Role: "user", Content: content}}
}

func convertAssistantMessage(msg model.Message) []anthropicModel.MessageParam {
	if len(msg.ToolCalls) > 0 {
		return convertAssistantWithToolCalls(msg)
	}

	content := buildMessageContent(msg)
	return []anthropicModel.MessageParam{{Role: "assistant", Content: content}}
}

func convertAssistantWithToolCalls(msg model.Message) []anthropicModel.MessageParam {
	var blocks []anthropicModel.MessageContentBlock

	// Prepend the replayed reasoning block. A redacted-marked signature becomes a
	// redacted_thinking block (echoing the opaque payload); a normal reasoning
	// block becomes a signed thinking block. A thinking block without a valid
	// signature is dropped: Anthropic 400s on it, and a reasoning block that lost
	// its signature crossing a protocol boundary (codex Responses -> Anthropic
	// multi-turn, where claude's thinking.signature was never surfaced back as
	// reasoning.encrypted_content) must not be sent unsigned. A genuine
	// claude->claude turn always carries the signature, so this is a no-op there.
	// Mirrors CLIProxyAPI (drops on an empty signature).
	if block, ok := leadingReasoningBlock(msg); ok {
		blocks = append(blocks, block)
	}

	// Add text content if present
	if msg.Content.Content != nil && *msg.Content.Content != "" {
		blocks = append(blocks, anthropicModel.MessageContentBlock{
			Type:         "text",
			Text:         msg.Content.Content,
			CacheControl: convertCacheControl(msg.CacheControl),
		})
	} else if len(msg.Content.MultipleContent) > 0 {
		for _, part := range msg.Content.MultipleContent {
			if part.Type == "text" && part.Text != nil {
				blocks = append(blocks, anthropicModel.MessageContentBlock{
					Type:         "text",
					Text:         part.Text,
					CacheControl: convertCacheControl(part.CacheControl),
				})
			}
		}
	}

	// Add tool calls
	for _, toolCall := range msg.ToolCalls {
		blocks = append(blocks, anthropicModel.MessageContentBlock{
			Type:         anthropicToolBlockType(toolCall),
			ID:           sanitizeClaudeToolID(toolCall.ID),
			Name:         &toolCall.Function.Name,
			Input:        toolUseInput(toolCall.Function.Arguments),
			CacheControl: convertCacheControl(toolCall.CacheControl),
		})
	}

	if len(blocks) == 0 {
		return nil
	}

	blocks = reorderAssistantBlocks(blocks)

	return []anthropicModel.MessageParam{{
		Role:    "assistant",
		Content: anthropicModel.MessageContent{MultipleContent: blocks},
	}}
}

func buildMessageContent(msg model.Message) anthropicModel.MessageContent {
	// Handle simple string content
	if msg.Content.Content != nil {
		// Route to the block builder when there is cache_control, normal thinking,
		// or a redacted_thinking payload to replay; otherwise the redacted block
		// (which carries no ReasoningContent) would be dropped on this path.
		if msg.CacheControl != nil || hasThinkingContent(msg) || model.IsRedactedThinkingSignature(msg.ReasoningSignature) {
			return buildMultipleContentWithThinking(msg)
		}
		return anthropicModel.MessageContent{Content: msg.Content.Content}
	}

	// Handle multiple content parts
	if len(msg.Content.MultipleContent) > 0 {
		return convertMultiplePartContent(msg)
	}

	// A turn whose only block was reasoning (the caller sent [{type:"thinking"}] and nothing
	// else) must still carry that block. This path used to fall through to an empty MessageContent,
	// which marshalled as content:null — the caller's block array both changed shape and lost its
	// content. Measured before the fix: caller=[{"type":"thinking",...}] outbound=null.
	if block, ok := leadingReasoningBlock(msg); ok {
		return anthropicModel.MessageContent{
			MultipleContent: []anthropicModel.MessageContentBlock{block},
		}
	}

	// 调用方显式发了空块数组 (content: []): 原样发 [] 。必须排在 reasoning 回放之后 ——
	// thinking-only 回合在入站侧把块记在 ReasoningContent 里、块数组本身是空的, 那条要走上面的
	// 回放分支。nil 会被 MarshalJSON 编成 null, 那正是"content 变 null"的出口。
	if msg.Content.MultipleContent != nil && len(msg.Content.MultipleContent) == 0 {
		return anthropicModel.MessageContent{MultipleContent: []anthropicModel.MessageContentBlock{}}
	}

	return anthropicModel.MessageContent{}
}

func hasThinkingContent(msg model.Message) bool {
	// Non-empty thinking text, OR a signature-only thinking block (display:omitted
	// returns thinking:"" + signature; Anthropic docs require that pair to round-trip).
	if msg.ReasoningContent != nil && *msg.ReasoningContent != "" {
		return true
	}
	return anthropicThinkingSignaturePresent(msg.ReasoningSignature) &&
		!model.IsRedactedThinkingSignature(msg.ReasoningSignature) &&
		!model.HasProviderReasoningTag(msg.ReasoningSignature)
}

// anthropicThinkingSignaturePresent reports whether a captured reasoning signature can be
// replayed as an Anthropic thinking-block signature. Anthropic rejects (400) a thinking block
// whose signature is absent, so an unsigned reasoning block must be dropped rather than
// emitted. Mirrors CLIProxyAPI convertResponsesReasoningToClaudeThinking.
func anthropicThinkingSignaturePresent(sig *string) bool {
	return sig != nil && strings.TrimSpace(*sig) != ""
}

// leadingReasoningBlock returns the reasoning block that must be replayed at the
// head of a re-emitted assistant message, if any. A redacted-marked
// ReasoningSignature is replayed as a redacted_thinking block (echoing the
// opaque payload); a normal reasoning block is replayed as a signed thinking
// block. Anthropic 400s a thinking+tool continuation when a prior thinking /
// redacted_thinking block is not echoed back with its signature / data, so this
// keeps multi-turn thinking loops intact. Returns ok=false when there is nothing
// replayable (no reasoning, or an unsigned thinking block that Anthropic would
// reject — see anthropicThinkingSignaturePresent).
func leadingReasoningBlock(msg model.Message) (anthropicModel.MessageContentBlock, bool) {
	if model.IsRedactedThinkingSignature(msg.ReasoningSignature) {
		data, _ := model.DecodeRedactedThinkingSignature(*msg.ReasoningSignature)
		return anthropicModel.MessageContentBlock{Type: "redacted_thinking", Data: data}, true
	}
	// A foreign provider tag (Gemini thoughtSignature / OpenAI encrypted_content) is
	// not a valid Anthropic thinking signature; never replay it as one — Anthropic
	// would 400 the opaque cross-protocol blob.
	if model.HasProviderReasoningTag(msg.ReasoningSignature) {
		return anthropicModel.MessageContentBlock{}, false
	}
	// A signed thinking block must round-trip even when the text is empty: display:omitted
	// (Claude Code's common print-mode / golden shape) returns thinking:"" + signature,
	// and Anthropic docs require that pair to be sent back unchanged. Dropping it on
	// multi-turn (and on the signature-probe replay) is a shape/continuity bug.
	// An unsigned thinking block is still dropped — Anthropic 400s on that.
	if !anthropicThinkingSignaturePresent(msg.ReasoningSignature) {
		return anthropicModel.MessageContentBlock{}, false
	}
	thinking := msg.ReasoningContent
	if thinking == nil {
		empty := ""
		thinking = &empty
	}
	return anthropicModel.MessageContentBlock{
		Type:      "thinking",
		Thinking:  thinking,
		Signature: msg.ReasoningSignature,
	}, true
}

func buildMultipleContentWithThinking(msg model.Message) anthropicModel.MessageContent {
	var blocks []anthropicModel.MessageContentBlock

	// Prepend the replayed reasoning block (signed thinking or redacted_thinking);
	// an unsigned thinking block is dropped (see leadingReasoningBlock). The text
	// block below is always appended, so the assistant message is never left empty.
	if block, ok := leadingReasoningBlock(msg); ok {
		blocks = append(blocks, block)
	}

	blocks = append(blocks, anthropicModel.MessageContentBlock{
		Type:         "text",
		Text:         msg.Content.Content,
		CacheControl: convertCacheControl(msg.CacheControl),
	})

	return anthropicModel.MessageContent{MultipleContent: blocks}
}

func convertMultiplePartContent(msg model.Message) anthropicModel.MessageContent {
	blocks := make([]anthropicModel.MessageContentBlock, 0, len(msg.Content.MultipleContent)+1)

	// Prepend the replayed reasoning block (signed thinking or redacted_thinking)
	// so a multipart assistant turn (e.g. text + image) keeps its
	// thinking-continuity metadata. Without this the thinking block was silently
	// dropped here, and Anthropic 400s the next thinking+tool turn.
	if block, ok := leadingReasoningBlock(msg); ok {
		blocks = append(blocks, block)
	}

	for _, part := range msg.Content.MultipleContent {
		switch part.Type {
		case "text":
			if part.Text != nil {
				blocks = append(blocks, anthropicModel.MessageContentBlock{
					Type:         "text",
					Text:         part.Text,
					CacheControl: convertCacheControl(part.CacheControl),
				})
			}
		case "image_url":
			if part.ImageURL != nil && part.ImageURL.URL != "" {
				block := convertImageURLToBlock(part)
				if block != nil {
					blocks = append(blocks, *block)
				}
			}
		case "file":
			if block := convertFileToDocumentBlock(part); block != nil {
				blocks = append(blocks, *block)
			}
		case "input_audio":
			// Anthropic's Messages API has no audio input block, so audio sent
			// downstream over an Anthropic channel cannot be forwarded faithfully.
			// Rather than silently dropping it (which loses the turn's intent and
			// can desync a multimodal conversation), degrade to a visible text
			// placeholder and log a warning so the loss is observable. This mirrors
			// the sub2api "degrade, don't drop" philosophy.
			if block := convertAudioToPlaceholderBlock(part); block != nil {
				blocks = append(blocks, *block)
			}
		}
	}

	// Add tool calls if present
	for _, toolCall := range msg.ToolCalls {
		blocks = append(blocks, anthropicModel.MessageContentBlock{
			Type:         anthropicToolBlockType(toolCall),
			ID:           sanitizeClaudeToolID(toolCall.ID),
			Name:         &toolCall.Function.Name,
			Input:        toolUseInput(toolCall.Function.Arguments),
			CacheControl: convertCacheControl(toolCall.CacheControl),
		})
	}

	if len(blocks) == 0 {
		return anthropicModel.MessageContent{}
	}

	return anthropicModel.MessageContent{MultipleContent: blocks}
}

func convertImageURLToBlock(part model.MessageContentPart) *anthropicModel.MessageContentBlock {
	if part.ImageURL == nil || part.ImageURL.URL == "" {
		return nil
	}

	url := part.ImageURL.URL
	if parsed := xurl.ParseDataURL(url); parsed != nil {
		return &anthropicModel.MessageContentBlock{
			Type: "image",
			Source: &anthropicModel.ImageSource{
				Type:      "base64",
				MediaType: parsed.MediaType,
				Data:      parsed.Data,
			},
			CacheControl: convertCacheControl(part.CacheControl),
		}
	}

	return &anthropicModel.MessageContentBlock{
		Type: "image",
		Source: &anthropicModel.ImageSource{
			Type: "url",
			URL:  part.ImageURL.URL,
		},
		CacheControl: convertCacheControl(part.CacheControl),
	}
}

// convertFileToDocumentBlock rebuilds the internal "file" content part into an
// Anthropic `document` block, mirroring convertImageURLToBlock for images. It
// supports base64 (data URL or raw base64 + media type), remote url, and
// provider file_id sources. Returns nil when there is nothing to rebuild.
func convertFileToDocumentBlock(part model.MessageContentPart) *anthropicModel.MessageContentBlock {
	if part.File == nil {
		return nil
	}
	file := part.File

	var source *anthropicModel.ImageSource
	switch {
	case file.FileData != "":
		if parsed := xurl.ParseDataURL(file.FileData); parsed != nil {
			mediaType := parsed.MediaType
			if mediaType == "" {
				mediaType = file.MediaType
			}
			source = &anthropicModel.ImageSource{
				Type:      "base64",
				MediaType: mediaType,
				Data:      parsed.Data,
			}
		} else {
			source = &anthropicModel.ImageSource{
				Type:      "base64",
				MediaType: file.MediaType,
				Data:      file.FileData,
			}
		}
	case file.FileURL != "":
		// Prefer an explicit MediaType; otherwise infer it (network-free) from the
		// URL extension so the document block is not left with an empty media type.
		mediaType := file.MediaType
		if mediaType == "" {
			mediaType = mime.FromURL(file.FileURL)
		}
		source = &anthropicModel.ImageSource{
			Type:      "url",
			MediaType: mediaType,
			URL:       file.FileURL,
		}
	case file.FileID != "":
		source = &anthropicModel.ImageSource{
			Type:   "file",
			FileID: file.FileID,
		}
	default:
		return nil
	}

	return &anthropicModel.MessageContentBlock{
		Type:         "document",
		Source:       source,
		CacheControl: convertCacheControl(part.CacheControl),
	}
}
