package relay

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestNativeResponsesSSEForwardsIdenticalConsecutiveDeltas(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	delta := `{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_dup","output_index":0,"content_index":0,"delta":"same"}`
	deltaLater := `{"type":"response.output_text.delta","sequence_number":5,"item_id":"msg_dup","output_index":0,"content_index":0,"delta":"same"}`
	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_dup","object":"response","created_at":123,"model":"dup-model","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_dup","type":"message","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_dup","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
		delta,
		delta,
		`{"type":"response.queued","sequence_number":4}`,
		deltaLater,
		`{"type":"response.output_text.done","sequence_number":6,"item_id":"msg_dup","output_index":0,"content_index":0,"text":"samesame"}`,
		`{"type":"response.content_part.done","sequence_number":7,"item_id":"msg_dup","output_index":0,"content_index":0,"part":{"type":"output_text","text":"samesame","annotations":[]}}`,
		`{"type":"response.output_item.done","sequence_number":8,"output_index":0,"item":{"id":"msg_dup","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"samesame","annotations":[]}]}}`,
		`{"type":"response.completed","sequence_number":9,"response":{"id":"resp_dup","object":"response","created_at":123,"model":"dup-model","status":"completed","output":[{"id":"msg_dup","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"samesame","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":4}}}`,
	)
	body := runNativeResponsesSSE(t, ctx, "dup-model", "dup-model", nil, upstreamBody)
	events := parseNativeSSE(t, body)
	var deltas []string
	doneCount := 0
	for _, ev := range events {
		if strings.TrimSpace(ev.data) == "[DONE]" {
			doneCount++
			continue
		}
		payload := decodeNativeEvent(t, ev.data)
		if payload["type"] == "response.output_text.delta" {
			deltas = append(deltas, payload["delta"].(string))
		}
	}
	if doneCount != 1 {
		t.Fatalf("protected fallback must close with one [DONE] sentinel, got %d body=%s", doneCount, body)
	}
	if len(deltas) != 3 || strings.Join(deltas, "") != "samesamesame" {
		t.Fatalf("identical deltas lost or duplicated: %v body=%s", deltas, body)
	}
	if strings.Count(body, `"type":"response.output_text.delta"`) != 3 {
		t.Fatalf("expected exactly three delta events, body=%s", body)
	}
}
