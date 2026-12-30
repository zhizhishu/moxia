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
	native := len(nativeImages) != 0 && nativeImages[0]
	return convertToLLMResponseFromResponsesSelecting(resp, native, nil)
}

func convertToLLMResponseFromResponsesSelecting(resp *ResponsesResponse, native bool, includeImage func(index int, item ResponsesItem) bool) *model.InternalLLMResponse {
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
			if includeImage != nil && !includeImage(index, outputItem) {
				continue
			}
			part := responsesImagePart(outputItem, index, native)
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
		PromptTokens:                    usage.InputTokens,
		CompletionTokens:                usage.OutputTokens,
		TotalTokens:                     usage.TotalTokens,
		CacheCreationInputTokens:        usage.CacheCreationInputTokens,
		OpenAICacheWrite:                usage.cacheWrite,
		PromptTokensPresent:             usage.InputTokensPresent || usage.InputTokens != 0,
		CacheCreationInputTokensPresent: usage.CacheCreationInputTokensPresent || usage.CacheCreationInputTokens != 0,
	}

	result.CompletionTokensReported = usage.OutputZeroReported
	cachedPresent := usage.CachedTokensPresent || usage.CacheReadInputTokensPresent ||
		usage.InputTokenDetails.CachedTokens != 0 || usage.CacheReadInputTokens != 0
	if usage.InputTokenDetails.CachedTokens > 0 || usage.InputTokenDetails.AudioTokens > 0 || cachedPresent {
		result.PromptTokensDetails = &model.PromptTokensDetails{
			CachedTokens:        usage.InputTokenDetails.CachedTokens,
			CachedTokensPresent: cachedPresent,
			AudioTokens:         usage.InputTokenDetails.AudioTokens,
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
	if usage.CacheReadInputTokensPresent || usage.CachedTokensPresent ||
		(result.PromptTokensDetails != nil && result.PromptTokensDetails.CachedTokensPresent) {
		result.CacheReadInputTokensPresent = true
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
	hasImage := false
	for _, item := range response.Output {
		if item.Type == "image_generation_call" {
			hasImage = true
			break
		}
	}
	if !hasImage {
		return o.terminalOutputChoice(response)
	}
	converted := convertToLLMResponseFromResponsesSelecting(response, !o.skipResponseMetadata, func(index int, item ResponsesItem) bool {
		return o.firstImageDone(item.ID, index)
	})
	var parts []model.MessageContentPart
	if converted != nil && len(converted.Choices) > 0 && converted.Choices[0].Message != nil {
		for _, part := range converted.Choices[0].Message.Content.MultipleContent {
			if part.ResponsesImage != nil || part.ImageURL != nil {
				parts = append(parts, part)
			}
		}
	}
	choice := o.finishTerminalOutputChoice(response, converted)
	if len(parts) == 0 {
		return choice
	}
	if choice == nil {
		choice = &model.Choice{Message: &model.Message{Role: "assistant"}}
	}
	if o.hasTextStream {
		choice.Message.Content.MultipleContent = append(choice.Message.Content.MultipleContent, parts...)
		return choice
	}
	content := choice.Message.Content.MultipleContent
	if len(content) > 0 && content[0].Type == "text" && content[0].Text != nil &&
		content[0].ResponsesImage == nil && content[0].ImageURL == nil {
		text := *content[0].Text
		choice.Message.Content.Content = &text
		content = content[1:]
	}
	if len(content) == 0 {
		content = append(content, parts...)
	}
	choice.Message.Content.MultipleContent = content
	return choice
}
