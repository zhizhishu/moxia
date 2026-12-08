package openai

import "testing"

// C-P2-1: the terminal reasoning snapshot prefers the visible summary and only
// falls back to content[].reasoning_text when the summary carries no text.
// Without the fallback a raw-reasoning-only upstream lost its whole reasoning
// block; with a naive "read both" it doubled the same reasoning.
func TestReasoningItemTextPrefersSummaryOverReasoningText(t *testing.T) {
	raw := "raw reasoning that must not be appended"
	item := ResponsesItem{
		Type: "reasoning",
		Summary: []ResponsesReasoningSummary{
			{Type: "summary_text", Text: "curated "},
			{Type: "summary_text", Text: "summary"},
		},
		Content: &ResponsesInput{Items: []ResponsesItem{
			{Type: "reasoning_text", Text: &raw},
		}},
	}

	if got := responsesReasoningItemText(item); got != "curated summary" {
		t.Fatalf("reasoning text = %q, want the summary only (%q)", got, "curated summary")
	}
}

// The fallback is what keeps a content[]-only reasoning upstream from emitting an
// empty reasoning block.
func TestReasoningItemTextFallsBackToReasoningText(t *testing.T) {
	testCases := []struct {
		name  string
		item  ResponsesItem
		wants string
	}{
		{
			name: "nil summary",
			item: ResponsesItem{
				Type: "reasoning",
				Content: &ResponsesInput{Items: []ResponsesItem{
					{Type: "reasoning_text", Text: stringPtr("step one ")},
					{Type: "reasoning_text", Text: stringPtr("step two")},
				}},
			},
			wants: "step one step two",
		},
		{
			name: "empty summary array",
			item: ResponsesItem{
				Type:    "reasoning",
				Summary: []ResponsesReasoningSummary{},
				Content: &ResponsesInput{Items: []ResponsesItem{
					{Type: "reasoning_text", Text: stringPtr("only raw")},
				}},
			},
			wants: "only raw",
		},
		{
			name: "blank summary text",
			item: ResponsesItem{
				Type:    "reasoning",
				Summary: []ResponsesReasoningSummary{{Type: "summary_text", Text: ""}},
				Content: &ResponsesInput{Items: []ResponsesItem{
					{Type: "reasoning_text", Text: stringPtr("fallback after blank")},
				}},
			},
			wants: "fallback after blank",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := responsesReasoningItemText(testCase.item); got != testCase.wants {
				t.Fatalf("reasoning text = %q, want %q", got, testCase.wants)
			}
		})
	}
}

// Only reasoning_text parts are reasoning. A non-reasoning content part (or a
// reasoning_text part with no text) must not be promoted, and an empty item must
// stay empty instead of fabricating a value.
func TestReasoningItemTextIgnoresNonReasoningContent(t *testing.T) {
	testCases := []struct {
		name string
		item ResponsesItem
	}{
		{
			name: "no summary and no content",
			item: ResponsesItem{Type: "reasoning"},
		},
		{
			name: "reasoning_text without text",
			item: ResponsesItem{
				Type:    "reasoning",
				Content: &ResponsesInput{Items: []ResponsesItem{{Type: "reasoning_text"}}},
			},
		},
		{
			name: "unrelated content part type",
			item: ResponsesItem{
				Type:    "reasoning",
				Content: &ResponsesInput{Items: []ResponsesItem{{Type: "output_text", Text: stringPtr("answer")}}},
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := responsesReasoningItemText(testCase.item); got != "" {
				t.Fatalf("reasoning text = %q, want empty", got)
			}
		})
	}
}

// A summary part without a `type` is still summary text: the pre-existing read
// concatenated every summary part, so a type-filtered read would silently drop an
// upstream's reasoning.
func TestReasoningItemTextKeepsTypelessSummary(t *testing.T) {
	raw := "raw fallback"
	testCases := []struct {
		name string
		item ResponsesItem
		want string
	}{
		{
			name: "typeless summary only",
			item: ResponsesItem{
				Type:    "reasoning",
				Summary: []ResponsesReasoningSummary{{Text: "typeless summary"}},
			},
			want: "typeless summary",
		},
		{
			name: "typeless summary wins over reasoning_text",
			item: ResponsesItem{
				Type:    "reasoning",
				Summary: []ResponsesReasoningSummary{{Text: "typeless summary"}},
				Content: &ResponsesInput{Items: []ResponsesItem{
					{Type: "reasoning_text", Text: &raw},
				}},
			},
			want: "typeless summary",
		},
		{
			name: "mixed typed and typeless parts",
			item: ResponsesItem{
				Type:    "reasoning",
				Summary: []ResponsesReasoningSummary{{Type: "summary_text", Text: "typed "}, {Text: "typeless"}},
			},
			want: "typed typeless",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := responsesReasoningItemText(testCase.item); got != testCase.want {
				t.Fatalf("reasoning text = %q, want %q", got, testCase.want)
			}
		})
	}
}

