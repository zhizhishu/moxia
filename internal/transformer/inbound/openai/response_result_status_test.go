package openai

import (
	"testing"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestConvertToResponsesAPIResponseKeepsIncompleteStatusWithToolCalls(t *testing.T) {
	resp := convertToResponsesAPIResponse(&model.InternalLLMResponse{
		ID:              "resp_incomplete_tools",
		ResponsesStatus: "incomplete",
		Choices: []model.Choice{{
			Index:        0,
			FinishReason: lo.ToPtr("tool_calls"),
			Message: &model.Message{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:       "call_1",
					Type:     "function",
					Function: model.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`},
				}},
			},
		}},
	})
	if resp.Status == nil || *resp.Status != "incomplete" {
		t.Fatalf("incomplete upstream status must stay incomplete, got %#v", resp.Status)
	}
	if len(resp.Output) == 0 {
		t.Fatalf("expected tool call output items, got %#v", resp.Output)
	}
}

func TestConvertToResponsesAPIResponseLengthFinishWithToolCallsIsIncomplete(t *testing.T) {
	resp := convertToResponsesAPIResponse(&model.InternalLLMResponse{
		ID: "resp_length_tools",
		Choices: []model.Choice{{
			Index:        0,
			FinishReason: lo.ToPtr("length"),
			Message: &model.Message{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:       "call_1",
					Type:     "function",
					Function: model.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`},
				}},
			},
		}},
	})
	if resp.Status == nil || *resp.Status != "incomplete" {
		t.Fatalf("length finish with tool calls must report incomplete, got %#v", resp.Status)
	}
}

func TestConvertToResponsesAPIResponseCompletedToolCallsStayCompleted(t *testing.T) {
	resp := convertToResponsesAPIResponse(&model.InternalLLMResponse{
		ID:              "resp_completed_tools",
		ResponsesStatus: "completed",
		Choices: []model.Choice{{
			Index:        0,
			FinishReason: lo.ToPtr("tool_calls"),
			Message: &model.Message{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:       "call_1",
					Type:     "function",
					Function: model.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`},
				}},
			},
		}},
	})
	if resp.Status == nil || *resp.Status != "completed" {
		t.Fatalf("completed upstream status must stay completed, got %#v", resp.Status)
	}
}
