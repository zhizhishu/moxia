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

type r1RelaySSEEvent struct {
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
		Status string `json:"status"`
		Output []struct {
			ID               string `json:"id"`
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
			Content          []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	} `json:"response"`
}

func parseR1RelaySSE(t *testing.T, raw string) []r1RelaySSEEvent {
	t.Helper()
	var events []r1RelaySSEEvent
	for _, block := range strings.Split(raw, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" || strings.HasPrefix(block, "event:") {
			continue
		}
		if !strings.HasPrefix(block, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(block, "data: ")
		if strings.TrimSpace(payload) == "[DONE]" {
			continue
		}
		var ev r1RelaySSEEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			t.Fatalf("decode relay SSE payload %q: %v", payload, err)
		}
		events = append(events, ev)
	}
	return events
}

func TestWave3R1CompactionHandlerStreamingSSEBytes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r1-compaction-stream-model"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_r1_relay_stream","object":"response","created_at":1,"model":"` + modelName + `","status":"in_progress","output":[]}}`,
			`data: {"type":"response.metadata","response":{"id":"resp_r1_relay_stream"}}`,
			`data: {"type":"response.completed","response":{"id":"resp_r1_relay_stream","object":"response","created_at":1,"model":"` + modelName + `","status":"completed","output":[` +
				`{"id":"msg_r1_relay_A","type":"message","role":"assistant","content":[{"type":"output_text","text":"A"}]},` +
				`{"id":"cmp_r1_relay_mid","type":"compaction","encrypted_content":"gAAAA_r1_relay_mid"},` +
				`{"id":"msg_r1_relay_B","type":"message","role":"assistant","content":[{"type":"output_text","text":"B"}]}` +
				`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			`data: [DONE]`,
			"",
		}, "\n\n"))
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-r1-compaction-stream", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","stream":true,"input":"hi"}`, nil, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	events := parseR1RelaySSE(t, raw)
	var lifecycle []string
	var deltas = map[int]string{}
	var terminal *r1RelaySSEEvent
	for _, ev := range events {
		switch ev.Type {
		case "response.output_item.added":
			if ev.Item == nil || ev.OutputIndex == nil {
				t.Fatalf("added missing item/output_index: %+v", ev)
			}
			lifecycle = append(lifecycle, fmt.Sprintf("added:%s:%s:%d", ev.Item.Type, ev.Item.ID, *ev.OutputIndex))
		case "response.output_item.done":
			if ev.Item == nil || ev.OutputIndex == nil {
				t.Fatalf("done missing item/output_index: %+v", ev)
			}
			lifecycle = append(lifecycle, fmt.Sprintf("done:%s:%s:%d", ev.Item.Type, ev.Item.ID, *ev.OutputIndex))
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
	want := []string{
		"added:message:msg_r1_relay_A:0",
		"done:message:msg_r1_relay_A:0",
		"added:compaction:cmp_r1_relay_mid:1",
		"done:compaction:cmp_r1_relay_mid:1",
		"added:message:msg_r1_relay_B:2",
		"done:message:msg_r1_relay_B:2",
	}
	if strings.Join(lifecycle, "|") != strings.Join(want, "|") {
		t.Fatalf("relay SSE lifecycle drifted:\n got=%v\nwant=%v\nraw=%s", lifecycle, want, raw)
	}
	if deltas[0] != "A" || deltas[2] != "B" || len(deltas) != 2 {
		t.Fatalf("relay SSE text deltas drifted: %#v\nraw=%s", deltas, raw)
	}
	if terminal == nil || terminal.Response == nil || len(terminal.Response.Output) != 3 ||
		terminal.Response.Output[0].ID != "msg_r1_relay_A" ||
		terminal.Response.Output[1].ID != "cmp_r1_relay_mid" ||
		terminal.Response.Output[1].EncryptedContent != "gAAAA_r1_relay_mid" ||
		terminal.Response.Output[2].ID != "msg_r1_relay_B" {
		t.Fatalf("relay terminal output drifted: %+v\nraw=%s", terminal, raw)
	}
}

func TestWave3R1CompactionHandlerNonStreamJSONKeepsStreamedMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r1-compaction-nonstream-model"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_r1_relay_nonstream","object":"response","created_at":1,"model":"` + modelName + `","status":"in_progress","output":[]}}`,
			`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_r1_relay_streamed_A","delta":"A"}`,
			`data: {"type":"response.completed","response":{"id":"resp_r1_relay_nonstream","object":"response","created_at":1,"model":"` + modelName + `","status":"completed","output":[` +
				`{"id":"cmp_r1_relay_sparse","type":"compaction","encrypted_content":"gAAAA_r1_relay_sparse"}` +
				`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			`data: [DONE]`,
			"",
		}, "\n\n"))
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-r1-compaction-nonstream", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","stream":false,"input":"hi"}`, nil, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var decoded struct {
		Output []struct {
			ID               string `json:"id"`
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
			Content          []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode relay JSON: %v body=%s", err, rec.Body.String())
	}
	if len(decoded.Output) != 2 ||
		decoded.Output[0].Type != "message" || decoded.Output[0].Content[0].Text != "A" ||
		decoded.Output[1].Type != "compaction" || decoded.Output[1].EncryptedContent != "gAAAA_r1_relay_sparse" {
		t.Fatalf("relay non-stream aggregation lost streamed A or order: %s", rec.Body.String())
	}
}
