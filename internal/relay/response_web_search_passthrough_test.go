package relay

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tmaxmax/go-sse"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	openaiInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

const (
	searchWireMeta = `"id":"resp_ref","object":"response","created_at":1797074104.0,"model":"muse-ember-1.1"`
	searchWireItem = `{"id":"ws_ref","type":"web_search_call","status":"completed",` +
		`"action":{"type":"search","query":"guide","sources":[{"type":"url","url":"https://upstream.example/guide"}]},` +
		`"results":[{"url":"https://upstream.example/guide","title":"Guide","score":0.75}]}`
	searchWireCitation = `{"type":"url_citation","url":"https://upstream.example/guide","title":"Guide","start_index":0,"end_index":5,"source_id":"s1"}`
	searchWirePart     = `{"type":"output_text","text":"Guide","annotations":[` + searchWireCitation + `]}`
	searchWireMessage  = `{"id":"msg_ref","type":"message","role":"assistant","status":"completed","content":[` + searchWirePart + `]}`
	searchWireResponse = `{` + searchWireMeta + `,"status":"completed","output":[` + searchWireItem + `,` + searchWireMessage +
		`],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`
)

// Decode the client wire independently: the adapter structs can ignore unknown fields.
func searchWireObject(t *testing.T, data string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(data), &obj); err != nil || obj == nil {
		t.Fatalf("decode object: %v, body=%s", err, data)
	}
	return obj
}

func checkSearchWireOutput(t *testing.T, response map[string]any) {
	t.Helper()
	items, _ := response["output"].([]any)
	if response["status"] != "completed" || len(items) != 2 || !reflect.DeepEqual(items[0], searchWireObject(t, searchWireItem)) {
		t.Fatalf("expected one complete search before one message: %#v", response)
	}
	// Forced SSE aggregation may mint its own message ID.
	msg, _ := items[1].(map[string]any)
	parts, _ := msg["content"].([]any)
	if msg["type"] != "message" || len(parts) != 1 || !reflect.DeepEqual(parts[0], searchWireObject(t, searchWirePart)) {
		t.Fatalf("expected text with exactly one intact citation: %#v", msg)
	}
}

func TestResponsesWebSearchPassthrough(t *testing.T) {
	upstream := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(searchWireResponse))}
	internal, err := (&openaiOutbound.ResponseOutbound{}).TransformResponse(t.Context(), upstream)
	if err != nil {
		t.Fatal(err)
	}
	body, err := (&openaiInbound.ResponseInbound{}).TransformResponse(t.Context(), internal)
	if err != nil {
		t.Fatal(err)
	}
	reply := searchWireObject(t, string(body))
	if reply["created_at"] != float64(1797074104) {
		t.Fatalf("lost floating-point created_at: %s", body)
	}
	checkSearchWireOutput(t, reply)
}

