package authropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// messagesBlockState binds an upstream content block to its original block
// index/type/id. Stream argument deltas are routed through this mapping instead
// of the most recently started block, so A(client tool) -> B(server tool) -> C
// (client tool) cannot cross-contaminate arguments. server_tool_use stays
// marked as a server block and is never turned into a client tool_use task.
type messagesBlockState struct {
	blockType  string
	id         string
	name       string
	toolIndex  int
	isTool     bool
	serverTool bool
}

func (o *MessageOutbound) observeMessagesBlock(event *anthropicModel.StreamEvent) *messagesBlockState {
	if event == nil || event.ContentBlock == nil {
		return nil
	}
	if o.blocks == nil {
		o.blocks = make(map[int64]*messagesBlockState)
	}
	idx := int64(0)
	if event.Index != nil {
		idx = *event.Index
	}
	block := event.ContentBlock
	state := &messagesBlockState{
		blockType: block.Type,
		id:        block.ID,
		name:      lo.FromPtr(block.Name),
		toolIndex: -1,
	}
	switch block.Type {
	case "tool_use", "server_tool_use":
		o.toolIndex++
		state.toolIndex = o.toolIndex
		state.isTool = true
		state.serverTool = block.Type == "server_tool_use"
		toolCall := model.ToolCall{
			Index:         o.toolIndex,
			ID:            block.ID,
			Type:          "function",
			ServerToolUse: state.serverTool,
			Function: model.FunctionCall{
				Name:      state.name,
				Arguments: "",
			},
		}
		o.toolCalls[o.toolIndex] = &toolCall
	}
	o.blocks[idx] = state
	return state
}

func (o *MessageOutbound) blockState(index *int64) *messagesBlockState {
	if o.blocks == nil {
		return nil
	}
	idx := int64(0)
	if index != nil {
		idx = *index
	}
	return o.blocks[idx]
}

