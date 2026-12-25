package openai

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

func convertToResponsesAPIResponse(resp *model.InternalLLMResponse) *ResponsesResponse {
	result := &ResponsesResponse{
		Object:            "response",
		ID:                resp.ID,
		Model:             resp.Model,
		CreatedAt:         resp.Created,
		Output:            make([]ResponsesItem, 0),
		Status:            lo.ToPtr("completed"),
		ServiceTier:       resp.ServiceTier,
		SystemFingerprint: resp.SystemFingerprint,
	}

	// Convert usage
	result.Usage = convertUsageToResponses(resp.Usage)

	var images []indexedResponseImage
	// Convert choices to output items
	for _, choice := range resp.Choices {
		var message *model.Message
		if choice.Message != nil {
			message = choice.Message
		} else if choice.Delta != nil {
			message = choice.Delta
		}

		if message == nil {
			continue
		}

		if len(message.ResponsesOutputSlots) > 0 {
			result.Output = append(result.Output, responsesOutputItemsFromSlots(message)...)
		} else {
			legacyItems, legacyImages := legacyResponsesOutputItems(message)
			result.Output = append(result.Output, legacyItems...)
			images = append(images, legacyImages...)
		}

		// Set status based on finish reason
		if choice.FinishReason != nil {
			switch *choice.FinishReason {
			case "stop":
				result.Status = lo.ToPtr("completed")
			case "length":
				result.Status = lo.ToPtr("incomplete")
			case "tool_calls":
				result.Status = lo.ToPtr("completed")
			case "error":
				result.Status = lo.ToPtr("failed")
			}
		}
	}

	// A real upstream Responses status wins over the finish-reason projection:
	// an incomplete response that carries tool calls must stay incomplete rather
	// than being promoted to completed by the tool_calls finish reason.
	switch strings.ToLower(strings.TrimSpace(resp.ResponsesStatus)) {
	case "incomplete":
		result.Status = lo.ToPtr("incomplete")
	case "failed", "error", "cancelled":
		result.Status = lo.ToPtr("failed")
	case "completed":
		result.Status = lo.ToPtr("completed")
	}

	result.Output = insertResponseImages(result.Output, images)
	// If no output items, create empty message
	if len(result.Output) == 0 {
		emptyText := ""
		result.Output = []ResponsesItem{
			{
				ID:   generateMessageItemID(),
				Type: "message",
				Role: "assistant",
				Content: &ResponsesInput{
					Items: []ResponsesItem{
						{
							Type: "output_text",
							Text: &emptyText,
						},
					},
				},
				Status: lo.ToPtr("completed"),
			},
		}
	}

	return result
}

func responsesOutputItemsFromSlots(message *model.Message) []ResponsesItem {
	if message == nil {
		return nil
	}
	out := make([]ResponsesItem, 0, len(message.ResponsesOutputSlots))
	for _, slot := range message.ResponsesOutputSlots {
		switch slot.Kind {
		case "reasoning":
			if item := responsesReasoningOutputItem(slot.Text, slot.Signature); item != nil {
				out = append(out, *item)
			}
		case "message":
			if slot.Text == "" {
				continue
			}
			annotations := &[]ResponsesAnnotation{}
			if len(slot.Annotations) > 0 {
				annotations = lo.ToPtr(rawToResponsesAnnotations(slot.Annotations))
			}
			phase := slot.Phase
			if phase == nil {
				phase = message.ResponsesPhase
			}
			itemID := slot.ItemID
			if itemID == nil {
				itemID = message.ResponsesItemID
			}
			out = append(out, responsesMessageOutputItem(slot.Text, annotations, phase, itemID))
		case "web_search":
			if item, ok := rawToWebSearchItem(slot.Raw); ok {
				out = append(out, item)
			}
		case "tool_call":
			if slot.Index < 0 || slot.Index >= len(message.ToolCalls) {
				continue
			}
			out = append(out, responsesToolCallOutputItem(message.ToolCalls[slot.Index]))
		case "image":
			if item, ok := responsesImageSlotItem(message, slot.Index); ok {
				out = append(out, item)
			}
		case "compaction":
			if item, _, ok := rawToCompactionItem(slot.Raw); ok {
				out = append(out, item)
			}
		}
	}
	return out
}