func TestResponsesWebSearchStreamPassthrough(t *testing.T) {
	const (
		created   = `{"type":"response.created","response":{` + searchWireMeta + `,"status":"in_progress","output":[]}}`
		searching = `{"type":"response.web_search_call.searching","item_id":"ws_ref","output_index":0}`
		message   = `{"type":"response.output_item.added","output_index":1,"item":{"id":"msg_ref","type":"message","role":"assistant","content":[]}}`
		text      = `{"type":"response.output_text.delta","item_id":"msg_ref","output_index":1,"content_index":0,"delta":"Guide"}`
		terminal  = `{"type":"response.done","response":` + searchWireResponse + `}`
	)
	for _, tc := range []struct {
		name   string
		events []string
		want   []string
	}{
		{
			name: "incremental",
			events: []string{
				created,
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"ws_ref","type":"web_search_call","status":"in_progress"}}`,
				`{"type":"response.web_search_call.in_progress","item_id":"ws_ref","output_index":0}`,
				searching,
				`{"type":"response.web_search_call.completed","item_id":"ws_ref","output_index":0}`,
				`{"type":"response.output_item.done","output_index":0,"item":` + searchWireItem + `}`,
				message, text,
				`{"type":"response.output_text.annotation.added","item_id":"msg_ref","output_index":1,"content_index":0,"annotation_index":0,"annotation":` + searchWireCitation + `}`,
				`{"type":"response.output_item.done","output_index":1,"item":` + searchWireMessage + `}`,
				terminal,
			},
			want: []string{"open", "in_progress", "searching", "completed", "result", "text", "citation", "part", "message", "terminal"},
		},
		{
			// A progress event is not a result. Both payloads first appear in response.done.
			name:   "progress_then_terminal_snapshot",
			events: []string{created, searching, message, text, terminal},
			want:   []string{"open", "searching", "text", "result", "citation", "part", "message", "terminal"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := "data: " + strings.Join(tc.events, "\n\ndata: ") + "\n\n"
			for _, aggregate := range []bool{false, true} {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				ra := &relayAttempt{relayRequest: &relayRequest{
					c:            c,
					inboundType:  inbound.InboundTypeOpenAIResponse,
					inAdapter:    &openaiInbound.ResponseInbound{},
					requestModel: "muse-ember-1.1",
				}}
				upstream := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(stream)),
				}
				out := &openaiOutbound.ResponseOutbound{}
				if aggregate {
					if err := ra.handleStreamResponseAsNonStream(c.Request.Context(), upstream, out, 0); err != nil {
						t.Fatal(err)
					}
					checkSearchWireOutput(t, searchWireObject(t, rec.Body.String()))
					continue
				}
				if err := ra.handleStreamResponse(c.Request.Context(), upstream, out); err != nil {
					t.Fatal(err)
				}
				checkSearchWireEvents(t, rec.Body, tc.want)
			}
		})
	}
}

func checkSearchWireEvents(t *testing.T, body io.Reader, want []string) {
	t.Helper()
	var got []string
	for event, err := range sse.Read(body, &sse.ReadConfig{MaxEventSize: maxSSEEventSize}) {
		if err != nil {
			t.Fatal(err)
		}
		if event.Data == "[DONE]" {
			continue
		}
		e := searchWireObject(t, event.Data)
		kind, _ := e["type"].(string)
		item, _ := e["item"].(map[string]any)
		switch kind {
		case "response.output_item.added":
			if item["type"] == "web_search_call" {
				if e["output_index"] != float64(0) || item["id"] != "ws_ref" {
					t.Fatal(event.Data)
				}
				got = append(got, "open")
			}
		case "response.web_search_call.in_progress", "response.web_search_call.searching", "response.web_search_call.completed":
			if e["output_index"] != float64(0) || e["item_id"] != "ws_ref" {
				t.Fatal(event.Data)
			}
			got = append(got, strings.TrimPrefix(kind, "response.web_search_call."))
		case "response.output_item.done":
			switch {
			case e["output_index"] == float64(0) && reflect.DeepEqual(item, searchWireObject(t, searchWireItem)):
				got = append(got, "result")
			case e["output_index"] == float64(1) && reflect.DeepEqual(item, searchWireObject(t, searchWireMessage)):
				got = append(got, "message")
			default:
				t.Fatalf("unexpected finalized item: %s", event.Data)
			}
		case "response.output_text.delta":
			if e["delta"] != "Guide" {
				t.Fatal(event.Data)
			}
			got = append(got, "text")
		case "response.output_text.annotation.added":
			if e["output_index"] != float64(1) || e["item_id"] != "msg_ref" || e["content_index"] != float64(0) ||
				e["annotation_index"] != float64(0) || !reflect.DeepEqual(e["annotation"], searchWireObject(t, searchWireCitation)) {
				t.Fatalf("citation changed or attached to wrong item: %s", event.Data)
			}
			got = append(got, "citation")
		case "response.content_part.done":
			if !reflect.DeepEqual(e["part"], searchWireObject(t, searchWirePart)) {
				t.Fatal(event.Data)
			}
			got = append(got, "part")
		case "response.completed":
			response, _ := e["response"].(map[string]any)
			checkSearchWireOutput(t, response)
			got = append(got, "terminal")
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("search lifecycle: got %v, want %v", got, want)
	}
}

func TestResponsesWebSearchChatIsolation(t *testing.T) {
	text := "Guide"
	msg := &model.Message{Role: "assistant", Content: model.MessageContent{Content: &text}}
	response := &model.InternalLLMResponse{Object: "chat.completion", Choices: []model.Choice{{Message: msg}}}
	chat := &openaiInbound.ChatInbound{}
	before, err := chat.TransformResponse(t.Context(), response)
	if err != nil {
		t.Fatal(err)
	}

	msg.ResponsesAnnotations = []json.RawMessage{json.RawMessage(searchWireCitation)}
	msg.ResponsesWebSearchItems = []json.RawMessage{json.RawMessage(searchWireItem)}
	msg.ResponsesWebSearchEvents = []model.ResponsesWebSearchEvent{{
		Type: "output_item.done", ItemID: "ws_ref", ItemRaw: json.RawMessage(searchWireItem),
	}}
	raw, err := json.Marshal(msg)
	if err != nil || string(raw) != `{"role":"assistant","content":"Guide"}` {
		t.Fatalf("Responses helpers leaked into message: %s, err=%v", raw, err)
	}
	after, err := chat.TransformResponse(t.Context(), response)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("Chat changed with Responses helpers: before=%s after=%s err=%v", before, after, err)
	}
}
