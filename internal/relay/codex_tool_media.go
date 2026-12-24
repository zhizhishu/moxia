package relay

import (
	"strings"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

// This file holds the Codex/Responses tool-result media mapping. It lives outside
// codex_shape.go because that file sits close to its legacy size cap and this is a
// self-contained concern: one internal tool message in, one paired tool-output item out
// (custom_tool_call_output for a known custom call, otherwise function_call_output).
//
// C-P0-2: a Responses upstream accepts function_call_output.output in two shapes — a
// plain string (text only) or an array of input_text / input_image / input_file parts.
// Octopus's synthesis path (synthesizeCodexResponsesInputRaw) used to flatten every
// tool result through messageTextContent, so media a tool actually returned — a
// genuine Anthropic tool_result image/document block, an MCP tool result replayed as a
// Responses function_call_output array, a PDF carried as an input_file — silently
// disappeared on the way to a codex-shaped upstream. Pure-text results keep the exact
// wire shape they had before (a bare string); the native codex raw-input passthrough
// is untouched (prepareCodexRequestShape forwards a codex-shaped input verbatim).
//
// The part mappings are NOT re-implemented here: openai.ConvertToolOutputContentItems
// is the single source of truth shared with the outbound Responses transformer, and it
// already drops a filename-only file part and a whitespace-only image url. Reference:
// CLIProxyAPI codex/openai/chat-completions/codex_openai_request.go
// setToolCallOutputContentDoc / toolOutputContentPart / codexInputFilePart.

// codexToolOutputItem builds the ordinary function_call_output item for one internal
// tool message. It returns nil for a tool message with no call_id: an item the upstream
// could never pair with its function_call, dropped exactly as before.
func codexToolOutputItem(msg transformerModel.Message) map[string]any {
	return codexToolOutputItemForCall(msg, "")
}

// codexToolOutputItemForCall builds the paired tool-output item for one internal tool
// message. callType is the internal ToolCall.Type of the call announced for the same
// call_id in the same resynthesis segment (empty when no such call is known). Only an
// explicitly known custom call pairs with custom_tool_call_output; every other result
// (ordinary function calls, MCP calls, unknown/orphan ids) keeps the legacy
// function_call_output type. Pairing never uses tool names, positions or guesses.
func codexToolOutputItemForCall(msg transformerModel.Message, callType string) map[string]any {
	callID := ""
	if msg.ToolCallID != nil {
		callID = strings.TrimSpace(*msg.ToolCallID)
	}
	if callID == "" {
		return nil
	}
	itemType := "function_call_output"
	if callType == transformerModel.ToolCallTypeCustom {
		itemType = "custom_tool_call_output"
	}
	return map[string]any{
		"type":    itemType,
		"call_id": callID,
		"output":  codexToolOutputValue(msg.Content),
	}
}

// codexToolOutputValue returns the value of the tool-output item's `output`: either the
// same plain string the text-only path always produced, or the shared converter's
// input_* items once the result actually carries image or file media. The items are
// returned as the converter's own []openai.ResponsesItem (no map round-trip), so the
// wire member names come from the one mapping in the tree.
func codexToolOutputValue(content transformerModel.MessageContent) any {
	if content.Content != nil {
		return *content.Content
	}
	items := openai.ConvertToolOutputContentItems(content.MultipleContent)
	if !codexContentItemsHaveMedia(items) {
		// Text-only result, audio-only result, or parts the shared converter rejected
		// (filename-only file, whitespace-only image url): keep the historical
		// flattened text so a non-media tool result cannot drift on the wire.
		return messageTextContent(content)
	}
	return items
}

// codexContentItemsHaveMedia reports whether the shared converter produced an image or
// document part; without one the caller keeps the legacy bare-string output.
func codexContentItemsHaveMedia(items []openai.ResponsesItem) bool {
	for _, item := range items {
		switch item.Type {
		case "input_image", "input_file":
			return true
		}
	}
	return false
}
