package openai

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func convertItemToMessage(item *ResponsesItem) (*model.Message, error) {
	if item == nil {
		return nil, nil
	}

	switch {
	case item.Type == "message" || item.Type == "input_text" || item.Type == "":
		msg := &model.Message{
			Role: normalizeResponsesInputRole(item.Role),
		}

		if item.Content != nil && len(item.Content.Items) > 0 && item.isOutputMessageContent() {
			msg.Content = convertContentItemsToMessageContent(item.GetContentItems())
		} else if item.Content != nil {
			msg.Content = convertInputToMessageContent(*item.Content)
		} else if item.Text != nil {
			msg.Content = model.MessageContent{Content: item.Text}
		}

		return msg, nil

	case item.Type == "input_image":
		if item.ImageURL != nil {
			return &model.Message{
				Role: normalizeResponsesInputRole(item.Role),
				Content: model.MessageContent{
					MultipleContent: []model.MessageContentPart{
						{
							Type: "image_url",
							ImageURL: &model.ImageURL{
								URL:    *item.ImageURL,
								Detail: item.Detail,
							},
						},
					},
				},
			}, nil
		}
		return nil, nil

	case item.Type == "input_file":
		if filePart := convertInputFileToPart(*item); filePart != nil {
			return &model.Message{
				Role: normalizeResponsesInputRole(item.Role),
				Content: model.MessageContent{
					MultipleContent: []model.MessageContentPart{*filePart},
				},
			}, nil
		}
		return nil, nil

	case isResponsesToolCallItemType(item.Type):
		callID := strings.TrimSpace(item.CallID)
		if callID == "" {
			callID = strings.TrimSpace(item.ID)
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = strings.TrimSuffix(strings.TrimSpace(item.Type), "_call")
		}
		toolCall := model.ToolCall{
			ID:   callID,
			Type: "function",
			Function: model.FunctionCall{
				Name:      name,
				Namespace: item.Namespace,
				Arguments: lo.FromPtr(item.Arguments),
			},
		}
		// A custom (freeform) tool call carries its payload in `input`, not
		// `arguments`, and must keep its custom nature so the outbound side
		// re-emits a custom_tool_call rather than a function_call — a codex
		// client that registered a custom tool rejects a function_call in its
		// place, and on multi-turn the freeform payload would otherwise be
		// dropped. Mirror the client-facing emit path (the custom branches in
		// handleToolCalls / closeToolItem / convertToResponsesAPIResponse).
		if item.Type == "custom_tool_call" {
			toolCall.Type = model.ToolCallTypeCustom
			if item.Input != nil {
				toolCall.Function.Arguments = lo.FromPtr(item.Input)
			}
		}
		// An mcp_tool_call input item has the same shape as a function_call (CallID / Name /
		// JSON-string Arguments). Mark it as ToolCallTypeMCP so the outbound→internal→inbound
		// round-trip can re-emit an mcp_tool_call (not a generic function_call) — the codex /
		// cursor client routes the call by item.type to its MCP handler. P1-6 minimal slice.
		if item.Type == "mcp_tool_call" {
			toolCall.Type = model.ToolCallTypeMCP
		}
		return &model.Message{
			Role:      "assistant",
			ToolCalls: []model.ToolCall{toolCall},
		}, nil

	case isResponsesToolOutputItemType(item.Type):
		callID := strings.TrimSpace(item.CallID)
		if callID == "" {
			callID = strings.TrimSpace(item.ID)
		}
		content := model.MessageContent{Content: lo.ToPtr("")}
		if item.Output != nil {
			content = convertInputToMessageContent(*item.Output)
			if content.Content == nil && len(content.MultipleContent) == 0 {
				content.Content = lo.ToPtr("")
			}
		}
		msg := &model.Message{
			Role:       "tool",
			ToolCallID: lo.ToPtr(callID),
			Content:    content,
		}
		if name := strings.TrimSpace(item.Name); name != "" {
			msg.ToolCallName = lo.ToPtr(name)
		}
		return msg, nil

	case item.Type == "reasoning":
		msg := &model.Message{
			Role: "assistant",
		}

		var reasoningText strings.Builder
		for _, summary := range item.Summary {
			reasoningText.WriteString(summary.Text)
		}

		if reasoningText.Len() > 0 {
			msg.ReasoningContent = lo.ToPtr(reasoningText.String())
		}

		// Resolve the blob's provenance exactly once: our own echo marker decodes back to
		// the bare Claude thinking.signature the Anthropic outbound replays, a known
		// provider tag is kept byte-for-byte, and any other blob becomes an OpenAI
		// ciphertext so it can never be replayed as another provider's signature.
		if signature := encryptedContentReasoningSignature(item.EncryptedContent); signature != "" {
			msg.ReasoningSignature = lo.ToPtr(signature)
		}

		return msg, nil

	default:
		return nil, nil
	}
}

