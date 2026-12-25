package anthropic

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/samber/lo"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func (i *MessagesInbound) closeOpenContentBlock(events *[][]byte) error {
	if !i.hasTextContentStarted && !i.hasThinkingContentStarted && !i.hasToolContentStarted {
		return nil
	}
	i.hasTextContentStarted = false
	i.hasThinkingContentStarted = false
	i.hasToolContentStarted = false
	stopEvent := StreamEvent{
		Type:  "content_block_stop",
		Index: &i.contentIndex,
	}
	data, err := json.Marshal(stopEvent)
	if err != nil {
		return fmt.Errorf("failed to marshal content_block_stop event: %w", err)
	}
	*events = append(*events, formatSSEEvent("content_block_stop", data))
	return nil
}

func (i *MessagesInbound) TransformStream(ctx context.Context, stream *model.InternalLLMResponse) ([]byte, error) {
	// Handle [DONE] marker
	if stream.Object == "[DONE]" {
		if i.hasFinished && !i.messageStopped {
			events, err := i.finalizeMessageEvents(nil)
			if err != nil {
				return nil, err
			}
			return joinSSEEvents(events), nil
		}
		// Abnormal end: the message envelope was opened and content streamed, but the
		// upstream never delivered a finish_reason (a weak model running away to
		// max_tokens, or a truncated/cut upstream stream). Without a terminal here the
		// anthropic stream is left open (dangling content_block, no message_delta /
		// message_stop) and strict clients (Claude Code) reject the turn as truncated.
		// Mirror the finish path: close the open content block, synthesize a stop_reason,
		// then emit message_delta + message_stop. Only this abnormal case is affected;
		// the clean paths above/return-nil below are byte-for-byte unchanged.
		if i.hasStarted && !i.messageStopped {
			var events [][]byte
			if i.hasTextContentStarted || i.hasThinkingContentStarted || i.hasToolContentStarted {
				i.hasTextContentStarted = false
				i.hasThinkingContentStarted = false
				i.hasToolContentStarted = false
				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &i.contentIndex,
				}
				data, err := json.Marshal(stopEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_stop event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_stop", data))
			}
			if i.stopReason == nil {
				stopReason := "max_tokens"
				i.stopReason = &stopReason
			}
			finalEvents, err := i.finalizeMessageEvents(nil)
			if err != nil {
				return nil, err
			}
			events = append(events, finalEvents...)
			return joinSSEEvents(events), nil
		}
		return nil, nil
	}

	// Store the chunk for aggregation
	i.streamChunks = append(i.streamChunks, stream)

	var events [][]byte

	// Initialize message ID and model from first chunk
	if i.messageID == "" && stream.ID != "" {
		i.messageID = stream.ID
	}
	if i.modelName == "" && stream.Model != "" {
		i.modelName = stream.Model
	}

	// Generate message_start event if this is the first chunk
	if !i.hasStarted {
		i.hasStarted = true

		usage := &Usage{
			InputTokens:  i.inputToken,
			OutputTokens: 1,
		}
		if stream.Usage != nil {
			usage = i.convertUsage(stream.Usage)
		}

		startEvent := StreamEvent{
			Type: "message_start",
			Message: &StreamMessage{
				ID:      i.messageID,
				Type:    "message",
				Role:    "assistant",
				Model:   i.modelName,
				Content: []MessageContentBlock{},
				Usage:   usage,
			},
		}

		data, err := json.Marshal(startEvent)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal message_start event: %w", err)
		}
		events = append(events, formatSSEEvent("message_start", data))
	}

	// Process the current chunk
	if len(stream.Choices) > 0 {
		choice := stream.Choices[0]

		// Handle reasoning content (thinking) delta.
		// Use GetReasoningContent so upstreams that emit the `reasoning` field
		// (OpenRouter/Ollama ...) instead of `reasoning_content` are not dropped.
		var reasoningDelta string
		if choice.Delta != nil {
			reasoningDelta = choice.Delta.GetReasoningContent()
		}
		if reasoningDelta != "" {
			// If the tool content has started before the thinking content, we need to stop it
			if i.hasToolContentStarted {
				i.hasToolContentStarted = false

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &i.contentIndex,
				}
				data, err := json.Marshal(stopEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_stop event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_stop", data))

				i.contentIndex++
			}

			// Generate content_block_start if this is the first thinking content
			if !i.hasThinkingContentStarted {
				i.hasThinkingContentStarted = true

				startEvent := StreamEvent{
					Type:  "content_block_start",
					Index: &i.contentIndex,
					ContentBlock: &MessageContentBlock{
						Type:      "thinking",
						Thinking:  lo.ToPtr(""),
						Signature: lo.ToPtr(""),
					},
				}
				data, err := json.Marshal(startEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_start event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_start", data))
			}

			// Generate content_block_delta for thinking
			deltaEvent := StreamEvent{
				Type:  "content_block_delta",
				Index: &i.contentIndex,
				Delta: &StreamDelta{
					Type:     lo.ToPtr("thinking_delta"),
					Thinking: lo.ToPtr(reasoningDelta),
				},
			}
			data, err := json.Marshal(deltaEvent)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal content_block_delta event: %w", err)
			}
			events = append(events, formatSSEEvent("content_block_delta", data))
		}

		// Add signature delta if signature is available
		if choice.Delta != nil && choice.Delta.ReasoningSignature != nil && *choice.Delta.ReasoningSignature != "" {
			// A signature can arrive with no reasoning text (the upstream emits a
			// signature_delta without any thinking_delta). The thinking block is
			// normally opened by the reasoning-delta path above, which never runs in
			// that case, so open it here first: otherwise this delta (and the terminal
			// content_block_stop) would target a block that was never started, and
			// strict clients (the Anthropic SDK indexes the content-block list by
			// index) reject the stream. Opening the block also keeps the signature
			// instead of dropping it.
			if !i.hasThinkingContentStarted {
				i.hasThinkingContentStarted = true

				startEvent := StreamEvent{
					Type:  "content_block_start",
					Index: &i.contentIndex,
					ContentBlock: &MessageContentBlock{
						Type:      "thinking",
						Thinking:  lo.ToPtr(""),
						Signature: lo.ToPtr(""),
					},
				}
				data, err := json.Marshal(startEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_start event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_start", data))
			}

			sigEvent := StreamEvent{
				Type:  "content_block_delta",
				Index: &i.contentIndex,
				Delta: &StreamDelta{
					Type:      lo.ToPtr("signature_delta"),
					Signature: choice.Delta.ReasoningSignature,
				},
			}
			data, err := json.Marshal(sigEvent)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal signature_delta event: %w", err)
			}
			events = append(events, formatSSEEvent("content_block_delta", data))
		}

		// Handle content delta
		if choice.Delta != nil && choice.Delta.Content.Content != nil && *choice.Delta.Content.Content != "" {
			// If the thinking content has started before the text content, we need to stop it
			if i.hasThinkingContentStarted {
				i.hasThinkingContentStarted = false

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &i.contentIndex,
				}
				data, err := json.Marshal(stopEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_stop event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_stop", data))

				i.contentIndex++
			}

			// If the tool content has started before the content block, we need to stop it
			if i.hasToolContentStarted {
				i.hasToolContentStarted = false

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &i.contentIndex,
				}
				data, err := json.Marshal(stopEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_stop event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_stop", data))

				i.contentIndex++
			}

			// Generate content_block_start if this is the first content
			if !i.hasTextContentStarted {
				i.hasTextContentStarted = true

				startEvent := StreamEvent{
					Type:  "content_block_start",
					Index: &i.contentIndex,
					ContentBlock: &MessageContentBlock{
						Type: "text",
						Text: lo.ToPtr(""),
					},
				}
				data, err := json.Marshal(startEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_start event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_start", data))
			}

			// Generate content_block_delta
			deltaEvent := StreamEvent{
				Type:  "content_block_delta",
				Index: &i.contentIndex,
				Delta: &StreamDelta{
					Type: lo.ToPtr("text_delta"),
					Text: choice.Delta.Content.Content,
				},
			}
			data, err := json.Marshal(deltaEvent)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal content_block_delta event: %w", err)
			}
			events = append(events, formatSSEEvent("content_block_delta", data))
		}

		// Handle tool calls
		if choice.Delta != nil && len(choice.Delta.ToolCalls) > 0 {
			// If the thinking content has started before the tool content, we need to stop it
			if i.hasThinkingContentStarted {
				i.hasThinkingContentStarted = false

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &i.contentIndex,
				}
				data, err := json.Marshal(stopEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_stop event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_stop", data))

				i.contentIndex++
			}

			// If the text content has started before the tool content, we need to stop it
			if i.hasTextContentStarted {
				i.hasTextContentStarted = false

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &i.contentIndex,
				}
				data, err := json.Marshal(stopEvent)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal content_block_stop event: %w", err)
				}
				events = append(events, formatSSEEvent("content_block_stop", data))

				i.contentIndex++
			}

			// Initialize tool call index tracking if needed
			if i.toolCallIndices == nil {
				i.toolCallIndices = make(map[int]bool)
			}
			if i.toolCallBlockIndex == nil {
				i.toolCallBlockIndex = make(map[int]int64)
			}

			for _, deltaToolCall := range choice.Delta.ToolCalls {
				toolCallIndex := deltaToolCall.Index

				// Initialize tool call if it doesn't exist
				if !i.toolCallIndices[toolCallIndex] {
					// Start a new tool use block; close the previous tool block only if one is
					// actually open (guard avoids a spurious content_block_stop when the first
					// tool fragment carries a non-zero index).
					if toolCallIndex > 0 && i.hasToolContentStarted {
						stopEvent := StreamEvent{
							Type:  "content_block_stop",
							Index: &i.contentIndex,
						}
						data, err := json.Marshal(stopEvent)
						if err != nil {
							return nil, fmt.Errorf("failed to marshal content_block_stop event: %w", err)
						}
						events = append(events, formatSSEEvent("content_block_stop", data))

						i.contentIndex++
					}

					i.toolCallIndices[toolCallIndex] = true
					i.hasToolContentStarted = true
					// Remember which Anthropic block index this tool_call index owns, so its
					// later argument deltas (which may interleave with other indices) go here.
					i.toolCallBlockIndex[toolCallIndex] = i.contentIndex
					blockType := "tool_use"
					if deltaToolCall.ServerToolUse {
						blockType = "server_tool_use"
					}

					startEvent := StreamEvent{
						Type:  "content_block_start",
						Index: &i.contentIndex,
						ContentBlock: &MessageContentBlock{
							Type:  blockType,
							ID:    deltaToolCall.ID,
							Name:  &deltaToolCall.Function.Name,
							Input: json.RawMessage("{}"),
						},
					}
					data, err := json.Marshal(startEvent)
					if err != nil {
						return nil, fmt.Errorf("failed to marshal content_block_start event: %w", err)
					}
					events = append(events, formatSSEEvent("content_block_start", data))

					// If the tool call has arguments, we need to generate a content_block_delta
					if deltaToolCall.Function.Arguments != "" {
						deltaEvent := StreamEvent{
							Type:  "content_block_delta",
							Index: &i.contentIndex,
							Delta: &StreamDelta{
								Type:        lo.ToPtr("input_json_delta"),
								PartialJSON: &deltaToolCall.Function.Arguments,
							},
						}
						data, err := json.Marshal(deltaEvent)
						if err != nil {
							return nil, fmt.Errorf("failed to marshal content_block_delta event: %w", err)
						}
						events = append(events, formatSSEEvent("content_block_delta", data))
					}
				} else {
					// Generate content_block_delta for input_json_delta, routed to the block this
					// tool_call index owns (not the latest) so interleaved args don't cross-contaminate.
					blockIdx := i.toolCallBlockIndex[toolCallIndex]
					deltaEvent := StreamEvent{
						Type:  "content_block_delta",
						Index: &blockIdx,
						Delta: &StreamDelta{
							Type:        lo.ToPtr("input_json_delta"),
							PartialJSON: &deltaToolCall.Function.Arguments,
						},
					}
					data, err := json.Marshal(deltaEvent)
					if err != nil {
						return nil, fmt.Errorf("failed to marshal content_block_delta event: %w", err)
					}
					events = append(events, formatSSEEvent("content_block_delta", data))
				}
			}
		}

		// Handle finish reason
		if choice.FinishReason != nil && !i.hasFinished {
			i.hasFinished = true

			// Only close a content block that was actually opened. When the reply
			// carried no content/thinking/tool block at all (e.g. an empty answer),
			// emitting content_block_stop here would be an orphan stop with no matching
			// content_block_start, which strict clients reject. Every path that opens a
			// block sets one of these flags before the block is open.
			if err := i.closeOpenContentBlock(&events); err != nil {
				return nil, err
			}

			if stream.AnthropicStopReasonPresent || stream.AnthropicStopReason != nil {
				if stream.AnthropicStopReason != nil {
					stopReason := *stream.AnthropicStopReason
					i.stopReason = &stopReason
				} else {
					i.stopReason = nil
				}
			} else {
				// Convert finish reason to Anthropic format
				var stopReason string
				switch *choice.FinishReason {
				case "stop":
					stopReason = "end_turn"
				case "length":
					stopReason = "max_tokens"
				case "tool_calls":
					stopReason = "tool_use"
				case "content_filter":
					stopReason = "refusal"
				default:
					stopReason = "end_turn"
				}
				i.stopReason = &stopReason
			}
			if stream.AnthropicStopSequencePresent || stream.AnthropicStopSequence != nil {
				if stream.AnthropicStopSequence != nil {
					stopSequence := *stream.AnthropicStopSequence
					i.stopSequence = &stopSequence
				} else {
					i.stopSequence = nil
				}
			}
		}
	}

	// Handle the real upstream message_stop. It is the only terminal that
	// finalizes the client message; a missing stop_reason must still emit
	// message_delta with explicit null stop fields and then message_stop.
	if stream.AnthropicMessageStop && !i.messageStopped {
		if !i.hasFinished {
			i.hasFinished = true
			if err := i.closeOpenContentBlock(&events); err != nil {
				return nil, err
			}
		}
		finalEvents, err := i.finalizeMessageEvents(stream.Usage)
		if err != nil {
			return nil, err
		}
		events = append(events, finalEvents...)
	} else if stream.Usage != nil && i.hasFinished && !i.messageStopped {
		// Handle usage chunk after finish_reason
		finalEvents, err := i.finalizeMessageEvents(stream.Usage)
		if err != nil {
			return nil, err
		}
		events = append(events, finalEvents...)
	}

	if len(events) == 0 {
		return nil, nil
	}

	return joinSSEEvents(events), nil
}
