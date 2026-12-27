package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/tokenizer"
)

func (i *MessagesInbound) TransformRequest(ctx context.Context, body []byte) (*model.InternalLLMRequest, error) {
	var anthropicReq MessageRequest
	if err := json.Unmarshal(body, &anthropicReq); err != nil {
		return nil, err
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(body, &rawFields)
	if anthropicReq.MaxTokens < 1 {
		anthropicReq.MaxTokens = 1
	}
	chatReq := &model.InternalLLMRequest{
		Model:               anthropicReq.Model,
		MaxTokens:           &anthropicReq.MaxTokens,
		Temperature:         anthropicReq.Temperature,
		TopP:                anthropicReq.TopP,
		TopK:                anthropicReq.TopK,
		Stream:              anthropicReq.Stream,
		Metadata:            map[string]string{},
		RawAPIFormat:        model.APIFormatAnthropicMessage,
		TransformerMetadata: map[string]string{},
	}
	if raw, ok := rawFields["thinking"]; ok && rawJSONPresent(raw) {
		chatReq.AnthropicThinking = append(json.RawMessage(nil), raw...)
	}
	if raw, ok := rawFields["output_config"]; ok && rawJSONPresent(raw) {
		chatReq.AnthropicOutputConfig = append(json.RawMessage(nil), raw...)
	}
	if _, ok := rawFields["tools"]; ok {
		chatReq.AnthropicToolsPresent = true
		chatReq.ToolsPresent = true
	}
	if len(anthropicReq.Extra) > 0 {
		extra := make(map[string]json.RawMessage, len(anthropicReq.Extra))
		for key, value := range anthropicReq.Extra {
			if len(value) > 0 {
				extra[key] = append(json.RawMessage(nil), value...)
			}
		}
		if len(extra) > 0 {
			chatReq.AnthropicExtraTopLevel = extra
		}
	}
	if len(anthropicReq.KeyOrder) > 0 {
		chatReq.AnthropicKeyOrder = append([]string(nil), anthropicReq.KeyOrder...)
	}
	if anthropicReq.ServiceTier != "" {
		chatReq.ServiceTier = &anthropicReq.ServiceTier
	}
	if len(anthropicReq.ContextManagement) > 0 && string(anthropicReq.ContextManagement) != "null" {
		chatReq.AnthropicContextManagement = append(json.RawMessage(nil), anthropicReq.ContextManagement...)
	}
	for _, beta := range anthropicReq.Betas {
		beta = strings.TrimSpace(beta)
		if beta != "" {
			chatReq.TransformOptions.AnthropicBetas = append(chatReq.TransformOptions.AnthropicBetas, beta)
		}
	}
	if anthropicReq.Metadata != nil {
		chatReq.Metadata["user_id"] = anthropicReq.Metadata.UserID
	}
	if strings.TrimSpace(anthropicReq.AnthropicVersion) != "" {
		chatReq.TransformOptions.AnthropicVersion = strings.TrimSpace(anthropicReq.AnthropicVersion)
	}

	// Convert messages
	messages := make([]model.Message, 0, len(anthropicReq.Messages))

	// Add system message if present
	if anthropicReq.System != nil {
		if anthropicReq.System.Prompt != nil {
			systemContent := anthropicReq.System.Prompt
			messages = append(messages, model.Message{
				Role: "system",
				Content: model.MessageContent{
					Content: systemContent,
				},
			})
			i.inputToken += int64(tokenizer.CountTokens(*systemContent, chatReq.Model))
		} else if len(anthropicReq.System.MultiplePrompts) > 0 {
			// Mark that system was originally in array format
			chatReq.TransformerMetadata["anthropic_system_array_format"] = "true"

			for _, prompt := range anthropicReq.System.MultiplePrompts {
				msg := model.Message{
					Role: "system",
					Content: model.MessageContent{
						Content: &prompt.Text,
					},
					CacheControl: convertToLLMCacheControl(prompt.CacheControl),
				}
				i.inputToken += int64(tokenizer.CountTokens(prompt.Text, chatReq.Model))
				messages = append(messages, msg)
			}
		}
	}

	// Convert Anthropic messages to ChatCompletionMessage
	for msgIndex, msg := range anthropicReq.Messages {
		chatMsg := model.Message{
			Role: msg.Role,
		}
		// Preserve a per-message output_config (claude CLI 2.1.28x attaches
		// {"effort":...} to mid-conversation system messages) for the anthropic
		// outbound to re-emit verbatim.
		if len(msg.OutputConfig) > 0 && string(msg.OutputConfig) != "null" {
			chatMsg.AnthropicMessageOutputConfig = append(json.RawMessage(nil), msg.OutputConfig...)
		}

		var (
			hasContent    bool
			hasToolResult bool
			// explicitEmptyArray: 调用方明确发了 content: [] —— 空数组也是它要发的形态, 要原样保留;
			// 与之相对的是"数组非空但块都被消费掉(tool_result)", 那种空壳沿用旧行为丢掉。
			explicitEmptyArray = msg.Content.MultipleContent != nil && len(msg.Content.MultipleContent) == 0
		)

		// Convert content

		if msg.Content.Content != nil {
			chatMsg.Content = model.MessageContent{
				Content: msg.Content.Content,
			}
			hasContent = true
			i.inputToken += int64(tokenizer.CountTokens(*msg.Content.Content, chatReq.Model))
		} else if msg.Content.MultipleContent != nil {
			// 非 nil 即"调用方显式发了块数组", 空数组也走这条 —— 否则 content: [] 这条消息会带着
			// nil 内容活到出站, 被编成 content:null(实测: 直连 [] / 经 oct null)。
			contentParts := make([]model.MessageContentPart, 0, len(msg.Content.MultipleContent))

			var (
				reasoningContent      string
				hasReasoningInContent bool
			)

			var reasoningSignature string

			for _, block := range msg.Content.MultipleContent {
				switch block.Type {
				case "thinking":
					// Keep thinking content in MultipleContent to preserve order
					if block.Thinking != nil && *block.Thinking != "" {
						reasoningContent = *block.Thinking
						hasReasoningInContent = true
						hasContent = true
					}

					if block.Signature != nil && *block.Signature != "" {
						reasoningSignature = *block.Signature
						hasContent = true
					}
				case "redacted_thinking":
					// Preserve the opaque redacted_thinking payload onto the assistant
					// message's ReasoningSignature (marker-encoded) instead of dropping
					// it, so the next turn can replay it as a redacted_thinking block.
					// Anthropic 400s a thinking+tool continuation whose prior
					// redacted_thinking block is not echoed back with its data.
					if data := strings.TrimSpace(block.Data); data != "" {
						reasoningSignature = model.EncodeRedactedThinkingSignature(data)
						hasContent = true
					}
				case "text":
					text := block.Text
					if text == nil {
						text = lo.ToPtr("")
					}
					contentParts = append(contentParts, model.MessageContentPart{
						Type:         "text",
						Text:         text,
						CacheControl: convertToLLMCacheControl(block.CacheControl),
					})
					if *text != "" {
						i.inputToken += int64(tokenizer.CountTokens(*text, chatReq.Model))
					}
					hasContent = true
				case "image":
					if block.Source != nil {
						part := model.MessageContentPart{
							Type:         "image_url",
							CacheControl: convertToLLMCacheControl(block.CacheControl),
						}
						if block.Source.Type == "base64" {
							// Convert Anthropic image format to OpenAI format
							imageURL := fmt.Sprintf("data:%s;base64,%s", block.Source.MediaType, block.Source.Data)
							part.ImageURL = &model.ImageURL{
								URL: imageURL,
							}
						} else {
							part.ImageURL = &model.ImageURL{
								URL: block.Source.URL,
							}
						}

						contentParts = append(contentParts, part)
						hasContent = true
					}
				case "document":
					if docPart := convertDocumentBlockToPart(block.Source, block.CacheControl); docPart != nil {
						contentParts = append(contentParts, *docPart)
						hasContent = true
					}
				case "tool_result":
					hasToolResult = true
					toolMsg := model.Message{
						Role:            "tool",
						MessageIndex:    lo.ToPtr(msgIndex),
						ToolCallID:      block.ToolUseID,
						CacheControl:    convertToLLMCacheControl(block.CacheControl),
						ToolCallIsError: block.IsError,
					}
					toolMsg.Content = convertToolResultContent(block.Content, chatReq.Model, &i.inputToken)
					messages = append(messages, toolMsg)
				case "tool_use", "server_tool_use":
					chatMsg.ToolCalls = append(chatMsg.ToolCalls, model.ToolCall{
						ID:   block.ID,
						Type: "function",
						Function: model.FunctionCall{
							Name:      lo.FromPtr(block.Name),
							Arguments: string(block.Input),
						},
						CacheControl:  convertToLLMCacheControl(block.CacheControl),
						ServerToolUse: block.Type == "server_tool_use",
					})
					hasContent = true
				}
			}

			// Keep the caller's shape. This branch used to collapse a single text block into a
			// bare string ("for compatibility"), which rewrote the caller's body on the wire:
			// measured against a transparent capture of the same request, [{"type":"text",
			// "text":"X"}] left the relay as "X" while the direct leg sent the block array
			// unchanged. Two blocks were left alone, so the rewrite was selective and therefore
			// plainly ours, not the upstream's. An array now stays an array; protocols whose
			// canonical form is a string still get one from MessageContent.MarshalJSON.
			// contentParts 非 nil 就说明调用方显式发了块数组(哪怕它是空的 content: [])。
			// 空数组也要保留 —— 丢了它就等于改调用方的消息条数: 手臂工兵探针 P2 实测直连 2 条
			// ([[], [text]]) / 经 oct 只有 1 条。
			if contentParts != nil {
				chatMsg.Content = model.MessageContent{
					MultipleContent: contentParts,
				}
				// 只有"调用方显式发的空数组"(content: [])才算内容形态必须保留; 数组非空但块都被
				// 消费掉(tool_result 等)时沿用旧行为丢掉空壳, 免得凭空多出一条消息。
				if explicitEmptyArray {
					hasContent = true
				}
			}

			// Assign reasoning content and signature if present
			if reasoningContent != "" && hasReasoningInContent {
				chatMsg.ReasoningContent = &reasoningContent
			}

			if reasoningSignature != "" {
				chatMsg.ReasoningSignature = &reasoningSignature
			}
		}

		// 显式块数组(含空数组)不算"没内容", 不许丢; 只有真的什么都没发(content 是裸字符串以外的
		// 空)才丢。
		if !hasContent && !explicitEmptyArray {
			continue
		}

		// If this message had tool_result blocks, set MessageIndex so we can match it later
		if hasToolResult {
			chatMsg.MessageIndex = lo.ToPtr(msgIndex)
		}

		messages = append(messages, chatMsg)
	}

	// 本适配器就是 Anthropic 原生入站: 标记出来, 出站据此对"同协议调用方"原样保留消息边界
	// (不合并相邻同角色、不丢空块数组); 跨协议(OpenAI 等)不带这个标记, 合并照旧。
	chatReq.TransformOptions.FromAnthropicInbound = true

	chatReq.Messages = messages

	// Convert tools
	if len(anthropicReq.Tools) > 0 {
		tools := make([]model.Tool, 0, len(anthropicReq.Tools))
		for _, tool := range anthropicReq.Tools {
			if tool.IsBuiltin() {
				// Anthropic built-in tools (computer-use, bash, text_editor, ...)
				// carry no standard input_schema and rely on proprietary fields.
				// Preserve the original tool object verbatim so the Anthropic
				// outbound transformer can re-emit it without loss.
				tools = append(tools, model.Tool{
					Type:         model.ToolTypeAnthropicBuiltin,
					RawTool:      tool.Raw,
					CacheControl: convertToLLMCacheControl(tool.CacheControl),
				})
				i.inputToken += int64(tokenizer.CountTokens(string(tool.Raw), chatReq.Model))
				continue
			}
			llmTool := model.Tool{
				Type: "function",
				Function: model.Function{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  tool.InputSchema,
				},
				CacheControl:          convertToLLMCacheControl(tool.CacheControl),
				AnthropicDeferLoading: tool.DeferLoading,
			}
			tools = append(tools, llmTool)
			i.inputToken += int64(tokenizer.CountTokens(tool.Name, chatReq.Model))
			i.inputToken += int64(tokenizer.CountTokens(tool.Description, chatReq.Model))
			i.inputToken += int64(tokenizer.CountTokens(string(tool.InputSchema), chatReq.Model))
		}
		i.inputToken += int64(len(tools) * 3)

		chatReq.Tools = tools
	}

	// Convert tool choice and parallel tool-use preference. Agent/MCP flows often
	// rely on these fields to force a specific tool or disable parallel calls.
	if anthropicReq.ToolChoice != nil {
		if toolChoice, parallelToolCalls := convertAnthropicToolChoice(anthropicReq.ToolChoice); toolChoice != nil || parallelToolCalls != nil {
			chatReq.ToolChoice = toolChoice
			chatReq.ParallelToolCalls = parallelToolCalls
		}
	}

	// Convert stop sequences
	if len(anthropicReq.StopSequences) > 0 {
		if len(anthropicReq.StopSequences) == 1 {
			chatReq.Stop = &model.Stop{
				Stop: &anthropicReq.StopSequences[0],
			}
		} else {
			chatReq.Stop = &model.Stop{
				MultipleStop: anthropicReq.StopSequences,
			}
		}
	}

	// Convert thinking configuration to reasoning effort and preserve budget
	if anthropicReq.Thinking != nil {
		switch anthropicReq.Thinking.Type {
		case ThinkingTypeEnabled:
			if anthropicReq.Thinking.BudgetTokens != nil {
				chatReq.ReasoningEffort = thinkingBudgetToReasoningEffort(*anthropicReq.Thinking.BudgetTokens)
				chatReq.ReasoningBudget = anthropicReq.Thinking.BudgetTokens
			} else {
				log.Warnf("thinking type is 'enabled' but budget_tokens is nil, thinking will be ignored")
			}
		case ThinkingTypeAdaptive:
			effort := EffortHigh
			if anthropicReq.OutputConfig != nil && anthropicReq.OutputConfig.Effort != "" {
				effort = anthropicReq.OutputConfig.Effort
			}
			chatReq.ReasoningEffort = effort
			chatReq.AdaptiveThinking = true
		case ThinkingTypeDisabled:
			// Explicitly disabled, nothing to do
		default:
			log.Warnf("unknown thinking type: %s", anthropicReq.Thinking.Type)
		}
	}
	return chatReq, nil
}

func rawJSONPresent(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func convertAnthropicToolChoice(choice *ToolChoice) (*model.ToolChoice, *bool) {
	if choice == nil {
		return nil, nil
	}

	var result *model.ToolChoice
	switch strings.ToLower(choice.Type) {
	case "auto", "none":
		mode := strings.ToLower(choice.Type)
		result = &model.ToolChoice{ToolChoice: &mode}
	case "any":
		mode := "required"
		result = &model.ToolChoice{ToolChoice: &mode}
	case "tool":
		if choice.Name != nil && strings.TrimSpace(*choice.Name) != "" {
			result = &model.ToolChoice{
				NamedToolChoice: &model.NamedToolChoice{
					Type: "function",
					Function: model.ToolFunction{
						Name: *choice.Name,
					},
				},
			}
		}
	}

	var parallelToolCalls *bool
	if choice.DisableParallelToolUse != nil {
		parallel := !*choice.DisableParallelToolUse
		parallelToolCalls = &parallel
	}

	return result, parallelToolCalls
}
