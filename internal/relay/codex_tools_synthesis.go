package relay

import (
	"encoding/json"
	"strings"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func responsesInputRawLooksCodexShaped(raw json.RawMessage) bool {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || raw[0] != '[' {
		return false
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return false
	}
	for _, item := range items {
		// Incremental tool/reasoning turns arrive as native Codex Responses
		// items (function_call_output / function_call / reasoning) with no
		// message item. The client already sent them in Codex shape, so pass
		// them through untouched to keep reasoning/encrypted_content continuity
		// and a stable prompt cache prefix. Re-synthesizing would drop the
		// reasoning items and change the byte order, forcing the upstream to
		// think from scratch and miss the prompt cache.
		switch strings.TrimSpace(codexShapeStringValue(item["type"])) {
		case "message":
			if _, ok := item["content"]; ok {
				return true
			}
		case "function_call_output", "function_call", "reasoning",
			// Native codex tool-call / tool-output increments — kept in lockstep with the inbound
			// parser's isResponsesToolCallItemType / isResponsesToolOutputItemType
			// (transformer/inbound/openai/response.go). A genuine codex custom/mcp/tool-search/
			// local-shell continuation whose raw input is only one of these increments must be
			// recognized as codex-shaped and passed through untouched: resynthesis rewrites it into
			// a generic function_call/function_call_output and loses the byte fidelity the upstream
			// requires for custom/mcp tool history.
			"tool_call", "local_shell_call", "tool_search_call", "custom_tool_call", "mcp_tool_call",
			"tool_search_output", "custom_tool_call_output", "mcp_tool_call_output",
			// V2 remote compaction items are opaque model-state items; resynthesis would drop them.
			"compaction_trigger", "compaction", "compaction_summary":
			return true
		}
	}
	return false
}

func synthesizeCodexResponsesInputRaw(messages []transformerModel.Message) json.RawMessage {
	items := make([]map[string]any, 0, len(messages))
	// call_id -> internal call type for calls announced in this resynthesis segment.
	// A tool result is paired with its own call_id only; consumed ids are removed so a
	// completed call can never classify a later result, and a later call reusing the id
	// replaces the entry with its own type.
	pendingCallTypes := make(map[string]string)
	pendingCallNamespaces := make(map[string]string)
	for _, msg := range messages {
		switch msg.Role {
		case "system", "developer":
			continue
		case "assistant":
			items = append(items, codexAssistantItems(msg)...)
			for _, toolCall := range msg.ToolCalls {
				callID := codexToolCallID(toolCall)
				if callID == "" {
					continue
				}
				pendingCallTypes[callID] = toolCall.Type
				if namespace := strings.TrimSpace(toolCall.Function.Namespace); namespace != "" {
					pendingCallNamespaces[callID] = namespace
				} else {
					delete(pendingCallNamespaces, callID)
				}
			}
		case "tool":
			callType := ""
			callNamespace := ""
			if msg.ToolCallID != nil {
				callID := strings.TrimSpace(*msg.ToolCallID)
				if known, ok := pendingCallTypes[callID]; ok {
					callType = known
					callNamespace = pendingCallNamespaces[callID]
					delete(pendingCallTypes, callID)
					delete(pendingCallNamespaces, callID)
				}
			}
			if item := codexToolOutputItemForCall(msg, callType); item != nil {
				if itemType, _ := item["type"].(string); itemType == "function_call_output" && callNamespace != "" {
					item["namespace"] = callNamespace
				}
				items = append(items, item)
			}
		default:
			if item := codexUserMessageItem(msg); item != nil {
				items = append(items, item)
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return nil
	}
	return raw
}

func codexUserMessageItem(msg transformerModel.Message) map[string]any {
	content := codexInputContentItems(msg.Content)
	if len(content) == 0 {
		return nil
	}
	role := strings.TrimSpace(msg.Role)
	if role == "" || role == "function" || role == "tool" {
		role = "user"
	}
	return map[string]any{
		"type":    "message",
		"role":    role,
		"content": content,
	}
}

func codexAssistantItems(msg transformerModel.Message) []map[string]any {
	items := make([]map[string]any, 0, len(msg.ToolCalls)+2)
	// When re-synthesizing a bridged/rebuilt assistant turn that carries encrypted
	// reasoning, emit the reasoning item first so the next Responses request keeps
	// encrypted_content continuity. Mirror the outbound Responses converter: keep
	// the encrypted blob, strip any id, and backfill summary:[] (empty when no
	// summary text is available). Without this, resynthesis drops the signature and
	// the upstream has to re-think from scratch / rejects unsigned continuity.
	// Emit the reasoning item ONLY for an OpenAI-encrypted-tagged signature, using the
	// raw (untagged) blob as encrypted_content. A foreign/untagged signature (Gemini
	// thoughtSignature, Anthropic thinking/redacted, DeepSeek bare) must NOT become an
	// OpenAI encrypted_content, or the upstream rejects the cross-protocol blob.
	if raw, ok := transformerModel.OpenAIEncryptedContent(msg.ReasoningSignature); ok {
		reasoningItem := map[string]any{
			"type":              "reasoning",
			"encrypted_content": raw,
			"summary":           []map[string]any{},
		}
		if text := strings.TrimSpace(msg.GetReasoningContent()); text != "" {
			reasoningItem["summary"] = []map[string]any{{
				"type": "summary_text",
				"text": text,
			}}
		}
		items = append(items, reasoningItem)
	}
	if text := strings.TrimSpace(messageTextContent(msg.Content)); text != "" {
		messageItem := map[string]any{
			"type":   "message",
			"role":   "assistant",
			"status": "completed",
			"content": []map[string]any{{
				"type": "output_text",
				"text": text,
			}},
		}
		if msg.ResponsesPhase != nil && strings.TrimSpace(*msg.ResponsesPhase) != "" {
			messageItem["phase"] = *msg.ResponsesPhase
		}
		items = append(items, messageItem)
	}
	for _, toolCall := range msg.ToolCalls {
		callID := codexToolCallID(toolCall)
		if callID == "" {
			continue
		}
		// A custom (freeform) tool call keeps its wire type and `input` field; emitting
		// function_call/arguments would lose the custom nature and put freeform text in
		// the JSON-arguments slot. Mirrors the outbound Responses request builder.
		if toolCall.Type == transformerModel.ToolCallTypeCustom {
			item := map[string]any{
				"type":    "custom_tool_call",
				"call_id": callID,
				"name":    strings.TrimSpace(toolCall.Function.Name),
				"input":   toolCall.Function.Arguments,
			}
			if namespace := strings.TrimSpace(toolCall.Function.Namespace); namespace != "" {
				item["namespace"] = namespace
			}
			items = append(items, item)
			continue
		}
		item := map[string]any{
			"type":      "function_call",
			"call_id":   callID,
			"name":      strings.TrimSpace(toolCall.Function.Name),
			"arguments": toolCall.Function.Arguments,
		}
		if namespace := strings.TrimSpace(toolCall.Function.Namespace); namespace != "" {
			item["namespace"] = namespace
		}
		items = append(items, item)
	}
	return items
}

// codexInputContentItems builds a synthesized user message's content array. Text and
// image parts keep their hand-built map shape; a document reuses the shared outbound
// Responses converter, so a file part (e.g. a Gemini inlineData PDF) is not dropped.
func codexInputContentItems(content transformerModel.MessageContent) []any {
	if content.Content != nil {
		text := *content.Content
		if strings.TrimSpace(text) == "" {
			return nil
		}
		return []any{map[string]any{
			"type": "input_text",
			"text": text,
		}}
	}
	items := make([]any, 0, len(content.MultipleContent))
	for _, part := range content.MultipleContent {
		switch part.Type {
		case "text":
			if part.Text != nil && strings.TrimSpace(*part.Text) != "" {
				items = append(items, map[string]any{
					"type": "input_text",
					"text": *part.Text,
				})
			}
		case "image_url":
			if part.ImageURL != nil && strings.TrimSpace(part.ImageURL.URL) != "" {
				item := map[string]any{
					"type":      "input_image",
					"image_url": part.ImageURL.URL,
				}
				if part.ImageURL.Detail != nil && strings.TrimSpace(*part.ImageURL.Detail) != "" {
					item["detail"] = *part.ImageURL.Detail
				}
				items = append(items, item)
			}
		case "file":
			// Reuse the shared converter: it emits input_file only for a resolvable
			// document (data url, url or file id) and drops a filename-only part.
			for _, item := range openai.ConvertToolOutputContentItems([]transformerModel.MessageContentPart{part}) {
				items = append(items, item)
			}
		}
	}
	return items
}

func messageTextContent(content transformerModel.MessageContent) string {
	if content.Content != nil {
		return *content.Content
	}
	var sb strings.Builder
	for _, part := range content.MultipleContent {
		if part.Type != "text" || part.Text == nil {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(*part.Text)
	}
	return sb.String()
}

func codexToolCallID(toolCall transformerModel.ToolCall) string {
	callID := strings.TrimSpace(toolCall.ID)
	if callID == "" {
		callID = strings.TrimSpace(toolCall.Function.Name)
	}
	return callID
}

func codexShapeStringValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	default:
		return ""
	}
}
