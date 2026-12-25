package relay

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

type t1RelaySSEItem struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	EncryptedContent string `json:"encrypted_content"`
	Content          []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type t1RelaySSEEvent struct {
	Type        string `json:"type"`
	OutputIndex *int   `json:"output_index"`
	Delta       string `json:"delta"`
	Item        *struct {
		ID               string `json:"id"`
		Type             string `json:"type"`
		EncryptedContent string `json:"encrypted_content"`
		Content          []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"item"`
	Response *struct {
		Status string           `json:"status"`
		Output []t1RelaySSEItem `json:"output"`
	} `json:"response"`
}

func t1ParseRelaySSE(t *testing.T, raw string) ([]t1RelaySSEEvent, int) {
	t.Helper()
	var events []t1RelaySSEEvent
	doneCount := 0
	for _, block := range strings.Split(raw, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" || strings.HasPrefix(block, "event:") {
			continue
		}
		if !strings.HasPrefix(block, "data: ") {
			t.Fatalf("unexpected relay SSE block: %q", block)
		}
		payload := strings.TrimPrefix(block, "data: ")
		if strings.TrimSpace(payload) == "[DONE]" {
			doneCount++
			continue
		}
		var ev t1RelaySSEEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			t.Fatalf("decode relay SSE payload %q: %v", payload, err)
		}
		events = append(events, ev)
	}
	return events, doneCount
}

func t1RelayMixedTerminalUpstream(modelName string) string {
	return strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_t1_relay_mixed","object":"response","created_at":1,"model":"` + modelName + `","status":"in_progress","output":[]}}`,
		`data: {"type":"response.metadata","response":{"id":"resp_t1_relay_mixed"}}`,
		`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_t1_relay_A","delta":"A"}`,
		`data: {"type":"response.completed","response":{"id":"resp_t1_relay_mixed","object":"response","created_at":1,"model":"` + modelName + `","status":"completed","output":[` +
			`{"id":"msg_t1_relay_A","type":"message","role":"assistant","content":[{"type":"output_text","text":"A"}]},` +
			`{"id":"cmp_t1_relay_C","type":"compaction","encrypted_content":"gAAAA_t1_relay_C"},` +
			`{"id":"msg_t1_relay_B","type":"message","role":"assistant","content":[{"type":"output_text","text":"B"}]}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
		`data: [DONE]`,
		"",
	}, "\n\n")
}

func TestWave3R1T1HandlerMixedStrictSupersetTerminalSSEWithDone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r1-t1-mixed-stream-model"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, t1RelayMixedTerminalUpstream(modelName))
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-r1-t1-mixed-stream", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","stream":true,"input":"hi"}`, nil, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	if !strings.HasSuffix(raw, "data: [DONE]\n\n") {
		t.Fatalf("relay SSE wire missing terminal [DONE]: %q", raw)
	}
	events, doneCount := t1ParseRelaySSE(t, raw)
	if doneCount != 1 {
		t.Fatalf("relay SSE [DONE] count=%d want 1 raw=%s", doneCount, raw)
	}
	var lifecycle []string
	var deltas = map[int]string{}
	var terminal *t1RelaySSEEvent
	for _, ev := range events {
		switch ev.Type {
		case "response.output_item.added", "response.output_item.done":
			if ev.Item == nil || ev.OutputIndex == nil {
				t.Fatalf("%s missing item/output_index: %+v", ev.Type, ev)
			}
			lifecycle = append(lifecycle, fmt.Sprintf("%s:%s:%s:%d", strings.TrimPrefix(ev.Type, "response."), ev.Item.Type, ev.Item.ID, *ev.OutputIndex))
		case "response.output_text.delta":
			if ev.OutputIndex == nil {
				t.Fatalf("delta missing output_index: %+v", ev)
			}
			deltas[*ev.OutputIndex] += ev.Delta
		case "response.completed":
			copied := ev
			terminal = &copied
		}
	}
	wantLifecycle := []string{
		"output_item.added:message:msg_t1_relay_A:0",
		"output_item.done:message:msg_t1_relay_A:0",
		"output_item.added:compaction:cmp_t1_relay_C:1",
		"output_item.done:compaction:cmp_t1_relay_C:1",
		"output_item.added:message:msg_t1_relay_B:2",
		"output_item.done:message:msg_t1_relay_B:2",
	}
	if strings.Join(lifecycle, "|") != strings.Join(wantLifecycle, "|") {
		t.Fatalf("relay mixed terminal SSE lifecycle drifted:\n got=%v\nwant=%v\nraw=%s", lifecycle, wantLifecycle, raw)
	}
	if deltas[0] != "A" || deltas[2] != "B" || len(deltas) != 2 {
		t.Fatalf("relay mixed terminal SSE deltas drifted: %#v raw=%s", deltas, raw)
	}
	if terminal == nil || terminal.Response == nil || len(terminal.Response.Output) != 3 {
		t.Fatalf("relay mixed terminal missing output: %+v raw=%s", terminal, raw)
	}
	if terminal.Response.Output[0].ID != "msg_t1_relay_A" ||
		terminal.Response.Output[1].ID != "cmp_t1_relay_C" || terminal.Response.Output[1].EncryptedContent != "gAAAA_t1_relay_C" ||
		terminal.Response.Output[2].ID != "msg_t1_relay_B" || terminal.Response.Output[2].Content[0].Text != "B" {
		t.Fatalf("relay mixed terminal output order/content drifted: %+v raw=%s", terminal.Response.Output, raw)
	}
}

func TestWave3R1T1HandlerMixedStrictSupersetTerminalForcedAggregateJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r1-t1-mixed-json-model"
	upstreamBody := t1RelayMixedTerminalUpstream(modelName)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, upstreamBody)
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-r1-t1-mixed-json", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","stream":false,"input":"hi"}`, nil, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var decoded struct {
		Output []t1RelaySSEItem `json:"output"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode forced aggregate JSON: %v body=%s", err, rec.Body.String())
	}
	if len(decoded.Output) != 3 {
		t.Fatalf("forced aggregate output count=%d want 3: %s", len(decoded.Output), rec.Body.String())
	}
	if decoded.Output[0].Type != "message" || decoded.Output[0].ID != "msg_t1_relay_A" || decoded.Output[0].Content[0].Text != "A" ||
		decoded.Output[1].Type != "compaction" || decoded.Output[1].ID != "cmp_t1_relay_C" || decoded.Output[1].EncryptedContent != "gAAAA_t1_relay_C" ||
		decoded.Output[2].Type != "message" || decoded.Output[2].ID != "msg_t1_relay_B" || decoded.Output[2].Content[0].Text != "B" {
		t.Fatalf("forced aggregate output order/content drifted: %s", rec.Body.String())
	}
}
