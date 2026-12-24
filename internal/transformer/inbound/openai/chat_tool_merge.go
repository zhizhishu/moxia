package openai

import "github.com/zhizhishu/moxia/internal/transformer/model"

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
				// Tool call name is atomic, never a streamed fragment. Some
				// upstream shapes repeat the full name on every chunk; take the
				// first non-empty value and never concatenate (which would yield
				// "get_weatherget_weather...").
				toolCalls[i].Function.Name = delta.Function.Name
			}
			if delta.Function.Namespace != "" && toolCalls[i].Function.Namespace == "" {
				// Namespace is atomic like the name: keep the first non-empty
				// value and never concatenate.
				toolCalls[i].Function.Namespace = delta.Function.Namespace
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
