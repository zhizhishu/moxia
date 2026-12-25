package anthropic

import (
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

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

func mergeInboundStreamUsage(prev, next *model.Usage) *model.Usage {
	if prev == nil {
		return next
	}
	if next == nil {
		return prev
	}
	merged := *next
	// A complete cumulative snapshot (Anthropic stream chunks) carries explicit
	// zeroes; only fields truly absent from the snapshot inherit the prior value.
	completeSnapshot := next.AnthropicUsage
	promptPresent := merged.PromptTokensPresent || completeSnapshot
	cacheReadPresent := merged.CacheReadInputTokensPresent || completeSnapshot
	if merged.PromptTokens == 0 && !promptPresent && prev.PromptTokens != 0 {
		merged.PromptTokens = prev.PromptTokens
		merged.PromptTokensPresent = prev.PromptTokensPresent
	}
	if merged.PromptTokens != 0 || promptPresent {
		merged.PromptTokensPresent = true
	}
	if merged.CompletionTokens == 0 && !merged.CompletionTokensReported && prev.CompletionTokens != 0 {
		merged.CompletionTokens = prev.CompletionTokens
		merged.CompletionTokensReported = prev.CompletionTokensReported
	}
	if merged.CacheCreationInputTokens == 0 && !merged.CacheCreationInputTokensPresent && prev.CacheCreationInputTokensPresent {
		merged.CacheCreationInputTokens = prev.CacheCreationInputTokens
		merged.CacheCreationInputTokensPresent = true
	}
	if merged.CacheCreation5mInputTokens == 0 {
		merged.CacheCreation5mInputTokens = prev.CacheCreation5mInputTokens
	}
	if merged.CacheCreation1hInputTokens == 0 {
		merged.CacheCreation1hInputTokens = prev.CacheCreation1hInputTokens
	}
	var cached int64
	if merged.PromptTokensDetails != nil {
		cached = merged.PromptTokensDetails.CachedTokens
	}
	if merged.PromptTokensDetails == nil && cacheReadPresent {
		merged.PromptTokensDetails = &model.PromptTokensDetails{}
	}
	if merged.PromptTokensDetails == nil && !cacheReadPresent && prev.PromptTokensDetails != nil {
		merged.PromptTokensDetails = &model.PromptTokensDetails{CachedTokens: prev.PromptTokensDetails.CachedTokens}
		merged.CacheReadInputTokensPresent = prev.CacheReadInputTokensPresent || prev.PromptTokensDetails.CachedTokens > 0
		cached = merged.PromptTokensDetails.CachedTokens
	} else if cached == 0 && !cacheReadPresent && prev.PromptTokensDetails != nil && prev.PromptTokensDetails.CachedTokens > 0 {
		merged.PromptTokensDetails = &model.PromptTokensDetails{CachedTokens: prev.PromptTokensDetails.CachedTokens}
		merged.CacheReadInputTokensPresent = true
		cached = prev.PromptTokensDetails.CachedTokens
	}
	if cacheReadPresent {
		merged.CacheReadInputTokensPresent = true
	}
	if cached != 0 {
		merged.CacheReadInputTokensPresent = true
	}
	merged.AnthropicUsage = prev.AnthropicUsage || merged.AnthropicUsage
	merged.SeparateCacheInputTokens = prev.SeparateCacheInputTokens || merged.SeparateCacheInputTokens
	merged.TotalTokens = merged.PromptTokens + merged.CompletionTokens + cached + merged.CacheCreationInputTokens
	return &merged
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
