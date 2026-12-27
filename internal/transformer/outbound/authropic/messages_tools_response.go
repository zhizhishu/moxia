package authropic

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// convertAudioToPlaceholderBlock turns an OpenAI-style input_audio part into a
// visible text block, because the Anthropic Messages API has no audio input
// block. The original behavior silently dropped audio (no case in the content
// switch), which loses the conversation turn. Degrading to a labeled placeholder
// keeps the loss observable to the model and downstream, and a warning is logged
// so operators can see audio is being shed over an Anthropic channel. Returns
// nil when there is no audio payload to describe.
func convertAudioToPlaceholderBlock(part model.MessageContentPart) *anthropicModel.MessageContentBlock {
	if part.Audio == nil {
		return nil
	}

	format := strings.TrimSpace(part.Audio.Format)
	if format == "" {
		format = "unknown"
	}
	log.Warnf("anthropic outbound: audio input (format=%s) cannot be sent over an Anthropic channel; replaced with a text placeholder", format)

	placeholder := fmt.Sprintf("[audio input (%s) omitted: the Anthropic Messages API does not accept audio]", format)
	return &anthropicModel.MessageContentBlock{
		Type:         "text",
		Text:         &placeholder,
		CacheControl: convertCacheControl(part.CacheControl),
	}
}

// defaultAnthropicInputSchema returns Claude's minimal object schema when a tool
// declared no parameters at all: absent, empty/whitespace-only, or a literal JSON
// null. A real schema is returned byte-for-byte, including a top-level oneOf/anyOf/
// allOf, which Anthropic rejects; normalizing it here would hide the caller's
// intent, and repairing invalid JSON would silently swallow the schema.
func defaultAnthropicInputSchema(parameters json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(parameters))
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return parameters
}

func convertTools(tools []model.Tool) []anthropicModel.Tool {
	result := make([]anthropicModel.Tool, 0, len(tools))
	for _, tool := range tools {
		// Anthropic built-in tools (computer-use, bash, text_editor, ...) were
		// preserved verbatim on the inbound path. Restore the original tool object
		// instead of dropping it, so proprietary fields (display_width_px, etc.)
		// reach the model. cache_control attached on the internal side is merged
		// back in by anthropicModel.Tool.MarshalJSON.
		if tool.Type == model.ToolTypeAnthropicBuiltin && len(tool.RawTool) > 0 {
			result = append(result, anthropicModel.Tool{
				Raw:          tool.RawTool,
				CacheControl: convertCacheControl(tool.CacheControl),
			})
			continue
		}
		if tool.Type != "function" {
			continue
		}
		result = append(result, anthropicModel.Tool{
			Name:         tool.Function.Name,
			Description:  tool.Function.Description,
			InputSchema:  defaultAnthropicInputSchema(tool.Function.Parameters),
			DeferLoading: tool.AnthropicDeferLoading,
			CacheControl: convertCacheControl(tool.CacheControl),
		})
	}
	return result
}

func convertStopSequences(stop *model.Stop) []string {
	if stop == nil {
		return nil
	}
	if stop.Stop != nil {
		return []string{*stop.Stop}
	}
	if len(stop.MultipleStop) > 0 {
		return stop.MultipleStop
	}
	return nil
}

func convertCacheControl(cc *model.CacheControl) *anthropicModel.CacheControl {
	if cc == nil {
		return nil
	}
	return &anthropicModel.CacheControl{
		Type: cc.Type,
		TTL:  cc.TTL,
	}
}

