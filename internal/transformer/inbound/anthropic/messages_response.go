package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

func (i *MessagesInbound) TransformResponse(ctx context.Context, response *model.InternalLLMResponse) ([]byte, error) {
	// Store the response for later retrieval
	i.storedResponse = response
	resp := projectNativeMessage(response)
	return json.Marshal(resp)
}

// projectNativeMessage projects an internal response back to the Anthropic
// Messages shape. It preserves native content blocks (including server_tool_use
// ordered by the original block sequence), exact stop_reason/stop_sequence
// values, and explicit nulls for absent stop metadata.
func projectNativeMessage(response *model.InternalLLMResponse) *Message {
	resp := &Message{
		ID:    "",
		Type:  "message",
		Role:  "assistant",
		Model: "",
	}
	if response == nil {
		return resp
	}
	resp.ID = response.ID
	resp.Model = response.Model

	if len(response.AnthropicNativeBlocks) > 0 {
		blocks := make([]MessageContentBlock, 0, len(response.AnthropicNativeBlocks))
		for _, raw := range response.AnthropicNativeBlocks {
			var block MessageContentBlock
			if err := json.Unmarshal(raw, &block); err == nil && strings.TrimSpace(block.Type) != "" {
				blocks = append(blocks, block)
			}
		}
		resp.Content = blocks
	}

	if len(response.Choices) > 0 {
		choice := response.Choices[0]

		var message *model.Message
		if choice.Message != nil {
			message = choice.Message
		} else if choice.Delta != nil {
			message = choice.Delta
		}

		if message != nil && len(response.AnthropicNativeBlocks) == 0 {
			var contentBlocks []MessageContentBlock

			// Handle reasoning content (thinking) first if present.
			contentBlocks = appendThinkingBlock(contentBlocks, message)

			// Handle regular content
			if message.Content.Content != nil && *message.Content.Content != "" {
				contentBlocks = append(contentBlocks, MessageContentBlock{
					Type: "text",
					Text: message.Content.Content,
				})
			} else if len(message.Content.MultipleContent) > 0 {
				for _, part := range message.Content.MultipleContent {
					switch part.Type {
					case "text":
						if part.Text != nil {
							contentBlocks = append(contentBlocks, MessageContentBlock{
								Type: "text",
								Text: part.Text,
							})
						}
					case "image_url":
						if part.ImageURL != nil && part.ImageURL.URL != "" {
							// Convert OpenAI image format to Anthropic format
							url := part.ImageURL.URL
							if parsed := xurl.ParseDataURL(url); parsed != nil {
								contentBlocks = append(contentBlocks, MessageContentBlock{
									Type: "image",
									Source: &ImageSource{
										Type:      "base64",
										MediaType: parsed.MediaType,
										Data:      parsed.Data,
									},
								})
							} else {
								contentBlocks = append(contentBlocks, MessageContentBlock{
									Type: "image",
									Source: &ImageSource{
										Type: "url",
										URL:  part.ImageURL.URL,
									},
								})
							}
						}
					}
				}
			}

			// Handle tool calls
			if len(message.ToolCalls) > 0 {
				for _, toolCall := range message.ToolCalls {
					var input json.RawMessage
					if toolCall.Function.Arguments != "" {
						// Attempt to use the provided arguments; repair if invalid, fallback to {}
						if json.Valid([]byte(toolCall.Function.Arguments)) {
							input = json.RawMessage(toolCall.Function.Arguments)
						} else {
							input = json.RawMessage("{}")
						}
					} else {
						input = json.RawMessage("{}")
					}

					blockType := "tool_use"
					if toolCall.ServerToolUse {
						blockType = "server_tool_use"
					}
					contentBlocks = append(contentBlocks, MessageContentBlock{
						Type:  blockType,
						ID:    toolCall.ID,
						Name:  &toolCall.Function.Name,
						Input: input,
					})
				}
			}

			resp.Content = contentBlocks
		}

		// Preserve native stop metadata first; only fall back to the chat-shaped
		// finish_reason mapping when the upstream did not provide it.
		if response.AnthropicStopReasonPresent || response.AnthropicStopReason != nil {
			if response.AnthropicStopReason != nil {
				v := *response.AnthropicStopReason
				resp.StopReason = &v
			}
		} else if choice.FinishReason != nil {
			switch *choice.FinishReason {
			case "stop":
				stopReason := "end_turn"
				resp.StopReason = &stopReason
			case "length":
				stopReason := "max_tokens"
				resp.StopReason = &stopReason
			case "tool_calls":
				stopReason := "tool_use"
				resp.StopReason = &stopReason
			case "content_filter":
				stopReason := "refusal"
				resp.StopReason = &stopReason
			default:
				resp.StopReason = choice.FinishReason
			}
		}
	} else if response.AnthropicStopReasonPresent || response.AnthropicStopReason != nil {
		if response.AnthropicStopReason != nil {
			v := *response.AnthropicStopReason
			resp.StopReason = &v
		}
	}

	if response.AnthropicStopSequencePresent || response.AnthropicStopSequence != nil {
		if response.AnthropicStopSequence != nil {
			v := *response.AnthropicStopSequence
			resp.StopSequence = &v
		}
	}

	// Convert usage
	if response.Usage != nil {
		resp.Usage = convertAnthropicClientUsage(response.Usage)
	}
	return resp
}