func responsesReasoningOutputItem(text, signature string) *ResponsesItem {
	if text == "" && signature == "" {
		return nil
	}
	item := ResponsesItem{
		ID:     generateReasoningItemID(),
		Type:   "reasoning",
		Status: lo.ToPtr("completed"),
	}
	if text != "" {
		item.Summary = []ResponsesReasoningSummary{{Type: "summary_text", Text: text}}
	}
	if signature != "" {
		sig := signature
		item.EncryptedContent = &sig
	}
	return &item
}

func responsesMessageOutputItem(text string, annotations *[]ResponsesAnnotation, phase *string, itemID *string) ResponsesItem {
	return ResponsesItem{
		ID:   responsesMessageItemIDFrom(itemID),
		Type: "message",
		Role: "assistant",
		Content: &ResponsesInput{
			Items: []ResponsesItem{
				{
					Type:        "output_text",
					Text:        &text,
					Annotations: annotations,
				},
			},
		},
		Status: lo.ToPtr("completed"),
		Phase:  phase,
	}
}

func responsesMessageItemIDFrom(itemID *string) string {
	if itemID != nil {
		if id := strings.TrimSpace(*itemID); id != "" {
			return id
		}
	}
	return generateMessageItemID()
}

func responsesToolCallOutputItem(toolCall model.ToolCall) ResponsesItem {
	callID := strings.TrimSpace(toolCall.ID)
	if callID == "" {
		callID = generateToolCallID()
	}
	itemID := generateFunctionCallItemID()
	if toolCall.Type == model.ToolCallTypeCustom {
		itemID = generateCustomToolCallItemID()
	}
	if toolCall.Type == model.ToolCallTypeCustom {
		input := toolCall.Function.Arguments
		return ResponsesItem{
			ID:        itemID,
			Type:      "custom_tool_call",
			CallID:    callID,
			Name:      toolCall.Function.Name,
			Namespace: toolCall.Function.Namespace,
			Input:     &input,
			Status:    lo.ToPtr("completed"),
		}
	}
	if toolCall.Type == model.ToolCallTypeMCP {
		return ResponsesItem{
			ID:        itemID,
			Type:      "mcp_tool_call",
			CallID:    callID,
			Name:      toolCall.Function.Name,
			Arguments: lo.ToPtr(normalizeToolArguments(toolCall.Function.Arguments)),
			Status:    lo.ToPtr("completed"),
		}
	}
	return ResponsesItem{
		ID:        itemID,
		Type:      "function_call",
		CallID:    callID,
		Name:      toolCall.Function.Name,
		Namespace: toolCall.Function.Namespace,
		Arguments: lo.ToPtr(normalizeToolArguments(toolCall.Function.Arguments)),
		Status:    lo.ToPtr("completed"),
	}
}

func responsesImageSlotItem(message *model.Message, outputIndex int) (ResponsesItem, bool) {
	if message == nil {
		return ResponsesItem{}, false
	}
	for _, part := range message.Content.MultipleContent {
		meta := part.ResponsesImage
		if meta == nil || meta.Index != outputIndex {
			continue
		}
		return nativeImageItem(meta)
	}
	return ResponsesItem{}, false
}

