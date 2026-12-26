package relay

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

func writeAnthropicSSE(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, ev := range events {
		_, _ = io.WriteString(w, ev)
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func anthropicSSEMessageStart() string {
	return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_d4\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":0}}}\n\n"
}

func anthropicSSEText(text string) []string {
	return []string{
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + text + "\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
	}
}

func anthropicSSEMessageDelta(deltaJSON string) string {
	return "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":" + deltaJSON + ",\"usage\":{\"output_tokens\":1}}\n\n"
}

func anthropicSSEMessageStop() string {
	return "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
}

func anthropicNormalReply(w http.ResponseWriter) {
	events := []string{anthropicSSEMessageStart()}
	events = append(events, anthropicSSEText("OK")...)
	events = append(events, anthropicSSEMessageDelta(`{"stop_reason":"end_turn"}`), anthropicSSEMessageStop())
	writeAnthropicSSE(w, events...)
}

func TestMessagesTerminalRequiresRealMessageStopAndNoReplayAfterDelivery(t *testing.T) {
	t.Run("bare_eof_after_content_no_replay", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		broken := newMessagesCaptureUpstream(t, func(w http.ResponseWriter) {
			events := []string{anthropicSSEMessageStart()}
			events = append(events, anthropicSSEText("hi")...)
			events = append(events, anthropicSSEMessageDelta(`{"stop_reason":"end_turn"}`))
			writeAnthropicSSE(w, events...)
		})
		healthy := newMessagesCaptureUpstream(t, anthropicNormalReply)
		createMessagesD4Channel(t, broken.baseURL(), "claude-opus-5-5", nil)
		createMessagesD4Channel(t, healthy.baseURL(), "claude-opus-5-5", func(ch *dbmodel.Channel) { ch.Priority = 2; ch.Name += "-healthy" })

		body := `{"model":"claude-opus-5-5","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
		rec := doMessagesD4Request(t, body, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if broken.hitCount() != 1 || healthy.hitCount() != 0 {
			t.Fatalf("upstream hits broken=%d healthy=%d, want 1/0 (no replay after delivery)", broken.hitCount(), healthy.hitCount())
		}
		out := rec.Body.String()
		if strings.Count(out, `"text":"hi"`) != 1 {
			t.Fatalf("delivered content duplicated/missing: %s", out)
		}
		if !strings.Contains(out, "event: error") || !strings.Contains(out, "upstream stream ended before a terminal event") {
			t.Fatalf("missing in-band truncation failure: %s", out)
		}
		if strings.Contains(out, "message_stop") {
			t.Fatalf("bare EOF must not synthesize message_stop: %s", out)
		}
	})

	t.Run("error_event_does_not_complete", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		upstream := newMessagesCaptureUpstream(t, func(w http.ResponseWriter) {
			events := []string{anthropicSSEMessageStart()}
			events = append(events, anthropicSSEText("hi")...)
			events = append(events, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"boom\"}}\n\n")
			writeAnthropicSSE(w, events...)
		})
		createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
		body := `{"model":"claude-opus-5-5","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
		rec := doMessagesD4Request(t, body, nil)
		out := rec.Body.String()
		if upstream.hitCount() != 1 {
			t.Fatalf("upstream hits=%d, want 1", upstream.hitCount())
		}
		if strings.Contains(out, "message_stop") {
			t.Fatalf("error event must not become message_stop: %s", out)
		}
		if !strings.Contains(out, "event: error") {
			t.Fatalf("missing client error frame: %s", out)
		}
	})

	t.Run("normal_message_stop_completes", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		setupRelayChannelGateDB(t)
		upstream := newMessagesCaptureUpstream(t, anthropicNormalReply)
		createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
		body := `{"model":"claude-opus-5-5","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
		rec := doMessagesD4Request(t, body, nil)
		out := rec.Body.String()
		if rec.Code != http.StatusOK || upstream.hitCount() != 1 {
			t.Fatalf("status=%d hits=%d body=%s", rec.Code, upstream.hitCount(), out)
		}
		if !strings.Contains(out, "message_stop") || strings.Contains(out, "event: error") {
			t.Fatalf("normal message_stop path wrong: %s", out)
		}
	})

	t.Run("nonstream_aggregate_bare_eof_is_truncated", func(t *testing.T) {
		body := strings.Join(append(append([]string{anthropicSSEMessageStart()}, anthropicSSEText("hi")...),
			anthropicSSEMessageDelta(`{"stop_reason":"end_turn"}`)), "")
		ra, rec, err := runAnthropicStreamToNonStreamAttempt(t, body)
		var local *localRelayError
		if !errors.As(err, &local) || local.code != "moxia_upstream_stream_truncated" {
			t.Fatalf("expected truncation error, got %v body=%q", err, rec.Body.String())
		}
		if ra.outputIncompleteReason != dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal {
			t.Fatalf("missing incomplete reason: %q", ra.outputIncompleteReason)
		}
	})
}

func parseAnthropicClientSSE(t *testing.T, body string) map[string][]map[string]any {
	t.Helper()
	out := map[string][]map[string]any{}
	for _, block := range strings.Split(body, "\n\n") {
		var eventName, data string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event:"):
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data += strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		if data == "" || data == "[DONE]" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(data), &obj); err != nil {
			continue
		}
		if eventName == "" {
			if typ, _ := obj["type"].(string); typ != "" {
				eventName = typ
			}
		}
		out[eventName] = append(out[eventName], obj)
	}
	return out
}

func TestMessagesStopReasonSequenceAndNullFidelity(t *testing.T) {
	cases := []struct {
		name         string
		delta        string
		wantReason   any
		wantSequence any
		present      bool
	}{
		{"pause_turn", `{"stop_reason":"pause_turn"}`, "pause_turn", nil, false},
		{"refusal", `{"stop_reason":"refusal"}`, "refusal", nil, false},
		{"stop_sequence", `{"stop_reason":"stop_sequence","stop_sequence":"STOP"}`, "stop_sequence", "STOP", true},
		{"empty_string", `{"stop_reason":"stop_sequence","stop_sequence":""}`, "stop_sequence", "", true},
		{"explicit_null", `{"stop_reason":"end_turn","stop_sequence":null}`, "end_turn", nil, true},
		{"sequence_only", `{"stop_sequence":"STOP"}`, nil, "STOP", true},
		{"missing_stop", `{}`, nil, nil, false},
		{"normal_end_turn", `{"stop_reason":"end_turn"}`, "end_turn", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			setupRelayChannelGateDB(t)
			upstream := newMessagesCaptureUpstream(t, func(w http.ResponseWriter) {
				events := []string{anthropicSSEMessageStart()}
				events = append(events, anthropicSSEText("OK")...)
				events = append(events, anthropicSSEMessageDelta(tc.delta), anthropicSSEMessageStop())
				writeAnthropicSSE(w, events...)
			})
			createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
			body := `{"model":"claude-opus-5-5","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
			rec := doMessagesD4Request(t, body, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			events := parseAnthropicClientSSE(t, rec.Body.String())
			deltas := events["message_delta"]
			if len(deltas) != 1 {
				t.Fatalf("message_delta events=%d body=%s", len(deltas), rec.Body.String())
			}
			delta, _ := deltas[0]["delta"].(map[string]any)
			if delta == nil {
				t.Fatalf("message_delta missing delta object: %v", deltas[0])
			}
			gotReason, hasReason := delta["stop_reason"]
			if !hasReason || gotReason != tc.wantReason {
				t.Fatalf("stop_reason=%v (present=%v), want %v", gotReason, hasReason, tc.wantReason)
			}
			gotSeq, hasSeq := delta["stop_sequence"]
			if hasSeq != tc.present || gotSeq != tc.wantSequence {
				t.Fatalf("stop_sequence=%v (present=%v), want %v", gotSeq, hasSeq, tc.wantSequence)
			}
			if len(events["message_stop"]) != 1 {
				t.Fatalf("message_stop count=%d body=%s", len(events["message_stop"]), rec.Body.String())
			}
		})
	}
}

func TestMessagesNonStreamStopReasonSequenceFidelity(t *testing.T) {
	cases := []struct {
		name       string
		stopReason string
		stopSeq    string
	}{
		{"pause_turn", `"pause_turn"`, "null"},
		{"refusal", `"refusal"`, "null"},
		{"stop_sequence", `"stop_sequence"`, `"STOP"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			setupRelayChannelGateDB(t)
			upstream := newMessagesCaptureUpstream(t, func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"msg_ns","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"OK"}],"stop_reason":`+tc.stopReason+`,"stop_sequence":`+tc.stopSeq+`,"usage":{"input_tokens":1,"output_tokens":1}}`)
			})
			createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
			body := `{"model":"claude-opus-5-5","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"hi"}]}`
			rec := doMessagesD4Request(t, body, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var out struct {
				StopReason   *string `json:"stop_reason"`
				StopSequence *string `json:"stop_sequence"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode: %v body=%s", err, rec.Body.String())
			}
			wantReason := strings.Trim(tc.stopReason, `"`)
			if out.StopReason == nil || *out.StopReason != wantReason {
				t.Fatalf("stop_reason=%v, want %q", out.StopReason, wantReason)
			}
			if tc.stopSeq == "null" {
				if out.StopSequence != nil {
					t.Fatalf("stop_sequence=%q, want null", *out.StopSequence)
				}
			} else if out.StopSequence == nil || *out.StopSequence != strings.Trim(tc.stopSeq, `"`) {
				t.Fatalf("stop_sequence=%v, want %s", out.StopSequence, tc.stopSeq)
			}
		})
	}
}