// anthropicRedactedThinkingMagicSignature is the sentinel Anthropic accepts on a
// thinking block whose text is present but whose signature was lost. It is the
// pre-existing fallback for unsigned thinking text; a foreign signature is never
// replaced by it (see appendThinkingBlock).
const anthropicRedactedThinkingMagicSignature = "ANTHROPIC_MAGIC_STRING_TRIGGER_REDACTED_THINKING_46C9A13E193C177646C7398A98432ECCCE4C1253D5E2D82641AC0E52CC2876CB"

// appendThinkingBlock appends the thinking block represented by message.
//
// A redacted-marked signature is decoded back into redacted_thinking data so the
// opaque payload survives the internal model round-trip; the marker itself is never
// emitted as a Claude thinking.signature. A signature-only thinking block
// (display:"omitted" returns thinking:"" plus a signature) is preserved with an
// explicit empty thinking field. Gemini/OpenAI-tagged signatures are another
// provider's ciphertext: they are stripped together with their reasoning text
// instead of being disguised as Claude. A bare signature is Claude's own echo and
// is preserved.
func appendThinkingBlock(blocks []MessageContentBlock, message *model.Message) []MessageContentBlock {
	if message == nil {
		return blocks
	}
	if model.IsRedactedThinkingSignature(message.ReasoningSignature) {
		data, _ := model.DecodeRedactedThinkingSignature(*message.ReasoningSignature)
		if data != "" {
			blocks = append(blocks, MessageContentBlock{Type: "redacted_thinking", Data: data})
		}
		return blocks
	}
	if model.HasProviderReasoningTag(message.ReasoningSignature) {
		return blocks
	}

	hasText := message.ReasoningContent != nil && *message.ReasoningContent != ""
	hasSignature := message.ReasoningSignature != nil && *message.ReasoningSignature != ""
	if !hasText && !hasSignature {
		return blocks
	}

	thinkingBlock := MessageContentBlock{Type: "thinking"}
	if message.ReasoningContent != nil {
		thinkingBlock.Thinking = message.ReasoningContent
	} else {
		thinkingBlock.Thinking = lo.ToPtr("")
	}
	if hasSignature {
		thinkingBlock.Signature = message.ReasoningSignature
	} else {
		thinkingBlock.Signature = lo.ToPtr(anthropicRedactedThinkingMagicSignature)
	}
	return append(blocks, thinkingBlock)
}

func (i *MessagesInbound) finalizeMessageEvents(usage *model.Usage) ([][]byte, error) {
	msgDeltaEvent := StreamEvent{
		Type: "message_delta",
		Delta: &StreamDelta{
			IsMessageDelta: true,
			StopReason:     i.stopReason,
			StopSequence:   i.stopSequence,
		},
	}
	if usage != nil {
		msgDeltaEvent.Usage = i.convertUsage(usage)
	}

	data, err := json.Marshal(msgDeltaEvent)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal message_delta event: %w", err)
	}
	events := [][]byte{formatSSEEvent("message_delta", data)}

	msgStopEvent := StreamEvent{
		Type: "message_stop",
	}
	data, err = json.Marshal(msgStopEvent)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal message_stop event: %w", err)
	}
	events = append(events, formatSSEEvent("message_stop", data))

	i.messageStopped = true
	return events, nil
}

func joinSSEEvents(events [][]byte) []byte {
	result := make([]byte, 0)
	for idx, event := range events {
		if idx > 0 {
			result = append(result, '\n')
		}
		result = append(result, event...)
	}
	return result
}

func (i *MessagesInbound) convertUsage(usage *model.Usage) *Usage {
	return convertAnthropicClientUsage(usage)
}

