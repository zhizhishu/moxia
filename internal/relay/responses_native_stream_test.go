package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tmaxmax/go-sse"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

type nativeSSETestEvent struct {
	event string
	data  string
}

func parseNativeSSE(t *testing.T, body string) []nativeSSETestEvent {
	t.Helper()
	var events []nativeSSETestEvent
	for event, err := range sse.Read(strings.NewReader(body), &sse.ReadConfig{MaxEventSize: maxSSEEventSize}) {
		if err != nil {
			t.Fatalf("read SSE: %v body=%s", err, body)
		}
		events = append(events, nativeSSETestEvent{event: event.Type, data: event.Data})
	}
	return events
}

func runNativeResponsesSSE(t *testing.T, ctx context.Context, requestModel, upstreamModel string, mapping map[string]string, upstreamBody string) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, upstreamBody)
	}))
	t.Cleanup(upstream.Close)
	balancer.ResetRuntimeTelemetry()
	channel := dbmodel.Channel{
		Name:         "native-sse-" + strings.ReplaceAll(t.Name(), "/", "-"),
		Type:         outbound.OutboundTypeOpenAIResponse,
		Enabled:      true,
		Model:        upstreamModel,
		ModelMapping: mapping,
		Priority:     1,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "native-sse-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	balancer.ResetChannel(channel.ID)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"`+requestModel+`","stream":true,"input":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeOpenAIResponse, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func decodeNativeEvent(t *testing.T, data string) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		t.Fatalf("decode event %q: %v", data, err)
	}
	return payload
}

func sseDataLines(payloads ...string) string {
	var b strings.Builder
	for _, payload := range payloads {
		b.WriteString("data: ")
		b.WriteString(payload)
		b.WriteString("\n\n")
	}
	return b.String()
}