func (o *MessageOutbound) TransformStream(ctx context.Context, eventData []byte) (*model.InternalLLMResponse, error) {
	eventData = bytes.TrimSpace(eventData)
	if len(eventData) == 0 {
		return nil, nil
	}

	// Handle [DONE] marker
	if bytes.HasPrefix(eventData, []byte("[DONE]")) {
		return &model.InternalLLMResponse{
			Object: "[DONE]",
		}, nil
	}

	// Initialize state if needed
	if !o.initialized {
		o.toolCalls = make(map[int]*model.ToolCall)
		o.blocks = make(map[int64]*messagesBlockState)
		o.toolIndex = -1
		o.initialized = true
	}

	// Parse the streaming event
	var streamEvent anthropicModel.StreamEvent
	if err := json.Unmarshal(eventData, &streamEvent); err != nil {
		return nil, fmt.Errorf("failed to unmarshal stream event: %w", err)
	}

	resp := &model.InternalLLMResponse{
		ID:      o.streamID,
		Model:   o.streamModel,
		Object:  "chat.completion.chunk",
		Created: 0,
	}

	switch streamEvent.Type {
	case "error":
		if streamEvent.Error != nil {
			return nil, fmt.Errorf("anthropic stream error: %s: %s", streamEvent.Error.Type, streamEvent.Error.Message)
		}
		return nil, fmt.Errorf("anthropic stream error")

	case "message_start":
		if streamEvent.Message != nil {
			o.streamID = streamEvent.Message.ID
			o.streamModel = streamEvent.Message.Model
			resp.ID = o.streamID
			resp.Model = o.streamModel

			if streamEvent.Message.Usage != nil {
				o.streamRawUsage = anthropicModel.MergeMessagesUsage(nil, streamEvent.Message.Usage)
				o.streamUsage = convertAnthropicUsage(o.streamRawUsage)
				o.streamUsage.AnthropicOpeningOutput = streamEvent.Message.Usage.OutputTokensPresent
				resp.Usage = o.streamUsage
			}
		}

		resp.Choices = []model.Choice{
			{
				Index: 0,
				Delta: &model.Message{
					Role: "assistant",
				},
			},
		}

	case "content_block_start":
		if streamEvent.ContentBlock != nil {
			switch streamEvent.ContentBlock.Type {
			case "tool_use", "server_tool_use":
				state := o.observeMessagesBlock(&streamEvent)
				if state == nil || !state.isTool {
					return nil, nil
				}
				toolCall := *o.toolCalls[state.toolIndex]
				if raw := strings.TrimSpace(string(streamEvent.ContentBlock.Input)); raw != "" && raw != "null" && raw != "{}" {
					toolCall.Function.Arguments = raw
					o.toolCalls[state.toolIndex].Function.Arguments = raw
				}
				resp.Choices = []model.Choice{
					{
						Index: 0,
						Delta: &model.Message{
							Role:      "assistant",
							ToolCalls: []model.ToolCall{toolCall},
						},
					},
				}
			case "redacted_thinking":
				// A redacted_thinking block carries its opaque payload inline on the
				// start event (no deltas follow). Surface it into the internal model
				// via ReasoningSignature with the redacted marker — instead of
				// dropping it — so the payload can be replayed on the next turn.
				o.observeMessagesBlock(&streamEvent)
				if data := strings.TrimSpace(streamEvent.ContentBlock.Data); data != "" {
					resp.Choices = []model.Choice{
						{
							Index: 0,
							Delta: &model.Message{
								Role:               "assistant",
								ReasoningSignature: lo.ToPtr(model.EncodeRedactedThinkingSignature(data)),
							},
						},
					}
				} else {
					return nil, nil
				}
			case "text", "thinking":
				o.observeMessagesBlock(&streamEvent)
				// These are handled in content_block_delta
				return nil, nil
			default:
				o.observeMessagesBlock(&streamEvent)
				return nil, nil
			}
		}

	case "content_block_delta":
		if streamEvent.Delta != nil && streamEvent.Delta.Type != nil {
			choice := model.Choice{
				Index: 0,
				Delta: &model.Message{
					Role: "assistant",
				},
			}

			switch *streamEvent.Delta.Type {
			case "text_delta":
				if streamEvent.Delta.Text != nil {
					choice.Delta.Content = model.MessageContent{
						Content: streamEvent.Delta.Text,
					}
				}
			case "input_json_delta":
				state := o.blockState(streamEvent.Index)
				if streamEvent.Delta.PartialJSON != nil && state != nil && state.isTool {
					choice.Delta.ToolCalls = []model.ToolCall{
						{
							Index:         state.toolIndex,
							ID:            state.id,
							Type:          "function",
							ServerToolUse: state.serverTool,
							Function: model.FunctionCall{
								Arguments: *streamEvent.Delta.PartialJSON,
							},
						},
					}
				} else {
					return nil, nil
				}
			case "thinking_delta":
				if streamEvent.Delta.Thinking != nil {
					choice.Delta.ReasoningContent = streamEvent.Delta.Thinking
				}
			case "signature_delta":
				if streamEvent.Delta.Signature != nil {
					choice.Delta.ReasoningSignature = streamEvent.Delta.Signature
				}
			default:
				return nil, nil
			}

			resp.Choices = []model.Choice{choice}
		}

	case "message_delta":
		if streamEvent.Usage != nil {
			// message_delta usage is cumulative; merge by field presence so an
			// explicit 0 overwrites prev, an omitted cache field inherits prev,
			// and the nested cache_creation split never adds to the flat total.
			if o.streamRawUsage == nil {
				o.streamRawUsage = anthropicModel.MergeMessagesUsage(nil, streamEvent.Usage)
			} else {
				o.streamRawUsage = anthropicModel.MergeMessagesUsage(o.streamRawUsage, streamEvent.Usage)
			}
			opening := o.streamUsage != nil && o.streamUsage.AnthropicOpeningOutput && !streamEvent.Usage.OutputTokensPresent
			o.streamUsage = convertAnthropicUsage(o.streamRawUsage)
			o.streamUsage.AnthropicOpeningOutput = opening
			// Expose the latest cumulative snapshot on every usage-bearing chunk,
			// not only at message_stop: a truncated stream must still settle the
			// authoritative cumulative usage rather than the opening 1-token value.
			resp.Usage = o.streamUsage
		}

		if streamEvent.Delta != nil {
			if streamEvent.Delta.StopReason != nil {
				stopReason := *streamEvent.Delta.StopReason
				resp.AnthropicStopReason = &stopReason
				resp.AnthropicStopReasonPresent = true
				finishReason := convertStopReason(streamEvent.Delta.StopReason)
				resp.Choices = []model.Choice{
					{
						Index:        0,
						FinishReason: finishReason,
					},
				}
			}
			if streamEvent.Delta.StopSequence.Present {
				resp.AnthropicStopSequence = streamEvent.Delta.StopSequence.Value
				resp.AnthropicStopSequencePresent = true
			}
		}

	case "message_stop":
		resp.Choices = []model.Choice{}
		resp.AnthropicMessageStop = true
		if o.streamUsage == nil && o.streamRawUsage != nil {
			o.streamUsage = convertAnthropicUsage(o.streamRawUsage)
		}
		if o.streamUsage != nil {
			resp.Usage = o.streamUsage
		}

	case "content_block_stop", "ping":
		return nil, nil

	default:
		return nil, nil
	}

	return resp, nil
}
