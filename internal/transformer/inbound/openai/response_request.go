package openai

import (
	"encoding/json"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Conversion functions

func convertToInternalRequest(req *ResponsesRequest) (*model.InternalLLMRequest, error) {
	chatReq := &model.InternalLLMRequest{
		Model:                req.Model,
		Temperature:          req.Temperature,
		TopP:                 req.TopP,
		SafetyIdentifier:     req.SafetyIdentifier,
		Stream:               req.Stream,
		Store:                req.Store,
		ServiceTier:          req.ServiceTier,
		User:                 req.User,
		PromptCacheKey:       req.PromptCacheKey,
		PromptCacheRetention: req.PromptCacheRetention,
		PromptCacheOptions:   cloneRawMessage(req.PromptCacheOptions),
		PreviousResponseID:   req.PreviousResponseID,
		Metadata:             req.Metadata,
		ClientMetadata:       cloneRawMessage(req.ClientMetadata),
		MaxCompletionTokens:  req.MaxOutputTokens,
		TopLogprobs:          req.TopLogprobs,
		ParallelToolCalls:    req.ParallelToolCalls,
		ToolStream:           req.ToolStream,
		RawAPIFormat:         model.APIFormatOpenAIResponse,
		TransformerMetadata:  map[string]string{},
		Include:              append([]string(nil), req.Include...),
		ResponsesInputRaw:    cloneRawMessage(req.Input.Raw),
	}
	if req.Instructions != "" {
		chatReq.ResponsesInstructions = lo.ToPtr(req.Instructions)
	}
	if req.ToolChoice != nil {
		chatReq.ResponsesToolChoiceRaw = cloneRawMessage(req.ToolChoice.Raw)
	}
	if req.Text != nil {
		chatReq.ResponsesTextRaw = cloneRawMessage(req.Text.Raw)
	}
	if len(req.Tools) > 0 {
		chatReq.ResponsesToolsRaw = cloneResponsesToolsRaw(req.Tools)
	}
	chatReq.ResponsesCompactionTriggerOnly = isPureResponsesCompactionTriggerInput(&req.Input)
	chatReq.ResponsesCompactionTrigger = responsesInputHasCompactionTriggerItem(&req.Input)

	if req.Input.Text == nil && len(req.Input.Items) > 0 {
		chatReq.TransformOptions.ArrayInputs = lo.ToPtr(true)
	}

	// Convert reasoning
	if req.Reasoning != nil {
		if req.Reasoning.Effort != "" {
			chatReq.ReasoningEffort = req.Reasoning.Effort
		}
		// Preserve the client's reasoning.summary (a genuine codex CLI sends "auto") so the
		// Responses outbound can forward it verbatim; dropping it makes the upstream reason
		// silently and long turns stream nothing until the end (looks like a hang).
		if req.Reasoning.Summary != "" {
			chatReq.ReasoningSummary = req.Reasoning.Summary
		}
		// Preserve an explicitly chosen reasoning.context so the codex shaper forwards the
		// client's own value instead of substituting its default.
		if req.Reasoning.Context != "" {
			chatReq.ReasoningContext = req.Reasoning.Context
		}
		if req.Reasoning.MaxTokens != nil {
			chatReq.ReasoningBudget = req.Reasoning.MaxTokens
		}
	}

	// Convert tool choice
	if req.ToolChoice != nil {
		chatReq.ToolChoice = convertToolChoiceToInternal(req.ToolChoice)
	}

	// Convert instructions to system message
	messages := make([]model.Message, 0)
	if req.Instructions != "" {
		messages = append(messages, model.Message{
			Role: "system",
			Content: model.MessageContent{
				Content: lo.ToPtr(req.Instructions),
			},
		})
	}

	// Convert input to messages
	inputMessages, err := convertInputToMessages(&req.Input)
	if err != nil {
		return nil, err
	}
	messages = append(messages, inputMessages...)
	chatReq.Messages = messages

	// Convert tools
	if len(req.Tools) > 0 {
		tools, err := convertToolsToInternal(req.Tools)
		if err != nil {
			return nil, err
		}
		chatReq.Tools = tools
	}

	// Convert text format. A Responses typed json_schema carries name/
	// description/strict/schema; wrap it back into the Chat json_schema envelope
	// so the reverse conversion can faithfully unwrap every field.
	if req.Text != nil && req.Text.Format != nil && req.Text.Format.Type != "" {
		chatReq.ResponseFormat = responsesTextFormatToInternal(req.Text.Format)
	}

	return chatReq, nil
}

func responsesTextFormatToInternal(format *ResponsesTextFormat) *model.ResponseFormat {
	if format == nil {
		return nil
	}
	rf := &model.ResponseFormat{Type: format.Type}
	if format.Type == "json_schema" {
		wrapper := struct {
			Name        string          `json:"name,omitempty"`
			Description string          `json:"description,omitempty"`
			Strict      *bool           `json:"strict,omitempty"`
			Schema      json.RawMessage `json:"schema,omitempty"`
		}{
			Name:        format.Name,
			Description: format.Description,
			Strict:      format.Strict,
			Schema:      format.Schema,
		}
		if raw, err := json.Marshal(wrapper); err == nil {
			rf.JSONSchema = raw
		}
	} else {
		rf.JSONSchema = format.Schema
	}
	return rf
}

// Only the exact single-item form can bypass empty-message validation.
func isPureResponsesCompactionTriggerInput(input *ResponsesInput) bool {
	if input == nil || input.Text != nil {
		return false
	}
	if len(input.Raw) > 0 {
		// Non-trigger or multi-item inputs are already classified by the decoded
		// top-level items; do not re-decode a potentially large raw input.
		if len(input.Items) > 0 && (len(input.Items) != 1 || strings.TrimSpace(input.Items[0].Type) != "compaction_trigger") {
			return false
		}
		var items []map[string]json.RawMessage
		if err := json.Unmarshal(input.Raw, &items); err != nil || len(items) != 1 {
			return false
		}
		if len(items[0]) != 1 {
			return false
		}
		rawType, ok := items[0]["type"]
		if !ok {
			return false
		}
		var typ string
		if err := json.Unmarshal(rawType, &typ); err != nil {
			return false
		}
		return strings.TrimSpace(typ) == "compaction_trigger"
	}
	if len(input.Items) != 1 {
		return false
	}
	item := input.Items[0]
	return strings.TrimSpace(item.Type) == "compaction_trigger" &&
		item.Role == "" && item.Content == nil && item.Text == nil &&
		item.ImageURL == nil && item.Output == nil && item.CallID == "" &&
		item.Name == "" && item.Arguments == nil && item.Input == nil &&
		len(item.Summary) == 0 && item.EncryptedContent == nil &&
		item.FileID == nil && item.Filename == nil && item.FileData == nil && item.FileURL == nil
}

// Inspect decoded input items, never text, nested content or the beta header.
func responsesInputHasCompactionTriggerItem(input *ResponsesInput) bool {
	for i := range input.Items {
		if strings.TrimSpace(input.Items[i].Type) == "compaction_trigger" {
			return true
		}
	}
	return false
}

func cloneRawMessage(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	return out
}

func cloneResponsesToolsRaw(tools []ResponsesTool) []json.RawMessage {
	result := make([]json.RawMessage, 0, len(tools))
	for _, tool := range tools {
		if len(tool.Raw) == 0 {
			continue
		}
		result = append(result, cloneRawMessage(tool.Raw))
	}
	return result
}

func convertToolChoiceToInternal(src *ResponsesToolChoice) *model.ToolChoice {
	if src == nil {
		return nil
	}

	result := &model.ToolChoice{}
	if src.Mode != nil {
		result.ToolChoice = src.Mode
		return result
	}

	if src.Type != nil {
		name := ""
		if src.Name != nil {
			name = *src.Name
		}
		if name == "" && src.Function != nil {
			name = src.Function.Name
		}
		if name == "" {
			if strings.EqualFold(strings.TrimSpace(*src.Type), "image_generation") {
				return &model.ToolChoice{NamedToolChoice: &model.NamedToolChoice{Type: "image_generation"}}
			}
			return nil
		}
		result.NamedToolChoice = &model.NamedToolChoice{
			Type: "function",
			Function: model.ToolFunction{
				Name: name,
			},
		}
		return result
	}
	return nil
}

func convertInputToMessages(input *ResponsesInput) ([]model.Message, error) {
	if input == nil {
		return nil, nil
	}

	// Simple text input
	if input.Text != nil {
		return []model.Message{
			{
				Role: "user",
				Content: model.MessageContent{
					Content: input.Text,
				},
			},
		}, nil
	}

	// Array of items.
	//
	// pendingReasoningText and pendingReasoningSignature hold the content from a
	// reasoning item until we know what follows it.  DeepSeek V4 requires that the
	// reasoning_content which produced a tool call lives on the SAME assistant
	// message as that tool call; sending them as two separate consecutive assistant
	// messages causes a 400 on the second multi-turn request.
	//
	// Strategy:
	//   reasoning item      → save text/signature, do NOT emit yet.
	//   function_call item  → create the tool-call assistant message and inject the
	//                         saved reasoning text into its ReasoningContent (if it
	//                         is not already set); clear pending state.
	//   any other item      → flush any saved reasoning as a standalone assistant
	//                         message first (preserves existing behaviour for turns
	//                         where reasoning precedes a plain text response).
	messages := make([]model.Message, 0, len(input.Items))
	var pendingReasoningText string
	var pendingReasoningSignature string
	// lastToolCallMsgIdx points at the assistant message currently accumulating a
	// run of parallel tool calls, or -1 when the previous item was not a tool call.
	// Consecutive function_call items in the Responses input belong to the SAME
	// assistant turn (parallel calls) and MUST be merged into one assistant
	// message's tool_calls array. Emitting one assistant message per call produces
	// an assistant→assistant→tool→tool sequence that strict OpenAI-compatible
	// upstreams (DeepSeek) reject with a misleading deserialize error.
	lastToolCallMsgIdx := -1

	flushPendingReasoning := func() {
		if pendingReasoningText == "" && pendingReasoningSignature == "" {
			return
		}
		msg := model.Message{Role: "assistant"}
		if pendingReasoningText != "" {
			msg.ReasoningContent = lo.ToPtr(pendingReasoningText)
		}
		if pendingReasoningSignature != "" {
			msg.ReasoningSignature = lo.ToPtr(pendingReasoningSignature)
		}
		messages = append(messages, msg)
		pendingReasoningText = ""
		pendingReasoningSignature = ""
	}

	for _, item := range input.Items {
		if item.Type == "reasoning" {
			// Accumulate summary text.  Overwriting any prior value is intentional:
			// a new reasoning item in the same turn replaces the old one (this
			// should not happen in practice but guards against malformed histories).
			var sb strings.Builder
			for _, summary := range item.Summary {
				sb.WriteString(summary.Text)
			}
			if sb.Len() > 0 {
				pendingReasoningText = sb.String()
			}
			// Same single source-tagging as convertItemToMessage: an untagged OpenAI
			// ciphertext gets the OpenAI tag here too, so a reasoning item that precedes
			// tool calls reaches the outbound with the same provenance as a standalone one.
			if signature := encryptedContentReasoningSignature(item.EncryptedContent); signature != "" {
				pendingReasoningSignature = signature
			}
			// A reasoning item marks the start of a new assistant turn (it precedes
			// the tool calls it produced), so it closes any open parallel-call run.
			lastToolCallMsgIdx = -1
			// Do not emit a message yet; wait to see what follows.
			continue
		}

		if isResponsesToolCallItemType(item.Type) {
			msg, err := convertItemToMessage(&item)
			if err != nil {
				return nil, err
			}
			if msg != nil {
				if lastToolCallMsgIdx >= 0 && len(msg.ToolCalls) > 0 {
					// Parallel tool call in the SAME assistant turn: append it to the
					// open assistant message's tool_calls array instead of emitting a
					// second assistant message.
					messages[lastToolCallMsgIdx].ToolCalls = append(messages[lastToolCallMsgIdx].ToolCalls, msg.ToolCalls...)
				} else {
					// Inject the pending reasoning onto this tool-call assistant message.
					// Only inject when the message carries no reasoning already so the
					// function stays idempotent if the caller sets it elsewhere.
					if pendingReasoningText != "" && msg.GetReasoningContent() == "" {
						msg.ReasoningContent = lo.ToPtr(pendingReasoningText)
					}
					// Carry the reasoning signature too — the standalone-flush path and
					// convertItemToMessage both set it, so dropping it only here loses the
					// encrypted-reasoning signature on a reasoning->tool_call turn.
					if pendingReasoningSignature != "" && msg.ReasoningSignature == nil {
						msg.ReasoningSignature = lo.ToPtr(pendingReasoningSignature)
					}
					messages = append(messages, *msg)
					lastToolCallMsgIdx = len(messages) - 1
				}
			}
			pendingReasoningText = ""
			pendingReasoningSignature = ""
			continue
		}

		// Any other item (message, tool output, ...) ends the parallel tool-call
		// run and flushes pending reasoning as a standalone assistant message,
		// preserving prior behaviour for turns where reasoning precedes plain text.
		lastToolCallMsgIdx = -1
		flushPendingReasoning()

		msg, err := convertItemToMessage(&item)
		if err != nil {
			return nil, err
		}
		if msg != nil {
			messages = append(messages, *msg)
		}
	}

	// Flush any reasoning item that was the last in the array (e.g., a
	// reasoning-only response with no following text or tool call).
	flushPendingReasoning()

	return messages, nil
}
