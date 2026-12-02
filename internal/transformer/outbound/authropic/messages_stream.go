package authropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	anthropicModel "github.com/zhizhishu/octopus/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/octopus/internal/transformer/model"
)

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

			if streamEvent.Message.Usage != nil &&
				(streamEvent.Message.Usage.InputTokens > 0 ||
					streamEvent.Message.Usage.OutputTokens > 0 ||
					streamEvent.Message.Usage.CacheReadInputTokens > 0 ||
					streamEvent.Message.Usage.CacheCreationInputTokens > 0) {
				o.streamUsage = convertAnthropicUsage(streamEvent.Message.Usage)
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
			case "tool_use":
				o.toolIndex++
				toolCall := model.ToolCall{
					Index: o.toolIndex,
					ID:    streamEvent.ContentBlock.ID,
					Type:  "function",
					Function: model.FunctionCall{
						Name:      lo.FromPtr(streamEvent.ContentBlock.Name),
						Arguments: "",
					},
				}
				o.toolCalls[o.toolIndex] = &toolCall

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
				// These are handled in content_block_delta
				return nil, nil
			default:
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
				if streamEvent.Delta.PartialJSON != nil && o.toolIndex >= 0 {
					choice.Delta.ToolCalls = []model.ToolCall{
						{
							Index: o.toolIndex,
							ID:    o.toolCalls[o.toolIndex].ID,
							Type:  "function",
							Function: model.FunctionCall{
								Arguments: *streamEvent.Delta.PartialJSON,
							},
						},
					}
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
			usage := convertAnthropicUsage(streamEvent.Usage)
			// 🔴 message_delta 的 usage 是**增量**：Anthropic 只在 message_start 里给
			// cache_read_input_tokens / cache_creation_input_tokens，message_delta 一般
			// 只带 output_tokens。旧代码用 convertAnthropicUsage(delta) **重建**整个结构，
			// 只把 PromptTokens 从上一份补回来，于是 cache 相关字段被写成 0，
			// 再由 `o.streamUsage = usage` 覆盖掉 message_start 里那份真值。
			// message_stop 把它当最终 usage 发出去，后果是：
			//   - commit 计费按 cacheRead×BaseCacheReadPrice / cacheWrite×BaseCacheWritePrice
			//     算出来的两个成本项恒为 0（走 Anthropic 渠道的流式请求系统性少收缓存费，
			//     而 Claude Code 默认形态就是流式 + 带 prompt cache）；
			//   - 日志与前端显示 cache_hit=0 / cache_write=0，看着像"根本没命中缓存"；
			//   - 客户端 total_tokens 被重算成 prompt+output，丢掉 cache 部分。
			// 修法：合并而非重建 —— 增量里为 0 的字段保留上一份的值。
			if o.streamUsage != nil {
				usage = mergeAnthropicStreamUsage(o.streamUsage, usage)
			}
			o.streamUsage = usage
		}

		if streamEvent.Delta != nil && streamEvent.Delta.StopReason != nil {
			finishReason := convertStopReason(streamEvent.Delta.StopReason)
			resp.Choices = []model.Choice{
				{
					Index:        0,
					FinishReason: finishReason,
				},
			}
		}

	case "message_stop":
		resp.Choices = []model.Choice{}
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