func getThinkingBudget(effort string, budget *int64, maxTokens int64) *int64 {
	var result int64
	if budget != nil {
		result = *budget
	} else if model.CanonicalEffort(effort) == "minimal" {
		// 🔴 "minimal" 是「尽可能少的思考」，不是「关掉」（关掉是 none/off，
		// 在调用方走 disabled 分支）。它必须拿到**最小合法预算**，
		// 也就是 anthropicThinkingBudgetMin(1024)。
		//
		// 曾经它不在 EffortBudget 表里，于是落进 EffortBudgetFor 的未知分支
		// 拿到 EffortBudgetDefault(32768) —— 客户端要「最少思考」，出站却是
		// {"type":"enabled","budget_tokens":32768}，与 high 一模一样，按顶格
		// 计费。修在这里而不是往共享表加一条：共享表被 IsKnownEffort 用来判断
		// 「认不认识这个档位」，GLM(openai/chat.go:920) 靠它决定发 enabled，
		// 加进去会让 minimal 在 GLM 上从 disabled 翻成 enabled，
		// 与 gemini 明确声明的「minimal = 关」自相矛盾。
		// 改共享表 = 修一个通道、坏掉别的通道。
		result = anthropicThinkingBudgetMin
	} else {
		// 走 EffortBudgetFor 而不是自己 switch：它会把 "MAX" / " max " 这类
		// 大小写与空白差异归一后再查表。手写 switch 拿原始字符串比小写常量，
		// 客户端发大写就静默落进未知分支、拿到默认值（比 max 低一半）。
		result = model.EffortBudgetFor(effort)
	}

	// Anthropic requires thinking budget_tokens < max_tokens. Clamp so a high/max
	// effort (or an oversized explicit budget) never produces an upstream 400 when
	// the resolved max_tokens is small (e.g. the 8192 default). maxTokens <= 0 means
	// unknown/unbounded, so leave the budget untouched in that case.
	if maxTokens > 0 && result >= maxTokens {
		result = maxTokens - 1
	}

	// 🔴 budget_tokens 还有一条官方下限：最小 1024，低于它 API 直接拒绝
	// （"Minimum of 1,024 tokens. The API rejects smaller values."）。
	//
	// 只做上面的「小于 max_tokens」压不到这个坑：max_tokens 拿到 1024 时压出
	// 1023，拿到 100 时压出 99，客户端只要「开了思考 + 保守的 max_tokens」
	// 就必然 400，而日志里只看得到上游拒绝、看不出是我们自己算出来的非法值。
	//
	// 这里选择**不发 thinking**而不是把预算抬到 1024：
	// 预算必须小于 max_tokens，max_tokens 本来就不够装 1024 的思考，
	// 硬抬上去又违反前一条约束，只会把 400 从「预算太小」换成「预算太大」。
	// 客户端要的是很短的回答，那就老老实实不思考。
	if result < anthropicThinkingBudgetMin {
		return nil
	}
	return &result
}

// anthropicThinkingBudgetMin 是 thinking.budget_tokens 的官方下限。
// 见 https://platform.claude.com/docs/en/build-with-claude/extended-thinking
// 「Budget rules and tuning」：Minimum of 1,024 tokens. The API rejects smaller values.
const anthropicThinkingBudgetMin = int64(1024)

// Response conversion functions