func convertAnthropicClientUsage(usage *model.Usage) *Usage {
	if usage == nil {
		return nil
	}
	anthropicUsage := &Usage{
		InputTokens:                     usage.PromptTokens,
		OutputTokens:                    usage.CompletionTokens,
		CacheCreationInputTokens:        usage.CacheCreationInputTokens,
		CacheCreation5mInputTokens:      usage.CacheCreation5mInputTokens,
		CacheCreation1hInputTokens:      usage.CacheCreation1hInputTokens,
		InputTokensPresent:              true,
		OutputTokensPresent:             true,
		CacheCreationInputTokensPresent: true,
		OutputZeroReported:              usage.CompletionTokensReported,
	}
	if usage.CacheCreation5mInputTokens != 0 || usage.CacheCreation1hInputTokens != 0 {
		anthropicUsage.CacheCreation = &CacheCreationUsage{
			Ephemeral5mInputTokens: usage.CacheCreation5mInputTokens,
			Ephemeral1hInputTokens: usage.CacheCreation1hInputTokens,
		}
		anthropicUsage.CacheCreation5mPresent = true
		anthropicUsage.CacheCreation1hPresent = true
	}
	if usage.PromptTokensDetails != nil {
		anthropicUsage.CacheReadInputTokens = usage.PromptTokensDetails.CachedTokens
		anthropicUsage.CacheReadInputTokensPresent = true
	}
	if !usage.AnthropicUsage && !usage.SeparateCacheInputTokens {
		anthropicUsage.InputTokens -= anthropicUsage.CacheReadInputTokens + anthropicUsage.CacheCreationInputTokens
		if anthropicUsage.InputTokens < 0 {
			anthropicUsage.InputTokens = 0
		}
	}
	return anthropicUsage
}

// GetInternalResponse returns the complete internal response for logging, statistics, etc.
// For streaming: aggregates all stored stream chunks into a complete response
// For non-streaming: returns the stored response
func (i *MessagesInbound) GetInternalResponse(ctx context.Context) (*model.InternalLLMResponse, error) {
	// Return stored response for non-stream scenario
	if i.storedResponse != nil {
		return i.storedResponse, nil
	}

	// Aggregate stream chunks for stream scenario
	if len(i.streamChunks) == 0 {
		return nil, nil
	}

	// Use the first chunk as the base
	firstChunk := i.streamChunks[0]
	result := &model.InternalLLMResponse{
		ID:                firstChunk.ID,
		Object:            "chat.completion",
		Created:           firstChunk.Created,
		Model:             firstChunk.Model,
		SystemFingerprint: firstChunk.SystemFingerprint,
		ServiceTier:       firstChunk.ServiceTier,
	}

	// Aggregate choices by index
	choicesMap := make(map[int]*model.Choice)

	// Streamed text is buffered per choice index instead of grown with `*p += frag`:
	// that re-allocates and copies the whole accumulated prefix on every chunk, so a
	// long response costs O(total²). Materialized once after the loop below.
	contentBuf := make(map[int]*strings.Builder)
	reasoningBuf := make(map[int]*strings.Builder)
	// Tool-call argument fragments, buffered as choice index -> tool call index.
	toolArgsBuf := make(map[int]map[int]*strings.Builder)

	for _, chunk := range i.streamChunks {
		// Update ID and Model if they appear in later chunks
		if chunk.ID != "" {
			result.ID = chunk.ID
		}
		if chunk.Model != "" {
			result.Model = chunk.Model
		}

		// Capture usage from the last chunk that has it
		if chunk.Usage != nil {
			result.Usage = chunk.Usage
		}
		if chunk.AnthropicStopReasonPresent || chunk.AnthropicStopReason != nil {
			result.AnthropicStopReasonPresent = chunk.AnthropicStopReasonPresent || result.AnthropicStopReasonPresent
			if chunk.AnthropicStopReason != nil {
				v := *chunk.AnthropicStopReason
				result.AnthropicStopReason = &v
			} else {
				result.AnthropicStopReason = nil
			}
		}
		if chunk.AnthropicStopSequencePresent || chunk.AnthropicStopSequence != nil {
			result.AnthropicStopSequencePresent = chunk.AnthropicStopSequencePresent || result.AnthropicStopSequencePresent
			if chunk.AnthropicStopSequence != nil {
				v := *chunk.AnthropicStopSequence
				result.AnthropicStopSequence = &v
			} else {
				result.AnthropicStopSequence = nil
			}
		}

		for _, choice := range chunk.Choices {
			existingChoice, exists := choicesMap[choice.Index]
			if !exists {
				existingChoice = &model.Choice{
					Index:   choice.Index,
					Message: &model.Message{},
				}
				choicesMap[choice.Index] = existingChoice
			}

			// Aggregate delta content into message
			if choice.Delta != nil {
				delta := choice.Delta

				// Set role if present
				if delta.Role != "" {
					existingChoice.Message.Role = delta.Role
				}

				// Append content
				if delta.Content.Content != nil {
					streamTextBuffer(contentBuf, choice.Index).WriteString(*delta.Content.Content)
				}

				// Append reasoning content
				if delta.ReasoningContent != nil {
					streamTextBuffer(reasoningBuf, choice.Index).WriteString(*delta.ReasoningContent)
				}

				// Preserve reasoning signature. Unlike reasoning content, the
				// signature arrives as a complete value (Anthropic emits it via a
				// single signature_delta, mapped to ReasoningSignature by the
				// outbound transformer) rather than as incremental fragments, so we
				// keep the last non-empty value instead of appending. Without this
				// the aggregated thinking block loses its signature and gets
				// rejected when sent back to Anthropic on the next turn.
				if delta.ReasoningSignature != nil && *delta.ReasoningSignature != "" {
					sig := *delta.ReasoningSignature
					existingChoice.Message.ReasoningSignature = &sig
				}

				// Aggregate tool calls. Argument fragments are buffered per tool index
				// and written back after the loop for the same reason as the text
				// above: mergeToolCall's `Arguments += frag` re-copies the whole
				// accumulated payload on every fragment.
				for _, toolCall := range delta.ToolCalls {
					if toolCall.Function.Arguments != "" {
						byToolIndex, ok := toolArgsBuf[choice.Index]
						if !ok {
							byToolIndex = make(map[int]*strings.Builder)
							toolArgsBuf[choice.Index] = byToolIndex
						}
						streamTextBuffer(byToolIndex, toolCall.Index).WriteString(toolCall.Function.Arguments)
						toolCall.Function.Arguments = ""
					}
					existingChoice.Message.ToolCalls = mergeToolCall(existingChoice.Message.ToolCalls, toolCall)
				}

				// Set refusal if present
				if delta.Refusal != "" {
					existingChoice.Message.Refusal = delta.Refusal
				}
			}

			// Capture finish reason
			if choice.FinishReason != nil {
				existingChoice.FinishReason = choice.FinishReason
			}

			// Capture logprobs
			if choice.Logprobs != nil {
				if existingChoice.Logprobs == nil {
					existingChoice.Logprobs = &model.LogprobsContent{}
				}
				existingChoice.Logprobs.Content = append(existingChoice.Logprobs.Content, choice.Logprobs.Content...)
			}
		}
	}

	// Materialize the buffered fragments. Only indexes that actually received a
	// fragment are written, so a choice that never carried content/reasoning keeps
	// the nil pointer it had before, and one that carried an empty fragment still
	// gets a non-nil empty value — exactly what the old `new(string)` + `+=` did.
	for idx, choice := range choicesMap {
		if buffer, ok := contentBuf[idx]; ok {
			content := buffer.String()
			choice.Message.Content.Content = &content
		}
		if buffer, ok := reasoningBuf[idx]; ok {
			reasoning := buffer.String()
			choice.Message.ReasoningContent = &reasoning
		}
		for k := range choice.Message.ToolCalls {
			if buffer, ok := toolArgsBuf[idx][choice.Message.ToolCalls[k].Index]; ok {
				choice.Message.ToolCalls[k].Function.Arguments = buffer.String()
			}
		}
	}

	// Convert map to slice, sorted by index
	result.Choices = make([]model.Choice, 0, len(choicesMap))
	for idx := 0; idx < len(choicesMap); idx++ {
		if choice, exists := choicesMap[idx]; exists {
			result.Choices = append(result.Choices, *choice)
		}
	}

	// Clear stored chunks after aggregation
	i.streamChunks = nil

	return result, nil
}

