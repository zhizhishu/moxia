package openai

import (
	"testing"

	"github.com/samber/lo"
)

func TestConvertToLLMResponseFromResponsesIncompleteWithToolCallsReportsLength(t *testing.T) {
	resp := &ResponsesResponse{
		ID:     "resp_incomplete_tools",
		Status: lo.ToPtr("incomplete"),
		Output: []ResponsesItem{{
			Type:      "function_call",
			CallID:    "call_1",
			Name:      "lookup",
			Arguments: `{"q":"x"}`,
		}},
	}
	got := convertToLLMResponseFromResponses(resp)
	if len(got.Choices) != 1 || got.Choices[0].FinishReason == nil {
		t.Fatalf("expected one choice with finish reason, got %#v", got.Choices)
	}
	if *got.Choices[0].FinishReason != "length" {
		t.Fatalf("incomplete response with tool calls must report length, got %q", *got.Choices[0].FinishReason)
	}
	if got.ResponsesStatus != "incomplete" {
		t.Fatalf("ResponsesStatus=%q, want incomplete", got.ResponsesStatus)
	}
}

func TestConvertToLLMResponseFromResponsesCompletedWithToolCallsReportsToolCalls(t *testing.T) {
	resp := &ResponsesResponse{
		ID:     "resp_completed_tools",
		Status: lo.ToPtr("completed"),
		Output: []ResponsesItem{{
			Type:      "function_call",
			CallID:    "call_1",
			Name:      "lookup",
			Arguments: `{"q":"x"}`,
		}},
	}
	got := convertToLLMResponseFromResponses(resp)
	if len(got.Choices) != 1 || got.Choices[0].FinishReason == nil {
		t.Fatalf("expected one choice with finish reason, got %#v", got.Choices)
	}
	if *got.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("completed response with tool calls must keep tool_calls, got %q", *got.Choices[0].FinishReason)
	}
	if got.ResponsesStatus != "completed" {
		t.Fatalf("ResponsesStatus=%q, want completed", got.ResponsesStatus)
	}
}