func convertToLLMResponse(resp *anthropicModel.Message) *model.InternalLLMResponse {
	if resp == nil {
		return &model.InternalLLMResponse{
			Object: "chat.completion",
		}
	}

	result := &model.InternalLLMResponse{
		ID:      resp.ID,
		Object:  "chat.completion",
		Model:   resp.Model,
		Created: 0,
	}

	var (
		content           model.MessageContent
		thinkingText      *string
		thinkingSignature *string
		toolCalls         []model.ToolCall
		textParts         []string
	)

	needsNativeProjection := false
	for _, block := range resp.Content {
		switch block.Type {
		case "text", "tool_use", "thinking", "redacted_thinking":
		default:
			// server_tool_use and server-side result blocks have no internal chat
			// equivalent; keep the original blocks ordered for Anthropic projection
			// without turning server tools into client-executed tool tasks.
			needsNativeProjection = true
		}
	}
	if needsNativeProjection {
		for _, block := range resp.Content {
			raw, err := anthropicModel.EncodeJSONNoHTMLEscape(block)
			if err != nil {
				continue
			}
			result.AnthropicNativeBlocks = append(result.AnthropicNativeBlocks, json.RawMessage(raw))
		}
	}

	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			if block.Text != nil && *block.Text != "" {
				textParts = append(textParts, *block.Text)
				content.MultipleContent = append(content.MultipleContent, model.MessageContentPart{
					Type: "text",
					Text: block.Text,
				})
			}
		case "tool_use", "server_tool_use":
			if block.ID != "" && block.Name != nil {
				input := "{}"
				if len(block.Input) > 0 {
					input = string(block.Input)
				}
				toolCalls = append(toolCalls, model.ToolCall{
					ID:            block.ID,
					Type:          "function",
					Function:      model.FunctionCall{Name: *block.Name, Arguments: input},
					ServerToolUse: block.Type == "server_tool_use",
				})
			}
		case "thinking":
			if block.Thinking != nil {
				thinkingText = block.Thinking
			}
			thinkingSignature = block.Signature
		case "redacted_thinking":
			// Surface the opaque redacted_thinking payload into the internal model
			// via ReasoningSignature (marker-encoded) instead of dropping it, so it
			// can be replayed on the next turn. redacted_thinking blocks carry no
			// visible thinking text, so only the signature slot is populated.
			if block.Data != "" {
				thinkingSignature = lo.ToPtr(model.EncodeRedactedThinkingSignature(block.Data))
			}
		}
	}

	// If we only have text content, use simple string format
	if len(textParts) > 0 && len(content.MultipleContent) == len(textParts) {
		allText := strings.Join(textParts, "")
		content.Content = &allText
		content.MultipleContent = nil
	}

	message := &model.Message{
		Role:               resp.Role,
		Content:            content,
		ToolCalls:          toolCalls,
		ReasoningContent:   thinkingText,
		ReasoningSignature: thinkingSignature,
	}

	choice := model.Choice{
		Index:        0,
		Message:      message,
		FinishReason: convertStopReason(resp.StopReason),
	}

	result.Choices = []model.Choice{choice}
	result.Usage = convertAnthropicUsage(resp.Usage)
	if resp.StopReason != nil {
		v := *resp.StopReason
		result.AnthropicStopReason = &v
		result.AnthropicStopReasonPresent = true
	}
	if resp.StopSequence != nil {
		v := *resp.StopSequence
		result.AnthropicStopSequence = &v
		result.AnthropicStopSequencePresent = true
	}

	return result
}

func convertStopReason(stopReason *string) *string {
	if stopReason == nil {
		return nil
	}

	switch *stopReason {
	case "end_turn":
		return lo.ToPtr("stop")
	case "max_tokens":
		return lo.ToPtr("length")
	case "stop_sequence", "pause_turn":
		return lo.ToPtr("stop")
	case "tool_use":
		return lo.ToPtr("tool_calls")
	case "refusal":
		return lo.ToPtr("content_filter")
	default:
		return stopReason
	}
}

func mergeMessagesUsage(prev, delta *anthropicModel.Usage) *anthropicModel.Usage {
	return anthropicModel.MergeMessagesUsage(prev, delta)
}