func legacyResponsesOutputItems(message *model.Message) ([]ResponsesItem, []indexedResponseImage) {
	var out []ResponsesItem
	var images []indexedResponseImage

	if message.ReasoningContent != nil && *message.ReasoningContent != "" {
		reasoningItem := ResponsesItem{
			ID:     generateReasoningItemID(),
			Type:   "reasoning",
			Status: lo.ToPtr("completed"),
			Summary: []ResponsesReasoningSummary{
				{
					Type: "summary_text",
					Text: *message.ReasoningContent,
				},
			},
		}
		if message.ReasoningSignature != nil && *message.ReasoningSignature != "" {
			reasoningItem.EncryptedContent = message.ReasoningSignature
		}
		out = append(out, reasoningItem)
	}

	for _, raw := range message.ResponsesWebSearchItems {
		if item, ok := rawToWebSearchItem(raw); ok {
			out = append(out, item)
		}
	}

	for _, toolCall := range message.ToolCalls {
		out = append(out, responsesToolCallOutputItem(toolCall))
	}

	annotations := &[]ResponsesAnnotation{}
	if len(message.ResponsesAnnotations) > 0 {
		annotations = lo.ToPtr(rawToResponsesAnnotations(message.ResponsesAnnotations))
	}
	if message.Content.Content != nil && *message.Content.Content != "" {
		text := *message.Content.Content
		out = append(out, responsesMessageOutputItem(text, annotations, message.ResponsesPhase, message.ResponsesItemID))
	} else if len(message.Content.MultipleContent) > 0 {
		contentItems := make([]ResponsesItem, 0)
		for _, part := range message.Content.MultipleContent {
			if meta := part.ResponsesImage; meta != nil {
				if item, ok := nativeImageItem(meta); ok {
					images = append(images, indexedResponseImage{meta.Index, item})
				}
				continue
			}
			switch part.Type {
			case "text":
				if part.Text != nil {
					text := *part.Text
					contentItems = append(contentItems, ResponsesItem{
						Type:        "output_text",
						Text:        &text,
						Annotations: &[]ResponsesAnnotation{},
					})
				}
			case "image_url":
				if part.ImageURL != nil {
					out = append(out, ResponsesItem{
						ID:     generateImageGenerationItemID(),
						Type:   "image_generation_call",
						Role:   "assistant",
						Result: lo.ToPtr(xurl.ExtractBase64FromDataURL(part.ImageURL.URL)),
						Status: lo.ToPtr("completed"),
					})
				}
			}
		}
		if len(contentItems) > 0 {
			contentItems[0].Annotations = annotations
			out = append(out, ResponsesItem{
				ID:      responsesMessageItemID(message),
				Type:    "message",
				Role:    "assistant",
				Content: &ResponsesInput{Items: contentItems},
				Status:  lo.ToPtr("completed"),
				Phase:   message.ResponsesPhase,
			})
		}
	}

	for _, raw := range message.ResponsesCompactionItems {
		if item, _, ok := rawToCompactionItem(raw); ok {
			out = append(out, item)
		}
	}

	return out, images
}

func convertUsageToResponses(usage *model.Usage) *ResponsesUsage {
	if usage == nil {
		return nil
	}

	result := &ResponsesUsage{
		InputTokens:  usage.PromptTokens,
		OutputTokens: usage.CompletionTokens,
		TotalTokens:  usage.TotalTokens,
	}

	// Anthropic input_tokens excludes cache tokens; OpenAI Responses input_tokens includes them.
	if usage.AnthropicUsage || usage.SeparateCacheInputTokens {
		var cachedTokens int64
		if usage.PromptTokensDetails != nil {
			cachedTokens = usage.PromptTokensDetails.CachedTokens
		}
		result.InputTokens = usage.PromptTokens + cachedTokens + usage.CacheCreationInputTokens
	}

	if usage.PromptTokensDetails != nil {
		result.InputTokenDetails.CachedTokens = usage.PromptTokensDetails.CachedTokens
		result.InputTokenDetails.AudioTokens = usage.PromptTokensDetails.AudioTokens
	}

	if usage.CompletionTokensDetails != nil {
		result.OutputTokenDetails.ReasoningTokens = usage.CompletionTokensDetails.ReasoningTokens
		result.OutputTokenDetails.AudioTokens = usage.CompletionTokensDetails.AudioTokens
		result.OutputTokenDetails.AcceptedPredictionTokens = usage.CompletionTokensDetails.AcceptedPredictionTokens
		result.OutputTokenDetails.RejectedPredictionTokens = usage.CompletionTokensDetails.RejectedPredictionTokens
	}

	return result
}

// Official Responses API id prefixes per item type. A codex/Responses client echoes
// these ids back in the next request's input history, and strict upstreams validate
// the prefix per type (400 "Invalid 'input[N].id' ... Expected an ID that begins with
// 'msg'"). So mint what the real backend mints: msg_ / rs_ / fc_ / ig_.
func generateMessageItemID() string {
	return fmt.Sprintf("msg_%s", lo.RandomString(16, lo.AlphanumericCharset))
}