// The non-stream / terminal response conversion must use that priority: the
// summary wins, and a content[]-only reasoning item still lands on
// Message.ReasoningContent.
func TestConvertToLLMResponseFromResponsesReasoningSummaryPriority(t *testing.T) {
	testCases := []struct {
		name string
		item ResponsesItem
		want string
	}{
		{
			name: "summary wins over reasoning_text",
			item: ResponsesItem{
				Type:    "reasoning",
				Summary: []ResponsesReasoningSummary{{Type: "summary_text", Text: "summary text"}},
				Content: &ResponsesInput{Items: []ResponsesItem{
					{Type: "reasoning_text", Text: stringPtr("raw text")},
				}},
			},
			want: "summary text",
		},
		{
			name: "content reasoning_text is the fallback",
			item: ResponsesItem{
				Type:    "reasoning",
				Summary: []ResponsesReasoningSummary{},
				Content: &ResponsesInput{Items: []ResponsesItem{
					{Type: "reasoning_text", Text: stringPtr("raw only")},
				}},
			},
			want: "raw only",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			got := convertToLLMResponseFromResponses(&ResponsesResponse{
				ID:     "resp_reasoning",
				Model:  "gpt-5.5",
				Output: []ResponsesItem{testCase.item},
			})
			if got == nil || len(got.Choices) != 1 || got.Choices[0].Message == nil {
				t.Fatalf("expected one assistant choice, got %#v", got)
			}
			reasoning := got.Choices[0].Message.ReasoningContent
			if reasoning == nil || *reasoning != testCase.want {
				t.Fatalf("ReasoningContent = %#v, want %q", reasoning, testCase.want)
			}
		})
	}
}

// Reasoning text from separate reasoning items still accumulates (multi-item
// turns are unchanged); the fallback only decides which field of ONE item wins, so
// a mixed turn must not drop or repeat either item's text.
func TestConvertToLLMResponseFromResponsesReasoningAccumulatesPerItem(t *testing.T) {
	got := convertToLLMResponseFromResponses(&ResponsesResponse{
		ID:    "resp_reasoning_multi",
		Model: "gpt-5.5",
		Output: []ResponsesItem{
			{
				Type:    "reasoning",
				Summary: []ResponsesReasoningSummary{{Type: "summary_text", Text: "first"}},
			},
			{
				Type: "reasoning",
				Content: &ResponsesInput{Items: []ResponsesItem{
					{Type: "reasoning_text", Text: stringPtr("second")},
				}},
			},
		},
	})
	if got == nil || len(got.Choices) != 1 || got.Choices[0].Message == nil {
		t.Fatalf("expected one assistant choice, got %#v", got)
	}
	reasoning := got.Choices[0].Message.ReasoningContent
	if reasoning == nil || *reasoning != "firstsecond" {
		t.Fatalf("ReasoningContent = %#v, want %q", reasoning, "firstsecond")
	}
}

// The terminal stream snapshot goes through the same conversion: when the upstream
// streamed no reasoning delta (hasReasoningStream false) the snapshot must still
// carry the content[].reasoning_text reasoning instead of dropping it.
func TestTerminalOutputChoiceCarriesReasoningTextSnapshot(t *testing.T) {
	outbound := &ResponseOutbound{}
	choice := outbound.terminalOutputChoice(&ResponsesResponse{
		ID:    "resp_terminal",
		Model: "gpt-5.5",
		Output: []ResponsesItem{{
			ID:   "rs_1",
			Type: "reasoning",
			Content: &ResponsesInput{Items: []ResponsesItem{
				{Type: "reasoning_text", Text: stringPtr("terminal raw reasoning")},
			}},
		}},
	})
	if choice == nil || choice.Message == nil {
		t.Fatalf("expected a terminal output choice, got %#v", choice)
	}
	if choice.Message.ReasoningContent == nil || *choice.Message.ReasoningContent != "terminal raw reasoning" {
		t.Fatalf("terminal ReasoningContent = %#v, want %q", choice.Message.ReasoningContent, "terminal raw reasoning")
	}
}

// The terminal snapshot must not re-emit reasoning that was already streamed: the
// hasReasoningStream gate still wins over the new fallback.
func TestTerminalOutputChoiceSkipsStreamedReasoningText(t *testing.T) {
	outbound := &ResponseOutbound{hasReasoningStream: true}
	choice := outbound.terminalOutputChoice(&ResponsesResponse{
		ID:    "resp_terminal_streamed",
		Model: "gpt-5.5",
		Output: []ResponsesItem{{
			ID:   "rs_1",
			Type: "reasoning",
			Content: &ResponsesInput{Items: []ResponsesItem{
				{Type: "reasoning_text", Text: stringPtr("already streamed")},
			}},
		}},
	})
	if choice != nil && choice.Message != nil && choice.Message.ReasoningContent != nil {
		t.Fatalf("streamed reasoning must not be repeated in the terminal snapshot, got %q", *choice.Message.ReasoningContent)
	}
}