// streamTextBuffer returns the accumulation buffer for one index, creating it on
// first use. Presence in the map is what marks "this index received a fragment",
// which is how the aggregation keeps the nil-vs-empty distinction the previous
// pointer-append form had.
func streamTextBuffer(buffers map[int]*strings.Builder, index int) *strings.Builder {
	if buffer, ok := buffers[index]; ok {
		return buffer
	}
	buffer := &strings.Builder{}
	buffers[index] = buffer
	return buffer
}

// mergeToolCall merges a tool call delta into the existing tool calls slice
func mergeToolCall(toolCalls []model.ToolCall, delta model.ToolCall) []model.ToolCall {
	// Find existing tool call by index
	for i, tc := range toolCalls {
		if tc.Index == delta.Index {
			// Merge the delta into existing tool call
			if delta.ID != "" {
				toolCalls[i].ID = delta.ID
			}
			if delta.Type != "" {
				toolCalls[i].Type = delta.Type
			}
			if delta.Function.Name != "" && toolCalls[i].Function.Name == "" {
				// Tool call name is atomic, never a streamed fragment. Take the
				// first non-empty value; never concatenate (some upstream shapes
				// repeat the full name on every chunk, which would duplicate it).
				toolCalls[i].Function.Name = delta.Function.Name
			}
			if delta.Function.Arguments != "" {
				toolCalls[i].Function.Arguments += delta.Function.Arguments
			}
			return toolCalls
		}
	}

	// New tool call, add it
	return append(toolCalls, delta)
}

// formatSSEEvent 格式化为完整的 SSE 事件格式
func formatSSEEvent(eventType string, data []byte) []byte {
	return []byte(fmt.Sprintf("event:%s\ndata:%s\n\n", eventType, string(data)))
}
