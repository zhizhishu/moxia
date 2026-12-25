package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func convertToLLMResponseFromResponses(resp *ResponsesResponse, nativeImages ...bool) *model.InternalLLMResponse {
	if resp == nil {
		return &model.InternalLLMResponse{
			Object: "chat.completion",
		}
	}

	status := ""
	if resp.Status != nil {
		status = strings.ToLower(strings.TrimSpace(*resp.Status))
	}
	result := &model.InternalLLMResponse{
		ID:                resp.ID,
		Object:            "chat.completion",
		Model:             resp.Model,
		Created:           resp.CreatedAt,
		ServiceTier:       resp.ServiceTier,
		SystemFingerprint: resp.SystemFingerprint,
		ResponsesStatus:   status,
	}

	var (
		contentParts       []model.MessageContentPart
		textContent        strings.Builder
		reasoningContent   strings.Builder
		reasoningSignature string
		toolCalls          []model.ToolCall
		annotations        []json.RawMessage
		webSearchItems     []json.RawMessage
		compactionItems    []json.RawMessage
		outputSlots        []model.ResponsesOutputSlot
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

	for index, outputItem := range resp.Output {
		switch outputItem.Type {
		case "web_search_call":
			if raw := extractResponsesWebSearchItemRaw(outputItem); len(raw) != 0 {
				webSearchItems = append(webSearchItems, raw)
				outputSlots = append(outputSlots, model.ResponsesOutputSlot{Kind: "web_search", Raw: cloneRawMessage(raw)})
			}
		case "compaction", "compaction_summary":
			if raw := extractResponsesCompactionItemRaw(outputItem); len(raw) != 0 {
				compactionItems = append(compactionItems, raw)
				outputSlots = append(outputSlots, model.ResponsesOutputSlot{Kind: "compaction", Raw: cloneRawMessage(raw)})
			}
		case "message":
			itemAnnotations := extractResponsesOutputAnnotations(outputItem)
			annotations = append(annotations, itemAnnotations...)
			var slotText strings.Builder
			if outputItem.Content != nil {
				for _, item := range outputItem.Content.Items {
					if item.Type == "output_text" && item.Text != nil {
						textContent.WriteString(*item.Text)
						slotText.WriteString(*item.Text)
					}
				}
			}
			if outputItem.Phase != nil {
				messagePhase = outputItem.Phase
			}
			var slotID *string
			if id := strings.TrimSpace(outputItem.ID); id != "" {
				slotID = lo.ToPtr(id)
				if messageItemID == nil {
					messageItemID = lo.ToPtr(id)
				}
			}
			if slotText.Len() > 0 {
				outputSlots = append(outputSlots, model.ResponsesOutputSlot{
					Kind:        "message",
					Text:        slotText.String(),
					ItemID:      slotID,
					Phase:       outputItem.Phase,
					Annotations: append([]json.RawMessage(nil), itemAnnotations...),
				})
			}
		case "output_text":
			if outputItem.Text != nil {
				textContent.WriteString(*outputItem.Text)
				if *outputItem.Text != "" {
					outputSlots = append(outputSlots, model.ResponsesOutputSlot{Kind: "message", Text: *outputItem.Text})
				}
			}
		case "function_call":
			toolCalls = append(toolCalls, model.ToolCall{
				ID:    outputItem.CallID,
				Type:  "function",
				Index: len(toolCalls),
				Function: model.FunctionCall{
					Name:      outputItem.Name,
					Namespace: outputItem.Namespace,
					Arguments: outputItem.Arguments,
				},
			})
			outputSlots = append(outputSlots, model.ResponsesOutputSlot{Kind: "tool_call", Index: len(toolCalls) - 1})
		case "custom_tool_call":
			// A custom (freeform) tool call keeps its input in `input`, and must be
			// re-emitted downstream as a custom_tool_call, so mark it as custom and
			// carry the freeform input as the tool-call arguments.
			toolCalls = append(toolCalls, model.ToolCall{
				ID:    outputItem.CallID,
				Type:  model.ToolCallTypeCustom,
				Index: len(toolCalls),
				Function: model.FunctionCall{
					Name:      outputItem.Name,
					Namespace: outputItem.Namespace,
					Arguments: outputItem.Input,
				},
			})
			outputSlots = append(outputSlots, model.ResponsesOutputSlot{Kind: "tool_call", Index: len(toolCalls) - 1})
		case "reasoning":
			// Terminal reasoning snapshot: prefer the visible summary, and only fall
			// back to content[].reasoning_text when the summary carries no text.
			// Concatenating both would duplicate the same reasoning for an upstream
			// that reports it in both places (see responsesReasoningItemText).
			text := responsesReasoningItemText(outputItem)
			if text != "" {
				reasoningContent.WriteString(text)
			}
			// Capture reasoning.encrypted_content (tagged as OpenAI-sourced) so a
			// bridged next turn can replay the encrypted blob via
			// Message.ReasoningSignature, and a cross-protocol replay never emits it as
			// another provider's signature. A value that already carries a provider tag
			// is kept as-is: tagging it again would bury the inner tag and make the blob
			// undecodable for every consumer (the inbound Responses writer hands our own
			// tags back verbatim, so this is reachable).
			sig := ""
			if outputItem.EncryptedContent != nil {
				if rawSig := strings.TrimSpace(*outputItem.EncryptedContent); rawSig != "" {
					if model.HasProviderReasoningTag(&rawSig) {
						sig = rawSig
					} else {
						sig = model.TagOpenAIEncryptedContent(rawSig)
					}
					reasoningSignature = sig
				}
			}
			if text != "" || sig != "" {
				outputSlots = append(outputSlots, model.ResponsesOutputSlot{Kind: "reasoning", Text: text, Signature: sig})
			}
		case "image_generation_call":
			part := responsesImagePart(outputItem, index, len(nativeImages) != 0 && nativeImages[0])
			if part.ImageURL != nil || part.ResponsesImage != nil {
				contentParts = append(contentParts, part)
				outputSlots = append(outputSlots, model.ResponsesOutputSlot{Kind: "image", Index: index})
			}
		}
	}

	choice := model.Choice{
		Index: 0,
		Message: &model.Message{
			Role:                     "assistant",
			ToolCalls:                toolCalls,
			ResponsesPhase:           messagePhase,
			ResponsesItemID:          messageItemID,
			ResponsesAnnotations:     annotations,
			ResponsesWebSearchItems:  webSearchItems,
			ResponsesCompactionItems: compactionItems,
			ResponsesOutputSlots:     outputSlots,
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

	// Set finish reason based on status. A terminal non-completed status wins over
	// tool calls: an incomplete response that carries a tool call must still report
	// "length" so downstream keeps status=incomplete instead of completed.
	switch status {
	case "failed", "error", "cancelled":
		choice.FinishReason = lo.ToPtr("error")
	case "incomplete":
		choice.FinishReason = lo.ToPtr("length")
	default:
		if len(toolCalls) > 0 {
			choice.FinishReason = lo.ToPtr("tool_calls")
		} else if status == "completed" {
			choice.FinishReason = lo.ToPtr("stop")
		}
	}

	result.Choices = []model.Choice{choice}
	result.Usage = convertResponsesUsage(resp.Usage)

	return result
}

// responsesReasoningItemText returns the reasoning text one Responses reasoning
// output item carries: the accumulated summary first, and content[].reasoning_text
// ONLY as a fallback when the summary carries no text at all.
//
// Priority mirrors sub2api internal/pkg/apicompat/responses_reasoning.go
// (responsesReasoningText). Every summary part contributes its text — the previous
// implementation concatenated all of item.Summary unconditionally, so an upstream
// that omits summary[].type keeps its reasoning instead of losing it to a
// type-filtered read. The fallback is skipped whenever the summary produced text,
// so an upstream reporting the same reasoning in both places is not duplicated.
func responsesReasoningItemText(item ResponsesItem) string {
	var summary strings.Builder
	for _, part := range item.Summary {
		summary.WriteString(part.Text)
	}
	if summary.Len() > 0 {
		return summary.String()
	}
	if item.Content == nil {
		return ""
	}
	var raw strings.Builder
	for _, part := range item.Content.Items {
		if part.Type == "reasoning_text" && part.Text != nil {
			raw.WriteString(*part.Text)
		}
	}
	return raw.String()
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

	result.CompletionTokensReported = usage.OutputZeroReported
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

func responsesImagePart(item ResponsesItem, index int, native bool) model.MessageContentPart {
	var part model.MessageContentPart
	if item.Result != nil && *item.Result != "" {
		format := "png"
		if item.OutputFormat != nil && *item.OutputFormat != "" {
			format = strings.ToLower(*item.OutputFormat)
		}
		switch format {
		case "svg":
			format = "svg+xml"
		case "jpg":
			format = "jpeg"
		}
		part.Type = "image_url"
		part.ImageURL = &model.ImageURL{URL: "data:image/" + format + ";base64," + *item.Result}
	}
	if native {
		raw := item.Raw
		if len(raw) == 0 {
			raw, _ = json.Marshal(item)
		}
		part.ResponsesImage = &model.ResponsesImageData{Index: index, Raw: raw}
	}
	return part
}

// Preserve only dimensions the upstream supplied; do not infer image usage
// from a tool declaration, a preview frame, or the number of results.
func captureResponsesImageUsage(u *model.Usage, body []byte, event bool) {
	if u == nil || !bytes.Contains(body, []byte(`"image_tokens"`)) {
		return
	}
	type details struct {
		Text        int64 `json:"text_tokens"`
		Image       int64 `json:"image_tokens"`
		CachedImage int64 `json:"cached_image_tokens"`
	}
	type breakdown struct {
		Input  details `json:"input_tokens_details"`
		Output details `json:"output_tokens_details"`
	}
	var wire struct {
		Usage    *breakdown `json:"usage"`
		Response *struct {
			Usage *breakdown `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(body, &wire) != nil {
		return
	}
	d := wire.Usage
	if event && wire.Response != nil && wire.Response.Usage != nil {
		d = wire.Response.Usage
	}
	if d == nil {
		return
	}
	add := func(dst *[]model.ModalityTokenCount, kind string, n int64) {
		if n > 0 {
			*dst = append(*dst, model.ModalityTokenCount{Modality: kind, TokenCount: n})
		}
	}
	add(&u.PromptModalityTokenDetails, "TEXT", d.Input.Text)
	add(&u.PromptModalityTokenDetails, "IMAGE", d.Input.Image)
	add(&u.PromptModalityTokenDetails, "CACHED_IMAGE", d.Input.CachedImage)
	add(&u.CompletionModalityTokenDetails, "TEXT", d.Output.Text)
	add(&u.CompletionModalityTokenDetails, "IMAGE", d.Output.Image)
}

func (o *ResponseOutbound) firstImageDone(id string, index int) bool {
	if o.imageItemsDone == nil {
		o.imageItemsDone = make(map[string]bool)
	}
	if id == "" {
		id = fmt.Sprintf("#%d", index)
	}
	if o.imageItemsDone[id] {
		return false
	}
	o.imageItemsDone[id] = true
	return true
}

func (o *ResponseOutbound) terminalImageChoice(response *ResponsesResponse) *model.Choice {
	var parts []model.MessageContentPart
	var stripped *ResponsesResponse
	for index, item := range response.Output {
		if item.Type != "image_generation_call" {
			continue
		}
		if stripped == nil {
			copyResponse := *response
			copyResponse.Output = append([]ResponsesItem(nil), response.Output...)
			stripped = &copyResponse
		}
		stripped.Output[index] = ResponsesItem{} // preserve tool output indexes.
		if o.firstImageDone(item.ID, index) {
			part := responsesImagePart(item, index, !o.skipResponseMetadata)
			if part.ImageURL != nil || part.ResponsesImage != nil {
				parts = append(parts, part)
			}
		}
	}
	if stripped == nil {
		return o.terminalOutputChoice(response)
	}
	choice := o.terminalOutputChoice(stripped)
	if len(parts) == 0 {
		return choice
	}
	if choice == nil {
		choice = &model.Choice{Message: &model.Message{Role: "assistant"}}
	}
	choice.Message.Content.MultipleContent = append(choice.Message.Content.MultipleContent, parts...)
	return choice
}
