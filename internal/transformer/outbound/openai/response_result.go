package openai

import (
	"encoding/json"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/octopus/internal/transformer/model"
)

func convertToLLMResponseFromResponses(resp *ResponsesResponse) *model.InternalLLMResponse {
	if resp == nil {
		return &model.InternalLLMResponse{
			Object: "chat.completion",
		}
	}

	result := &model.InternalLLMResponse{
		ID:          resp.ID,
		Object:      "chat.completion",
		Model:       resp.Model,
		Created:     resp.CreatedAt,
		ServiceTier: resp.ServiceTier,
	}

	var (
		contentParts       []model.MessageContentPart
		textContent        strings.Builder
		reasoningContent   strings.Builder
		reasoningSignature string
		toolCalls          []model.ToolCall
		// messagePhase carries the phase of the (last) assistant message output
		// item, so it survives the upstream->internal hop and the inbound rebuild
		// can re-emit it on the client-facing message item.
		messagePhase *string
		// messageItemID carries the upstream message item's own `id` (e.g.
		// "msg_0e71...") so the inbound rebuild echoes the upstream's id instead of
		// minting a short one. First non-empty id wins (a collapsed multi-part
		// message keeps the leading item's id); nil when the upstream sent none.
		messageItemID *string
	)

	for _, outputItem := range resp.Output {
		switch outputItem.Type {
		case "message":
			if outputItem.Content != nil {
				for _, item := range outputItem.Content.Items {
					if item.Type == "output_text" && item.Text != nil {
						textContent.WriteString(*item.Text)
					}
				}
			}
			if outputItem.Phase != nil {
				messagePhase = outputItem.Phase
			}
			if id := strings.TrimSpace(outputItem.ID); id != "" && messageItemID == nil {
				messageItemID = lo.ToPtr(id)
			}
		case "output_text":
			if outputItem.Text != nil {
				textContent.WriteString(*outputItem.Text)
			}
		case "function_call":
			toolCalls = append(toolCalls, model.ToolCall{
				ID:   outputItem.CallID,
				Type: "function",
				Function: model.FunctionCall{
					Name:      outputItem.Name,
					Arguments: outputItem.Arguments,
				},
			})
		case "custom_tool_call":
			// A custom (freeform) tool call keeps its input in `input`, and must be
			// re-emitted downstream as a custom_tool_call, so mark it as custom and
			// carry the freeform input as the tool-call arguments.
			toolCalls = append(toolCalls, model.ToolCall{
				ID:   outputItem.CallID,
				Type: model.ToolCallTypeCustom,
				Function: model.FunctionCall{
					Name:      outputItem.Name,
					Arguments: outputItem.Input,
				},
			})
		case "reasoning":
			for _, summary := range outputItem.Summary {
				reasoningContent.WriteString(summary.Text)
			}
			// Capture reasoning.encrypted_content (tagged as OpenAI-sourced) so a
			// bridged next turn can replay the encrypted blob via
			// Message.ReasoningSignature, and a cross-protocol replay never emits it as
			// another provider's signature.
			if outputItem.EncryptedContent != nil {
				if sig := strings.TrimSpace(*outputItem.EncryptedContent); sig != "" {
					reasoningSignature = model.TagOpenAIEncryptedContent(sig)
				}
			}
		case "image_generation_call":
			if outputItem.Result != nil && *outputItem.Result != "" {
				outputFormat := "png"
				if outputItem.OutputFormat != nil {
					outputFormat = *outputItem.OutputFormat
				}
				contentParts = append(contentParts, model.MessageContentPart{
					Type: "image_url",
					ImageURL: &model.ImageURL{
						URL: "data:image/" + outputFormat + ";base64," + *outputItem.Result,
					},
				})
			}
		}
	}

	choice := model.Choice{
		Index: 0,
		Message: &model.Message{
			Role:            "assistant",
			ToolCalls:       toolCalls,
			ResponsesPhase:  messagePhase,
			ResponsesItemID: messageItemID,
		},
	}

	// Set reasoning content if present
	if reasoningContent.Len() > 0 {
		choice.Message.ReasoningContent = lo.ToPtr(reasoningContent.String())
	}
	if reasoningSignature != "" {
		choice.Message.ReasoningSignature = lo.ToPtr(reasoningSignature)
	}

	// Set message content
	if textContent.Len() > 0 {
		if len(contentParts) > 0 {
			textPart := model.MessageContentPart{
				Type: "text",
				Text: lo.ToPtr(textContent.String()),
			}
			contentParts = append([]model.MessageContentPart{textPart}, contentParts...)
			choice.Message.Content = model.MessageContent{
				MultipleContent: contentParts,
			}
		} else {
			choice.Message.Content = model.MessageContent{
				Content: lo.ToPtr(textContent.String()),
			}
		}
	} else if len(contentParts) > 0 {
		choice.Message.Content = model.MessageContent{
			MultipleContent: contentParts,
		}
	}

	// Set finish reason based on status
	if len(toolCalls) > 0 {
		choice.FinishReason = lo.ToPtr("tool_calls")
	} else if resp.Status != nil {
		switch *resp.Status {
		case "completed":
			choice.FinishReason = lo.ToPtr("stop")
		case "failed":
			choice.FinishReason = lo.ToPtr("error")
		case "incomplete":
			choice.FinishReason = lo.ToPtr("length")
		}
	}

	result.Choices = []model.Choice{choice}
	result.Usage = convertResponsesUsage(resp.Usage)

	return result
}