// responsesMessageItemID returns the id to emit on a rebuilt message output item:
// the upstream's own id when the Responses outbound parse captured one, else a
// freshly minted msg_ fallback. This keeps a same-protocol Responses relay
// upstream-faithful — oct echoes the id the upstream minted (e.g. a long msg_ hex)
// instead of a short synthesized one, so the client's next-turn echo carries the
// id format the upstream expects. generateMessageItemID stays the fallback for the
// upstream-sent-no-id case.
func responsesMessageItemID(message *model.Message) string {
	if message != nil && message.ResponsesItemID != nil {
		if id := strings.TrimSpace(*message.ResponsesItemID); id != "" {
			return id
		}
	}
	return generateMessageItemID()
}

func generateReasoningItemID() string {
	return fmt.Sprintf("rs_%s", lo.RandomString(16, lo.AlphanumericCharset))
}

func generateFunctionCallItemID() string {
	return fmt.Sprintf("fc_%s", lo.RandomString(16, lo.AlphanumericCharset))
}

// generateCustomToolCallItemID mints the item id for a custom (freeform) tool
// call. Strict upstreams validate the prefix per item type and demand ctc_ for
// custom_tool_call ("Invalid 'input[N].id' ... Expected an ID that begins with
// 'ctc'"); reusing the fc_ function-call prefix here poisoned client history.
// Fix modelled on sub2api responses_client_tools.go responsesToolCallItemIDPrefix
// (:296): custom_tool_call -> ctc_, function_call -> fc_.
func generateCustomToolCallItemID() string {
	return fmt.Sprintf("ctc_%s", lo.RandomString(16, lo.AlphanumericCharset))
}

func generateToolCallID() string {
	return fmt.Sprintf("call_%s", lo.RandomString(16, lo.AlphanumericCharset))
}

func generateImageGenerationItemID() string {
	return fmt.Sprintf("ig_%s", lo.RandomString(16, lo.AlphanumericCharset))
}

func generateResponseID() string {
	return fmt.Sprintf("resp_%s", lo.RandomString(24, lo.AlphanumericCharset))
}

type indexedResponseImage struct {
	index int
	item  ResponsesItem
}

func nativeImageItem(meta *model.ResponsesImageData) (ResponsesItem, bool) {
	var header struct{ ID, Type string }
	if meta.Event != "" || json.Unmarshal(meta.Raw, &header) != nil || header.Type != "image_generation_call" {
		return ResponsesItem{}, false
	}
	return ResponsesItem{Type: header.Type, ID: header.ID, Raw: meta.Raw}, true
}

func insertResponseImages(out []ResponsesItem, images []indexedResponseImage) []ResponsesItem {
	sort.SliceStable(images, func(i, j int) bool { return images[i].index < images[j].index })
	var seen map[string]bool
	for _, image := range images {
		if id := image.item.ID; id != "" {
			if seen == nil {
				seen = make(map[string]bool)
			}
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		n := max(0, min(image.index, len(out)))
		out = append(out, ResponsesItem{})
		copy(out[n+1:], out[n:])
		out[n] = image.item
	}
	return out
}

func (i *ResponseInbound) nativeImageEvents(meta *model.ResponsesImageData) [][]byte {
	if meta.Index < 0 {
		return nil
	}
	i.nextOutputIndex = max(i.nextOutputIndex, meta.Index+1)
	if meta.Event == "" {
		item, ok := nativeImageItem(meta)
		if !ok {
			return nil
		}
		return [][]byte{i.enqueueEvent(&ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: &meta.Index, Item: &item})}
	}
	// Progress frames can be large. Forward them once and do not retain
	// preview payloads in the chunk list used to aggregate completed items.
	var event map[string]json.RawMessage
	if json.Unmarshal(meta.Raw, &event) != nil {
		return nil
	}
	meta.Raw = nil
	event["sequence_number"], _ = json.Marshal(i.sequenceNumber)
	i.sequenceNumber++
	raw, err := json.Marshal(event)
	if err != nil {
		return nil
	}
	return [][]byte{formatSSEData(raw)}
}
