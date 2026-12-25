package relay

import (
	"context"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/zhizhishu/moxia/internal/op"
)

func TestNativeResponsesSSEPassesThroughNonStandardReasoningEventsAndUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	payloads := []string{
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_vercel","object":"response","created_at":123,"model":"deepseek/deepseek-v4.1-flash-1214","status":"in_progress","output":[]}}`,
		`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_vercel","object":"response","created_at":123,"model":"deepseek/deepseek-v4.1-flash-1214","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`,
		`{"type":"response.reasoning.delta","sequence_number":3,"item_id":"rs_1","output_index":0,"delta":"a"}`,
		`{"type":"response.reasoning.delta","sequence_number":4,"item_id":"rs_1","output_index":0,"delta":"b"}`,
		`{"type":"response.reasoning.delta","sequence_number":5,"item_id":"rs_1","output_index":0,"delta":"c"}`,
		`{"type":"response.reasoning.delta","sequence_number":6,"item_id":"rs_1","output_index":0,"delta":"d"}`,
		`{"type":"response.reasoning.done","sequence_number":7,"item_id":"rs_1","output_index":0,"text":"abcd"}`,
		`{"type":"response.output_item.done","sequence_number":8,"output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`,
		`{"type":"response.output_item.added","sequence_number":9,"output_index":1,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":10,"item_id":"msg_1","output_index":1,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":11,"item_id":"msg_1","output_index":1,"content_index":0,"delta":"Hello"}`,
		`{"type":"response.output_text.done","sequence_number":12,"item_id":"msg_1","output_index":1,"content_index":0,"text":"Hello"}`,
		`{"type":"response.content_part.done","sequence_number":13,"item_id":"msg_1","output_index":1,"content_index":0,"part":{"type":"output_text","text":"Hello","annotations":[]}}`,
		`{"type":"response.output_item.done","sequence_number":14,"output_index":1,"item":{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello","annotations":[]}]}}`,
		`{"type":"response.completed","sequence_number":15,"response":{"id":"resp_vercel","object":"response","created_at":123,"model":"deepseek/deepseek-v4.1-flash-1214","status":"completed","output":[{"id":"rs_1","type":"reasoning","summary":[]},{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello","annotations":[]}]}],"usage":{"input_tokens":7,"input_tokens_details":{"cached_tokens":0},"output_tokens":3,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":10}}}`,
	}
	body := runNativeResponsesSSE(t, ctx, "deepseek/deepseek-v4.1-flash-1214", "deepseek/deepseek-v4.1-flash-1214", nil, sseDataLines(payloads...))
	events := parseNativeSSE(t, body)
	if len(events) != len(payloads) {
		t.Fatalf("event count=%d want %d body=%s", len(events), len(payloads), body)
	}
	reasoningDeltas, reasoningDone, completed := 0, 0, 0
	for i, want := range payloads {
		if events[i].data != want {
			t.Fatalf("event %d drifted:\n got %s\nwant %s", i, events[i].data, want)
		}
		payload := decodeNativeEvent(t, events[i].data)
		switch payload["type"] {
		case "response.reasoning.delta":
			reasoningDeltas++
		case "response.reasoning.done":
			reasoningDone++
		case "response.completed":
			completed++
		}
	}
	if reasoningDeltas != 4 || reasoningDone != 1 || completed != 1 || strings.Contains(body, "[DONE]") {
		t.Fatalf("non-standard events/terminal drifted: deltas=%d done=%d completed=%d body=%s", reasoningDeltas, reasoningDone, completed, body)
	}
	logs, err := op.RelayLogList(context.Background(), nil, nil, 1, 10, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("list relay logs: len=%d err=%v", len(logs), err)
	}
	entry, err := op.RelayLogGetByID(context.Background(), logs[0].ID, nil)
	if err != nil {
		t.Fatalf("get relay log: %v", err)
	}
	if entry.InputTokens != 7 || entry.OutputTokens != 3 {
		t.Fatalf("usage lost: input=%d output=%d", entry.InputTokens, entry.OutputTokens)
	}
}