func convertResponsesUsage(usage *ResponsesUsage) *model.Usage {
	if usage == nil {
		return nil
	}

	result := &model.Usage{
		PromptTokens:             usage.InputTokens,
		CompletionTokens:         usage.OutputTokens,
		TotalTokens:              usage.TotalTokens,
		CacheCreationInputTokens: usage.CacheCreationInputTokens,
	}

	if usage.InputTokenDetails.CachedTokens > 0 || usage.InputTokenDetails.AudioTokens > 0 {
		result.PromptTokensDetails = &model.PromptTokensDetails{
			CachedTokens: usage.InputTokenDetails.CachedTokens,
			AudioTokens:  usage.InputTokenDetails.AudioTokens,
		}
	}
	if usage.CacheReadInputTokens > 0 || usage.CacheCreationInputTokens > 0 {
		if result.PromptTokensDetails == nil {
			result.PromptTokensDetails = &model.PromptTokensDetails{}
		}
		if result.PromptTokensDetails.CachedTokens == 0 {
			result.PromptTokensDetails.CachedTokens = usage.CacheReadInputTokens
		}
		result.SeparateCacheInputTokens = result.CacheTokensExceedPrompt()
	}

	if usage.ReasoningTokensPresent || usage.OutputTokenDetails.ReasoningTokens > 0 || usage.OutputTokenDetails.AudioTokens > 0 || usage.OutputTokenDetails.AcceptedPredictionTokens > 0 || usage.OutputTokenDetails.RejectedPredictionTokens > 0 {
		result.CompletionTokensDetails = &model.CompletionTokensDetails{
			ReasoningTokensPresent:   usage.ReasoningTokensPresent,
			ReasoningTokens:          usage.OutputTokenDetails.ReasoningTokens,
			AudioTokens:              usage.OutputTokenDetails.AudioTokens,
			AcceptedPredictionTokens: usage.OutputTokenDetails.AcceptedPredictionTokens,
			RejectedPredictionTokens: usage.OutputTokenDetails.RejectedPredictionTokens,
		}
	}

	return result
}

// responsesStreamError is the error detail shape carried by a terminal Responses
// failure event. Code is kept as ResponsesErrorCode so both the OpenAI-style
// string codes and numeric status-like codes emitted by compatible gateways
// decode cleanly (see ResponsesErrorCode.UnmarshalJSON).
type responsesStreamError struct {
	Code    ResponsesErrorCode `json:"code,omitempty"`
	Type    string             `json:"type,omitempty"`
	Message string             `json:"message,omitempty"`
}

// ResponsesStreamFailure keeps the parsed upstream fields separate from the
// diagnostic Error text. Only the structured fields are policy replay evidence.
type ResponsesStreamFailure struct {
	Code, Type, Message string
}

func (e *ResponsesStreamFailure) Error() string {
	return "responses stream failed: " + e.reason()
}

func responsesStreamFailureReason(eventData []byte) string {
	return parseResponsesStreamFailure(eventData).reason()
}

func parseResponsesStreamFailure(eventData []byte) *ResponsesStreamFailure {
	var raw struct {
		Type     string                `json:"type"`
		Code     ResponsesErrorCode    `json:"code,omitempty"`
		Message  string                `json:"message,omitempty"`
		Error    *responsesStreamError `json:"error,omitempty"`
		Response *struct {
			Error *responsesStreamError `json:"error,omitempty"`
		} `json:"response,omitempty"`
	}
	if err := json.Unmarshal(eventData, &raw); err != nil {
		return &ResponsesStreamFailure{}
	}
	// Prefer the nested error carried on the response envelope for events that
	// normally wrap one (response.failed / response.completed); a bare "error"
	// event keeps the top-level `error` object. When the envelope has no error
	// but a top-level error object is present, fall back to that before using
	// the flattened top-level code/message.
	detail := raw.Error
	switch strings.TrimSpace(raw.Type) {
	case "response.failed", "response.completed":
		if raw.Response != nil && raw.Response.Error != nil {
			detail = raw.Response.Error
		} else if raw.Error != nil {
			detail = raw.Error
		}
	}
	// Flattened top-level code/message as the fallback when no nested error
	// object (or an empty one) is present.
	if detail == nil || (detail.Message == "" && detail.Code == "" && detail.Type == "") {
		detail = &responsesStreamError{Code: raw.Code, Message: raw.Message}
	}
	return &ResponsesStreamFailure{
		Code: strings.TrimSpace(string(detail.Code)), Type: strings.TrimSpace(detail.Type), Message: strings.TrimSpace(detail.Message),
	}
}

func (e *ResponsesStreamFailure) reason() string {
	// Preserve every piece of the upstream reason (message plus code/type when
	// present) so the failure is diagnosable. pack-1128 审查 P2：此处不打码——
	// 这段 reason 会烤进 error 本体经 attempts.Msg/relayLogs.Error 落库，本地/管理端
	// 按拍板必须原样；回下游客户端的打码由唯一出口 clientSafeUpstreamMessage 统一做。
	var parts []string
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	if e.Code != "" {
		parts = append(parts, "code: "+e.Code)
	}
	if e.Type != "" {
		parts = append(parts, "type: "+e.Type)
	}
	if len(parts) == 0 {
		return "upstream stream failed without error details"
	}
	return strings.Join(parts, ", ")
}
