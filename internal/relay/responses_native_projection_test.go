package relay

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestNativeResponsesProjectionIsMinimalAndByteExactWhenNoop(t *testing.T) {
	input := `{"type":"response.created", "response": {"id":"resp_1", "created_at":123, "model":"upstream-model", "service_tier":"priority", "system_fingerprint":"fp_up", "custom": "keep me"}}`
	want := `{"type":"response.created", "response": {"id":"resp_1", "created_at":123, "model":"client-model", "custom": "keep me"}}`
	got, changed, err := projectNativeResponsesEventData(input, "client-model")
	if err != nil || !changed || got != want {
		t.Fatalf("projection changed=%v err=%v got=%s want=%s", changed, err, got, want)
	}
	noop := `{"type":"response.created", "response": {"id":"resp_1", "created_at":123, "model":"same-model", "custom": "keep me"}}`
	got, changed, err = projectNativeResponsesEventData(noop, "same-model")
	if err != nil || changed || got != noop {
		t.Fatalf("no-op projection changed bytes: changed=%v err=%v got=%q want=%q", changed, err, got, noop)
	}
}

func TestNativeResponsesSSEAppliesClientProjectionMinimally(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_proj","object":"response","created_at":321,"model":"upstream-model","status":"in_progress","output":[],"service_tier":"priority","system_fingerprint":"fp_up","custom_envelope":"keep"}}`,
		`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_proj","output_index":0,"content_index":0,"delta":"Hi"}`,
		`{"type":"response.completed","sequence_number":2,"response":{"id":"resp_proj","object":"response","created_at":321,"model":"upstream-model","status":"completed","output":[{"id":"msg_proj","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3},"service_tier":"priority","system_fingerprint":"fp_up","custom_envelope":"keep"}}`,
	)
	body := runNativeResponsesSSE(t, ctx, "client-model", "upstream-model", map[string]string{"client-model": "upstream-model"}, upstreamBody)
	events := parseNativeSSE(t, body)
	if len(events) != 3 {
		t.Fatalf("event count=%d body=%s", len(events), body)
	}
	for _, idx := range []int{0, 2} {
		payload := decodeNativeEvent(t, events[idx].data)
		resp, ok := payload["response"].(map[string]any)
		if !ok {
			t.Fatalf("event %d missing response: %#v", idx, payload)
		}
		if resp["id"] != "resp_proj" || resp["created_at"] != float64(321) || resp["model"] != "client-model" {
			t.Fatalf("event %d id/created/model projection wrong: %#v", idx, resp)
		}
		if _, ok := resp["service_tier"]; ok {
			t.Fatalf("event %d kept service_tier: %#v", idx, resp)
		}
		if _, ok := resp["system_fingerprint"]; ok {
			t.Fatalf("event %d kept system_fingerprint: %#v", idx, resp)
		}
		if resp["custom_envelope"] != "keep" {
			t.Fatalf("event %d lost custom field: %#v", idx, resp)
		}
	}
}

func TestNativeResponsesSSEFreezesFirstIDAndCreatedAcrossFrames(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_first","object":"response","created_at":123,"model":"upstream-model","status":"in_progress","output":[]}}`,
		`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_second","object":"response","created_at":456,"model":"upstream-model","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_freeze","output_index":0,"content_index":0,"delta":"Hi"}`,
		`{"type":"response.completed","sequence_number":3,"response":{"id":"resp_changed","object":"response","created_at":999,"model":"upstream-model","status":"completed","output":[{"id":"msg_freeze","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`,
	)
	body := runNativeResponsesSSE(t, ctx, "client-model", "upstream-model", map[string]string{"client-model": "upstream-model"}, upstreamBody)
	events := parseNativeSSE(t, body)
	if len(events) != 4 {
		t.Fatalf("event count=%d want 4 body=%s", len(events), body)
	}
	for _, idx := range []int{0, 1, 3} {
		payload := decodeNativeEvent(t, events[idx].data)
		resp, ok := payload["response"].(map[string]any)
		if !ok {
			t.Fatalf("event %d missing response: %#v", idx, payload)
		}
		if resp["id"] != "resp_first" || resp["created_at"] != float64(123) {
			t.Fatalf("event %d did not freeze first upstream id/created: %#v body=%s", idx, resp, body)
		}
	}
}

func TestNativeResponsesSSEEnvelopeFallbackWhenUpstreamOmitsIDAndCreated(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"object":"response","model":"upstream-model","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_missing","output_index":0,"content_index":0,"delta":"Hi"}`,
		`{"type":"response.completed","sequence_number":2,"response":{"id":"resp_late","object":"response","created_at":999,"model":"upstream-model","status":"completed","output":[{"id":"msg_missing","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hi","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`,
	)
	body := runNativeResponsesSSE(t, ctx, "client-model", "upstream-model", map[string]string{"client-model": "upstream-model"}, upstreamBody)
	events := parseNativeSSE(t, body)
	if len(events) != 3 {
		t.Fatalf("event count=%d want 3 body=%s", len(events), body)
	}
	created := decodeNativeEvent(t, events[0].data)
	completed := decodeNativeEvent(t, events[2].data)
	createdResp, ok := created["response"].(map[string]any)
	if !ok {
		t.Fatalf("created event missing response: %#v", created)
	}
	completedResp, ok := completed["response"].(map[string]any)
	if !ok {
		t.Fatalf("completed event missing response: %#v", completed)
	}
	createdID, _ := createdResp["id"].(string)
	createdAt, _ := createdResp["created_at"].(float64)
	if createdID == "" || createdAt <= 0 {
		t.Fatalf("missing upstream id/created must follow the frozen envelope fallback: %#v", createdResp)
	}
	if completedResp["id"] != createdID || completedResp["created_at"] != createdAt {
		t.Fatalf("later upstream id/created must stay frozen to the opener envelope: created=%#v completed=%#v body=%s", createdResp, completedResp, body)
	}
	if strings.Contains(body, "[DONE]") {
		t.Fatalf("native passthrough must not synthesize [DONE]: %s", body)
	}
}

func TestNativeResponsesSSENoOpProjectionIsByteExact(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	payloads := []string{
		`{"type":"response.created", "sequence_number":0, "response":{"id":"resp_same","object":"response","created_at":123,"model":"same-model","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta", "sequence_number":1, "delta":"exact"}`,
		`{"type":"response.completed", "sequence_number":2, "response":{"id":"resp_same","object":"response","created_at":123,"model":"same-model","status":"completed","output":[{"id":"msg_same","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"exact","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`,
	}
	body := runNativeResponsesSSE(t, ctx, "same-model", "same-model", nil, sseDataLines(payloads...))
	events := parseNativeSSE(t, body)
	if len(events) != len(payloads) {
		t.Fatalf("event count=%d want %d body=%s", len(events), len(payloads), body)
	}
	for i, want := range payloads {
		if events[i].data != want {
			t.Fatalf("event %d bytes drifted:\n got %s\nwant %s", i, events[i].data, want)
		}
	}
}