// mergeAnthropicStreamUsage 把 message_delta 里的增量 usage 合并进已有的累积 usage。
//
// 规则：delta 里为 0/缺失的缓存字段保留 prev 的值；output/completion 以 delta 为准
// （它是单调递增的累计值）；total 重新按 Anthropic 语义算全
// （input + output + cache_read + cache_creation）。
//
// 为什么不直接取 delta：Anthropic 的 message_delta 只保证 output_tokens 有值，
// cache_* 只在 message_start 出现。重建会把真值抹成 0。
func mergeAnthropicStreamUsage(prev, delta *model.Usage) *model.Usage {
	if prev == nil {
		return delta
	}
	if delta == nil {
		return prev
	}
	merged := *delta

	if merged.PromptTokens == 0 && !merged.PromptTokensPresent {
		merged.PromptTokens = prev.PromptTokens
		merged.PromptTokensPresent = prev.PromptTokensPresent
	}
	if merged.PromptTokens != 0 {
		merged.PromptTokensPresent = true
	}
	if merged.CacheCreationInputTokens == 0 && !merged.CacheCreationInputTokensPresent && prev.CacheCreationInputTokensPresent {
		merged.CacheCreationInputTokens = prev.CacheCreationInputTokens
		merged.CacheCreationInputTokensPresent = true
	}
	// A complete Anthropic cumulative snapshot carries explicit zero TTL buckets;
	// only a delta that truly omitted them inherits the prior split.
	if !merged.AnthropicUsage {
		if merged.CacheCreation5mInputTokens == 0 {
			merged.CacheCreation5mInputTokens = prev.CacheCreation5mInputTokens
		}
		if merged.CacheCreation1hInputTokens == 0 {
			merged.CacheCreation1hInputTokens = prev.CacheCreation1hInputTokens
		}
	}

	// cached tokens 藏在 PromptTokensDetails 里；只有 cached_tokens 键本身（或
	// cache_read_input_tokens / 完整 Anthropic 快照）才是显式值（含显式 0）。
	// 仅带 audio_tokens 或空 details 不能把先前缓存数抹成 0。
	cacheReadPresent := merged.CacheReadInputTokensPresent || merged.AnthropicUsage || merged.PromptTokensDetails.CachedTokensExplicit()
	var cached int64
	if merged.PromptTokensDetails != nil {
		cached = merged.PromptTokensDetails.CachedTokens
	}
	if !cacheReadPresent {
		if prev.PromptTokensDetails != nil {
			if merged.PromptTokensDetails == nil {
				merged.PromptTokensDetails = &model.PromptTokensDetails{}
			}
			merged.PromptTokensDetails.CachedTokens = prev.PromptTokensDetails.CachedTokens
			if prev.PromptTokensDetails.CachedTokensPresent {
				merged.PromptTokensDetails.CachedTokensPresent = true
			}
			merged.CacheReadInputTokensPresent = prev.CacheReadInputTokensPresent || prev.PromptTokensDetails.CachedTokensExplicit()
			cached = merged.PromptTokensDetails.CachedTokens
		} else if prev.CacheReadInputTokensPresent {
			merged.CacheReadInputTokensPresent = true
		}
	}
	if merged.PromptTokensDetails == nil && cacheReadPresent {
		merged.PromptTokensDetails = &model.PromptTokensDetails{}
	}
	if cacheReadPresent {
		merged.CacheReadInputTokensPresent = true
	}
	if cached != 0 {
		merged.CacheReadInputTokensPresent = true
	}

	// 语义标记沿用 prev（true 一旦成立就不该被 delta 的零值翻回 false）。
	merged.AnthropicUsage = prev.AnthropicUsage || merged.AnthropicUsage
	merged.SeparateCacheInputTokens = prev.SeparateCacheInputTokens || merged.SeparateCacheInputTokens

	merged.TotalTokens = merged.PromptTokens + merged.CompletionTokens +
		cached + merged.CacheCreationInputTokens
	return &merged
}

func convertAnthropicUsage(usage *anthropicModel.Usage) *model.Usage {
	if usage == nil {
		return nil
	}
	// The flat cache_creation_input_tokens total already contains the nested
	// 5m/1h breakdown. Only derive it from the split when the flat total was
	// genuinely absent (not merely an explicit 0).
	cacheWrite := usage.CacheCreationInputTokens
	if !usage.CacheCreationInputTokensPresent && cacheWrite == 0 {
		cacheWrite = usage.CacheCreation5mInputTokens + usage.CacheCreation1hInputTokens
	}

	result := &model.Usage{
		PromptTokens:                    usage.InputTokens,
		PromptTokensPresent:             usage.InputTokensPresent || usage.InputTokens != 0,
		CompletionTokens:                usage.OutputTokens,
		TotalTokens:                     usage.InputTokens + usage.OutputTokens + usage.CacheReadInputTokens + cacheWrite,
		CacheCreationInputTokens:        cacheWrite,
		CacheCreationInputTokensPresent: usage.CacheCreationInputTokensPresent || usage.CacheCreation5mPresent || usage.CacheCreation1hPresent || cacheWrite != 0,
		CacheCreation5mInputTokens:      usage.CacheCreation5mInputTokens,
		CacheCreation1hInputTokens:      usage.CacheCreation1hInputTokens,
		CacheReadInputTokensPresent:     usage.CacheReadInputTokensPresent || usage.CacheReadInputTokens > 0,
		AnthropicUsage:                  true,
	}

	result.CompletionTokensReported = usage.OutputZeroReported || (usage.OutputTokensPresent && usage.OutputTokens == 0)
	if usage.CacheReadInputTokens > 0 || usage.CacheReadInputTokensPresent {
		result.PromptTokensDetails = &model.PromptTokensDetails{
			CachedTokens:        usage.CacheReadInputTokens,
			CachedTokensPresent: usage.CacheReadInputTokensPresent || usage.CacheReadInputTokens > 0,
		}
	}
	return result
}