func TestNativeResponsesSSEPreservesEventsWithoutInProgress(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_native","object":"response","created_at":123,"model":"upstream-model","status":"in_progress","output":[],"custom_envelope":"keep"}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_native","type":"message","role":"assistant","status":"in_progress","phase":"commentary","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_native","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_native","output_index":0,"content_index":0,"delta":"Hello"}`,
		`{"type":"response.output_text.done","sequence_number":4,"item_id":"msg_native","output_index":0,"content_index":0,"text":"Hello"}`,
		`{"type":"response.content_part.done","sequence_number":5,"item_id":"msg_native","output_index":0,"content_index":0,"part":{"type":"output_text","text":"Hello","annotations":[]}}`,
		`{"type":"response.output_item.done","sequence_number":6,"output_index":0,"item":{"id":"msg_native","type":"message","role":"assistant","status":"completed","phase":"commentary","content":[{"type":"output_text","text":"Hello","annotations":[]}]}}`,
		`{"type":"response.completed","sequence_number":7,"response":{"id":"resp_native","object":"response","created_at":123,"model":"upstream-model","status":"completed","output":[{"id":"msg_native","type":"message","role":"assistant","status":"completed","phase":"commentary","content":[{"type":"output_text","text":"Hello","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3},"custom_envelope":"keep"}}`,
	)
	body := runNativeResponsesSSE(t, ctx, "client-model", "upstream-model", map[string]string{"client-model": "upstream-model"}, upstreamBody)
	events := parseNativeSSE(t, body)
	wantTypes := []string{
		"response.created", "response.output_item.added", "response.content_part.added",
		"response.output_text.delta", "response.output_text.done", "response.content_part.done",
		"response.output_item.done", "response.completed",
	}
	if len(events) != len(wantTypes) {
		t.Fatalf("event count=%d want %d body=%s", len(events), len(wantTypes), body)
	}
	for i, want := range wantTypes {
		payload := decodeNativeEvent(t, events[i].data)
		if payload["type"] != want {
			t.Fatalf("event %d type=%v want %q body=%s", i, payload["type"], want, body)
		}
		if payload["sequence_number"] != float64(i) {
			t.Fatalf("event %d sequence_number=%v want %d", i, payload["sequence_number"], i)
		}
	}
	if strings.Contains(body, "response.in_progress") || strings.Contains(body, "[DONE]") {
		t.Fatalf("native stream added in_progress or [DONE]: %s", body)
	}
	created := decodeNativeEvent(t, events[0].data)
	createdResp := created["response"].(map[string]any)
	if createdResp["model"] != "client-model" || createdResp["custom_envelope"] != "keep" {
		t.Fatalf("created projection/fields drifted: %#v", createdResp)
	}
	added := decodeNativeEvent(t, events[1].data)
	item := added["item"].(map[string]any)
	if item["phase"] != "commentary" || item["id"] != "msg_native" {
		t.Fatalf("message item fields drifted: %#v", item)
	}
	completed := decodeNativeEvent(t, events[7].data)
	completedResp := completed["response"].(map[string]any)
	if completedResp["model"] != "client-model" || completedResp["custom_envelope"] != "keep" {
		t.Fatalf("completed projection/fields drifted: %#v", completedResp)
	}
	usage := completedResp["usage"].(map[string]any)
	if usage["total_tokens"] != float64(3) {
		t.Fatalf("usage lost: %#v", usage)
	}
}

func TestNativeResponsesSSEPreservesInProgressAndSingleDone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstreamBody := "event: response.created\n" + sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_keep","object":"response","created_at":123,"model":"native-model","status":"in_progress","output":[]}}`,
	) + sseDataLines(
		`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_keep","object":"response","created_at":123,"model":"native-model","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":2,"delta":"OK"}`,
		`{"type":"response.completed","sequence_number":3,"response":{"id":"resp_keep","object":"response","created_at":123,"model":"native-model","status":"completed","output":[{"id":"msg_keep","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`,
		`[DONE]`,
	)
	body := runNativeResponsesSSE(t, ctx, "native-model", "native-model", nil, upstreamBody)
	events := parseNativeSSE(t, body)
	if len(events) != 5 {
		t.Fatalf("event count=%d want 5 body=%s", len(events), body)
	}
	want := []string{"response.created", "response.in_progress", "response.output_text.delta", "response.completed", "[DONE]"}
	for i, wantType := range want {
		if wantType == "[DONE]" {
			if strings.TrimSpace(events[i].data) != "[DONE]" {
				t.Fatalf("event %d data=%q want [DONE]", i, events[i].data)
			}
			continue
		}
		if got := decodeNativeEvent(t, events[i].data)["type"]; got != wantType {
			t.Fatalf("event %d type=%v want %q body=%s", i, got, wantType, body)
		}
	}
	if events[0].event != "response.created" {
		t.Fatalf("upstream SSE event name dropped: %#v", events[0])
	}
	if strings.Count(body, "response.in_progress") != 1 || strings.Count(body, "[DONE]") != 1 {
		t.Fatalf("in_progress or DONE duplicated: %s", body)
	}
}

func TestNativeResponsesSSEPreservesToolLifecycleWithoutExtraDone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_tool_native","object":"response","created_at":123,"model":"native-tool","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_native","type":"function_call","call_id":"call_native","name":"lookup","namespace":"ns_alpha","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","sequence_number":2,"item_id":"fc_native","output_index":0,"delta":"{\"id\":\"a\"}"}`,
		`{"type":"response.function_call_arguments.done","sequence_number":3,"item_id":"fc_native","output_index":0,"arguments":"{\"id\":\"a\"}"}`,
		`{"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"id":"fc_native","type":"function_call","call_id":"call_native","name":"lookup","namespace":"ns_alpha","arguments":"{\"id\":\"a\"}","status":"completed"}}`,
		`{"type":"response.completed","sequence_number":5,"response":{"id":"resp_tool_native","object":"response","created_at":123,"model":"native-tool","status":"completed","output":[{"id":"fc_native","type":"function_call","call_id":"call_native","name":"lookup","namespace":"ns_alpha","arguments":"{\"id\":\"a\"}","status":"completed"}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`,
	)
	body := runNativeResponsesSSE(t, ctx, "native-tool", "native-tool", nil, upstreamBody)
	events := parseNativeSSE(t, body)
	if len(events) != 6 {
		t.Fatalf("event count=%d want 6 body=%s", len(events), body)
	}
	if strings.Contains(body, "[DONE]") || strings.Contains(body, "response.in_progress") {
		t.Fatalf("tool stream synthesized in_progress or DONE: %s", body)
	}
	added := decodeNativeEvent(t, events[1].data)
	if added["item"].(map[string]any)["namespace"] != "ns_alpha" {
		t.Fatalf("tool namespace lost: %#v", added)
	}
	done := decodeNativeEvent(t, events[4].data)
	if done["item"].(map[string]any)["arguments"] != `{"id":"a"}` {
		t.Fatalf("tool done arguments lost: %#v", done)
	}
	if strings.Count(body, "response.output_item.done") != 1 || strings.Count(body, "response.function_call_arguments.done") != 1 {
		t.Fatalf("tool lifecycle duplicated: %s", body)
	}
	completed := decodeNativeEvent(t, events[5].data)
	output := completed["response"].(map[string]any)["output"].([]any)
	if len(output) != 1 || output[0].(map[string]any)["namespace"] != "ns_alpha" {
		t.Fatalf("completed tool output drifted: %#v", completed)
	}
}

func TestNativeResponsesSSEKeepsErrorAndTruncationProtection(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("upstream-failed-event", func(t *testing.T) {
		ctx := setupRelayErrorDB(t)
		upstreamBody := sseDataLines(
			`{"type":"response.created","response":{"id":"resp_err","object":"response","created_at":123,"model":"native-err","status":"in_progress","output":[]}}`,
			`{"type":"response.output_text.delta","delta":"partial"}`,
			`{"type":"response.failed","response":{"id":"resp_err","status":"failed","error":{"code":"server_error","message":"SECRET-UPSTREAM-DETAIL"}}}`,
		)
		body := runNativeResponsesSSE(t, ctx, "native-err", "native-err", nil, upstreamBody)
		if !strings.Contains(body, "response.failed") || !strings.Contains(body, `"error"`) {
			t.Fatalf("expected protected failure frame, got %s", body)
		}
		if strings.Contains(body, "SECRET-UPSTREAM-DETAIL") || strings.Contains(body, "response.completed") {
			t.Fatalf("error leaked raw detail or fake completion: %s", body)
		}
		if strings.Count(body, "partial") != 1 {
			t.Fatalf("partial content duplicated/lost: %s", body)
		}
	})

	t.Run("truncated-stream", func(t *testing.T) {
		ctx := setupRelayErrorDB(t)
		upstreamBody := sseDataLines(
			`{"type":"response.created","response":{"id":"resp_trunc","object":"response","created_at":123,"model":"native-trunc","status":"in_progress","output":[]}}`,
			`{"type":"response.output_text.delta","delta":"partial"}`,
		)
		body := runNativeResponsesSSE(t, ctx, "native-trunc", "native-trunc", nil, upstreamBody)
		if !strings.Contains(body, "response.failed") || !strings.Contains(body, "moxia_upstream_stream_truncated") {
			t.Fatalf("expected truncated failure frame, got %s", body)
		}
		if strings.Contains(body, "response.completed") {
			t.Fatalf("truncated stream must not synthesize completion: %s", body)
		}
		if strings.Count(body, "partial") != 1 {
			t.Fatalf("partial content duplicated/lost: %s", body)
		}
	})
}

func TestNativeResponsesSSEFallbackFromDisallowedEventContinuesProtectedStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Run("keeps-later-content-and-web-search", func(t *testing.T) {
		ctx := setupRelayErrorDB(t)
		upstreamBody := sseDataLines(
			`{"type":"response.created","sequence_number":0,"response":{"id":"resp_disallow","object":"response","created_at":123,"model":"native-disallow","status":"in_progress","output":[]}}`,
			`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_disallow","output_index":0,"content_index":0,"delta":"A"}`,
			`{"type":"response.output_item.added","sequence_number":2,"output_index":1,"item":{"id":"ws_disallow","type":"web_search_call","status":"in_progress"}}`,
			`{"type":"response.web_search_call.in_progress","sequence_number":3,"item_id":"ws_disallow","output_index":1}`,
			`{"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_disallow","output_index":0,"content_index":0,"delta":"B"}`,
			`{"type":"response.completed","sequence_number":5,"response":{"id":"resp_disallow","object":"response","created_at":123,"model":"native-disallow","status":"completed","output":[{"id":"msg_disallow","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"AB","annotations":[]}]},{"id":"ws_disallow","type":"web_search_call","status":"completed"}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":4}}}`,
		)
		body := runNativeResponsesSSE(t, ctx, "native-disallow", "native-disallow", nil, upstreamBody)
		events := parseNativeSSE(t, body)
		var deltas []string
		completed := 0
		webSearch := 0
		doneCount := 0
		for _, ev := range events {
			if strings.TrimSpace(ev.data) == "[DONE]" {
				doneCount++
				continue
			}
			payload := decodeNativeEvent(t, ev.data)
			switch payload["type"] {
			case "response.output_text.delta":
				deltas = append(deltas, payload["delta"].(string))
			case "response.completed":
				completed++
			case "response.output_item.added":
				if item, _ := payload["item"].(map[string]any); item != nil && item["type"] == "web_search_call" {
					webSearch++
				}
			case "response.web_search_call.in_progress":
				webSearch++
			}
		}
		if doneCount != 1 {
			t.Fatalf("protected fallback must close with one [DONE] sentinel, got %d body=%s", doneCount, body)
		}
		if strings.Join(deltas, "") != "AB" {
			t.Fatalf("fallback after disallowed event lost content: deltas=%v body=%s", deltas, body)
		}
		if completed != 1 {
			t.Fatalf("fallback completed count=%d want 1 body=%s", completed, body)
		}
		if webSearch == 0 {
			t.Fatalf("disallowed web search event was dropped: %s", body)
		}
		if strings.Count(body, `"type":"response.created"`) != 1 {
			t.Fatalf("fallback duplicated opener: %s", body)
		}
	})

	t.Run("keeps-unified-error-protection", func(t *testing.T) {
		ctx := setupRelayErrorDB(t)
		upstreamBody := sseDataLines(
			`{"type":"response.created","sequence_number":0,"response":{"id":"resp_disallow_err","object":"response","created_at":123,"model":"native-disallow","status":"in_progress","output":[]}}`,
			`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_disallow_err","output_index":0,"content_index":0,"delta":"partial"}`,
			`{"type":"response.output_item.added","sequence_number":2,"output_index":1,"item":{"id":"ws_disallow_err","type":"web_search_call","status":"in_progress"}}`,
			`{"type":"response.failed","response":{"id":"resp_disallow_err","status":"failed","error":{"code":"server_error","message":"SECRET-DISALLOWED-DETAIL"}}}`,
		)
		body := runNativeResponsesSSE(t, ctx, "native-disallow", "native-disallow", nil, upstreamBody)
		if strings.Contains(body, "SECRET-DISALLOWED-DETAIL") {
			t.Fatalf("fallback leaked raw upstream error: %s", body)
		}
		if strings.Count(body, `"type":"response.failed"`) != 1 || !strings.Contains(body, "upstream_error") {
			t.Fatalf("expected one unified failure frame: %s", body)
		}
		events := parseNativeSSE(t, body)
		var deltas []string
		completed := 0
		doneCount := 0
		for _, ev := range events {
			if strings.TrimSpace(ev.data) == "[DONE]" {
				doneCount++
				continue
			}
			payload := decodeNativeEvent(t, ev.data)
			switch payload["type"] {
			case "response.output_text.delta":
				deltas = append(deltas, payload["delta"].(string))
			case "response.completed":
				completed++
			}
		}
		if len(deltas) != 1 || strings.Join(deltas, "") != "partial" || completed != 0 {
			t.Fatalf("fallback lost partial content or faked completion: deltas=%v completed=%d body=%s", deltas, completed, body)
		}
		if doneCount != 1 {
			t.Fatalf("protected failure frame must close with one [DONE] sentinel, got %d body=%s", doneCount, body)
		}
	})
}

func TestNativeResponsesSSEFallbackAfterDeltaKeepsLaterDeltas(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_fb","object":"response","created_at":123,"model":"native-fb","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_fb","type":"message","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_fb","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_fb","output_index":0,"content_index":0,"delta":"A"}`,
		`{"type":"response.queued","sequence_number":4}`,
		`{"type":"response.output_text.delta","sequence_number":5,"item_id":"msg_fb","output_index":0,"content_index":0,"delta":"B"}`,
		`{"type":"response.output_text.done","sequence_number":6,"item_id":"msg_fb","output_index":0,"content_index":0,"text":"AB"}`,
		`{"type":"response.content_part.done","sequence_number":7,"item_id":"msg_fb","output_index":0,"content_index":0,"part":{"type":"output_text","text":"AB","annotations":[]}}`,
		`{"type":"response.output_item.done","sequence_number":8,"output_index":0,"item":{"id":"msg_fb","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"AB","annotations":[]}]}}`,
		`{"type":"response.completed","sequence_number":9,"response":{"id":"resp_fb","object":"response","created_at":123,"model":"native-fb","status":"completed","output":[{"id":"msg_fb","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"AB","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`,
	)
	body := runNativeResponsesSSE(t, ctx, "native-fb", "native-fb", nil, upstreamBody)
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
			delta, _ := payload["delta"].(string)
			deltas = append(deltas, delta)
		}
	}
	if doneCount != 1 {
		t.Fatalf("protected fallback must close with one [DONE] sentinel, got %d body=%s", doneCount, body)
	}
	if strings.Join(deltas, "") != "AB" {
		t.Fatalf("fallback after native delta lost tokens: deltas=%v body=%s", deltas, body)
	}
	if strings.Count(body, `"type":"response.completed"`) != 1 {
		t.Fatalf("fallback duplicated terminal event: %s", body)
	}
}