func normalizeResponsesInputRole(role string) string {
	switch strings.TrimSpace(role) {
	case "":
		return "user"
	case "developer":
		return "system"
	default:
		return role
	}
}

// convertInputFileToPart maps a Codex / OpenAI Responses `input_file` item to
// the internal "file" content part, preserving base64 data, remote url, file id
// and filename so the document can be faithfully rebuilt outbound. Returns nil
// when the item carries no usable file reference.
func convertInputFileToPart(item ResponsesItem) *model.MessageContentPart {
	file := &model.File{}
	has := false
	if item.Filename != nil && *item.Filename != "" {
		file.Filename = *item.Filename
		has = true
	}
	if item.FileData != nil && *item.FileData != "" {
		file.FileData = *item.FileData
		has = true
	}
	if item.FileURL != nil && *item.FileURL != "" {
		file.FileURL = *item.FileURL
		has = true
	}
	if item.FileID != nil && *item.FileID != "" {
		file.FileID = *item.FileID
		has = true
	}
	if !has {
		return nil
	}
	return &model.MessageContentPart{
		Type: "file",
		File: file,
	}
}

func convertInputToMessageContent(input ResponsesInput) model.MessageContent {
	if input.Text != nil {
		return model.MessageContent{Content: input.Text}
	}

	parts := make([]model.MessageContentPart, 0, len(input.Items))
	for _, item := range input.Items {
		switch item.Type {
		case "input_text", "text", "output_text":
			if item.Text != nil {
				parts = append(parts, model.MessageContentPart{
					Type: "text",
					Text: item.Text,
				})
			}
		case "input_image":
			if item.ImageURL != nil {
				parts = append(parts, model.MessageContentPart{
					Type: "image_url",
					ImageURL: &model.ImageURL{
						URL:    *item.ImageURL,
						Detail: item.Detail,
					},
				})
			}
		case "input_file":
			if filePart := convertInputFileToPart(item); filePart != nil {
				parts = append(parts, *filePart)
			}
		}
	}

	if len(parts) == 1 && parts[0].Type == "text" && parts[0].Text != nil {
		return model.MessageContent{Content: parts[0].Text}
	}

	return model.MessageContent{MultipleContent: parts}
}

func convertContentItemsToMessageContent(items []ResponsesContentItem) model.MessageContent {
	if len(items) == 1 && (items[0].Type == "output_text" || items[0].Type == "input_text" || items[0].Type == "text") {
		return model.MessageContent{Content: lo.ToPtr(items[0].Text)}
	}

	parts := make([]model.MessageContentPart, 0, len(items))
	for _, item := range items {
		switch item.Type {
		case "output_text", "input_text", "text":
			parts = append(parts, model.MessageContentPart{
				Type: "text",
				Text: lo.ToPtr(item.Text),
			})
		}
	}

	return model.MessageContent{MultipleContent: parts}
}

func convertToolsToInternal(tools []ResponsesTool) ([]model.Tool, error) {
	result := make([]model.Tool, 0, len(tools))

	for _, tool := range tools {
		switch tool.Type {
		case "function", "mcp_tool_call":
			params, err := json.Marshal(tool.Parameters)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal function parameters: %w", err)
			}

			result = append(result, model.Tool{
				Type: "function",
				Function: model.Function{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  params,
					Strict:      tool.Strict,
				},
			})

		case "image_generation":
			result = append(result, model.Tool{
				Type: "image_generation",
				ImageGeneration: &model.ImageGeneration{
					Model:             tool.Model,
					Action:            tool.Action,
					Complexity:        tool.Complexity,
					FrameCount:        tool.FrameCount,
					FrameDurationMs:   tool.FrameDurationMs,
					SVG:               append(json.RawMessage(nil), tool.SVG...),
					Background:        tool.Background,
					InputFidelity:     tool.InputFidelity,
					InputImageMask:    tool.InputImageMask,
					Moderation:        tool.Moderation,
					OutputFormat:      tool.OutputFormat,
					Quality:           tool.Quality,
					Size:              tool.Size,
					OutputCompression: tool.OutputCompression,
					PartialImages:     tool.PartialImages,
					Watermark:         tool.Watermark,
				},
			})
		}
	}

	return result, nil
}

// buildClientToolTypeByToolName records the original OpenAI Responses "type" of every
// inbound request tool whose type needs to be round-tripped through the chat upstream
// (which only knows type=function) and re-emitted on the Responses side under its
// original type. Currently only "mcp_tool_call" is tracked here; tools of type
// "function" / "image_generation" / etc. are NOT recorded (they fall back to the
// default function_call behaviour on the response side).
func buildClientToolTypeByToolName(tools []ResponsesTool) map[string]string {
	if len(tools) == 0 {
		return nil
	}
	result := make(map[string]string, len(tools))
	for _, tool := range tools {
		switch tool.Type {
		case "mcp_tool_call":
			result[tool.Name] = tool.Type
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}
