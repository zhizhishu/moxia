package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

const (
	searchStart = `{"type":"web_search_call","id":"ws_1","status":"in_progress"}`
	searchFinal = `{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"q","sources":[{"url":"https://upstream.example/a"}]},"results":[{"rank":9007199254740993,"text":"hit"}]}`
	searchCite  = `{"type":"url_citation","start_index":0,"end_index":3,"url":"https://upstream.example/a","title":"A","extra":{"k":1}}`
	searchNest  = `{"type":"url_citation","url_citation":{"url":"https://upstream.example/b","title":"B"},"more":true}`
	searchMsg   = `{"type":"message","id":"msg_1","content":[{"type":"output_text","text":"abc","annotations":[` + searchCite + `]}]}`
	searchText  = `{"type":"response.output_text.delta","delta":"abc"}`
	searchAdded = `{"type":"response.output_text.annotation.added","item_id":"msg_1","annotation_index":0,"annotation":` + searchCite + `}`
	searchDone  = `{"type":"response.output_item.done","output_index":1,"item":` + searchFinal + `}`
	searchEnd   = `{"type":"response.completed","response":{"status":"completed","output":[` + searchFinal + `,` + searchMsg + `]}}`
)

func searchChunk(t *testing.T, o *ResponseOutbound, data string) *model.InternalLLMResponse {
	t.Helper()
	chunk, err := o.TransformStream(context.Background(), []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return chunk
}

func searchDelta(t *testing.T, o *ResponseOutbound, data string) *model.Message {
	t.Helper()
	chunk := searchChunk(t, o, data)
	if chunk == nil || len(chunk.Choices) != 1 || chunk.Choices[0].Delta == nil {
		t.Fatalf("missing delta for %s: %+v", data, chunk)
	}
	return chunk.Choices[0].Delta
}

func TestResponseWebSearchNonStream(t *testing.T) {
	body := `{"status":"completed","output":[` + searchFinal + `,
		{"type":"message","content":[
			{"type":"output_text","text":"abc","annotations":[null, ` + searchCite + `]},
			{"type":"output_text","text":"def","annotations":[` + searchNest + `]}
		]}]}`
	resp, err := (&ResponseOutbound{}).TransformResponse(context.Background(), &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
	})
	if err != nil {
		t.Fatal(err)
	}
	choice := resp.Choices[0]
	msg := choice.Message
	if choice.FinishReason == nil || *choice.FinishReason != "stop" || len(msg.ToolCalls) != 0 ||
		msg.Content.Content == nil || *msg.Content.Content != "abcdef" {
		t.Fatalf("search must not become a function call: %+v", choice)
	}
	if items := msg.ResponsesWebSearchItems; len(items) != 1 || string(items[0]) != searchFinal {
		t.Fatalf("lost action, sources or results: %s", items)
	}
	if a := msg.ResponsesAnnotations; len(a) != 2 || string(a[0]) != searchCite || string(a[1]) != searchNest {
		t.Fatalf("lost annotations: %s", a)
	}
}

func TestResponseWebSearchRawCopies(t *testing.T) {
	var item ResponsesItem
	input := []byte(strings.ReplaceAll(searchFinal, `,"`, `,  "`))
	if err := json.Unmarshal(input, &item); err != nil {
		t.Fatal(err)
	}
	clear(input)
	raw := extractResponsesWebSearchItemRaw(item)
	if string(raw) != searchFinal || item.Arguments != item.Action || !strings.HasPrefix(item.Action, `{"type":"search"`) {
		t.Fatalf("raw or action compatibility: %s / %q / %q", raw, item.Action, item.Arguments)
	}
	raw[0] = '!'
	if string(item.Raw) != searchFinal {
		t.Fatal("helper aliased the original item")
	}
	var annotation ResponsesAnnotation
	if err := json.Unmarshal([]byte(searchCite), &annotation); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(annotation)
	if err != nil || annotation.Title == nil || *annotation.Title != "A" || string(got) != searchCite {
		t.Fatalf("typed annotation + extensions: %s (%v)", got, err)
	}
}

func TestResponseWebSearchStream(t *testing.T) {
	o := &ResponseOutbound{}
	for _, step := range []struct{ data, kind, raw string }{
		{`{"type":"response.output_item.added","output_index":1,"item":` + searchStart + `}`, "output_item.added", searchStart},
		{`{"type":"response.web_search_call.in_progress","item_id":"ws_1","output_index":1}`, "response.web_search_call.in_progress", ""},
		{`{"type":"response.web_search_call.searching","item_id":"ws_1","output_index":1}`, "response.web_search_call.searching", ""},
		{`{"type":"response.web_search_call.completed","item_id":"ws_1","output_index":1}`, "response.web_search_call.completed", ""},
		{searchDone, "output_item.done", searchFinal},
	} {
		msg := searchDelta(t, o, step.data)
		if len(msg.ResponsesWebSearchEvents) != 1 || len(msg.ToolCalls) != 0 {
			t.Fatalf("wrong event payload: %+v", msg)
		}
		ev := msg.ResponsesWebSearchEvents[0]
		if ev.Type != step.kind || ev.OutputIndex != 1 || ev.ItemID != "ws_1" || string(ev.ItemRaw) != step.raw {
			t.Fatalf("wrong search event: %+v", ev)
		}
		if step.kind == "output_item.done" {
			if items := msg.ResponsesWebSearchItems; len(items) != 1 || string(items[0]) != searchFinal {
				t.Fatalf("missing finalized item: %s", items)
			}
		} else if len(msg.ResponsesWebSearchItems) != 0 {
			t.Fatal("partial progress is not a finalized item")
		}
	}
	if searchChunk(t, o, searchDone) != nil {
		t.Fatal("duplicate item.done")
	}
	searchDelta(t, o, searchText)
	msg := searchDelta(t, o, searchAdded)
	if a := msg.ResponsesAnnotations; len(a) != 1 || string(a[0]) != searchCite || msg.ResponsesItemID == nil || *msg.ResponsesItemID != "msg_1" {
		t.Fatalf("wrong annotation delta: %+v", msg)
	}
	done := searchDelta(t, o, `{"type":"response.output_item.done","item":`+searchMsg+`}`)
	if len(done.ResponsesAnnotations) != 0 || done.ResponsesItemID == nil {
		t.Fatalf("duplicate annotations or missing id: %+v", done)
	}
	end := searchChunk(t, o, searchEnd).Choices[0]
	if end.Delta != nil || end.FinishReason == nil || *end.FinishReason != "stop" {
		t.Fatalf("terminal repeated streamed metadata or changed finish: %+v", end)
	}
}

func TestResponseWebSearchPartialCompletion(t *testing.T) {
	o := &ResponseOutbound{}
	searchDelta(t, o, searchDone)
	searchDelta(t, o, `{"type":"response.web_search_call.completed","item_id":"ws_2","output_index":2}`)
	second := strings.Replace(searchFinal, "ws_1", "ws_2", 1)
	msg := searchDelta(t, o, `{"type":"response.done","response":{"status":"completed","output":[{"type":"reasoning"},`+searchFinal+`,`+second+`]}}`)
	if items := msg.ResponsesWebSearchItems; len(items) != 1 || string(items[0]) != second {
		t.Fatalf("expected only the missing final item: %s", items)
	}
	if e := msg.ResponsesWebSearchEvents; len(e) != 1 || e[0].Type != "output_item.done" || e[0].OutputIndex != 2 || string(e[0].ItemRaw) != second {
		t.Fatalf("missing synthetic done for pending index: %+v", e)
	}
}

func TestResponseWebSearchTerminalAndMessageFallbacks(t *testing.T) {
	o := &ResponseOutbound{}
	searchDelta(t, o, searchText)
	msg := searchDelta(t, o, searchEnd)
	if msg.Content.Content != nil || len(msg.ResponsesAnnotations) != 1 || len(msg.ResponsesWebSearchItems) != 1 {
		t.Fatalf("terminal-only metadata lost or text duplicated: %+v", msg)
	}
	o = &ResponseOutbound{}
	for _, data := range []string{
		`{"type":"response.output_text.annotation.added","annotation":null}`,
		`{"type":"response.output_text.annotation.added"}`,
		`{"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_text","annotations":[]}]}}`,
	} {
		if searchChunk(t, o, data) != nil || o.hasAnnotationsStream {
			t.Fatalf("unexpected chunk for absent annotation: %s", data)
		}
	}
	anon := strings.Replace(searchMsg, `"id":"msg_1",`, "", 1)
	msg = searchDelta(t, o, `{"type":"response.output_item.done","item":`+anon+`}`)
	if a := msg.ResponsesAnnotations; len(a) != 1 || string(a[0]) != searchCite {
		t.Fatalf("message done lost citations: %s", a)
	}
	if msg := searchDelta(t, o, searchEnd); msg.ResponsesAnnotations != nil || msg.Content.Content == nil {
		t.Fatalf("message done fallback duplicated in terminal: %+v", msg)
	}
}

func TestResponseWebSearchStreamProtocolBoundary(t *testing.T) {
	for _, format := range []model.APIFormat{
		model.APIFormatOpenAIChatCompletion, model.APIFormatAnthropicMessage, model.APIFormatGeminiContents, model.APIFormatOpenAIResponse,
	} {
		o := &ResponseOutbound{}
		stream, userText := true, "a&b"
		req, err := o.TransformRequest(context.Background(), &model.InternalLLMRequest{
			RawAPIFormat: format,
			Model:        "sample",
			Stream:       &stream,
			Messages:     []model.Message{{Role: "user", Content: model.MessageContent{Content: &userText}}},
		}, "https://upstream.example", "")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil || string(body) != `{"model":"sample","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"a&b"}]}]}` {
			t.Fatalf("%s changed request: %s (%v)", format, body, err)
		}
		for _, data := range []string{`{"type":"response.web_search_call.searching","item_id":"ws_1"}`, searchDone, searchAdded} {
			if got := searchChunk(t, o, data); (got != nil) != (format == model.APIFormatOpenAIResponse) {
				t.Fatalf("%s unexpected metadata frame for %s: %+v", format, data, got)
			}
		}
		if msg := searchDelta(t, o, searchText); msg.Content.Content == nil || *msg.Content.Content != "abc" {
			t.Fatalf("%s lost text: %+v", format, msg)
		}
		if end := searchChunk(t, o, searchEnd).Choices[0]; end.Delta != nil {
			t.Fatalf("%s unexpected terminal delta: %+v", format, end.Delta)
		}
	}
}

func TestResponseWebSearchAbsentVersusUncited(t *testing.T) {
	for _, tc := range []struct {
		prefix string
		count  int
	}{
		{"", 0},
		{searchFinal + ",", 1},
	} {
		body := `{"status":"completed","output":[` + tc.prefix + `{"type":"message","content":[{"type":"output_text","text":"plain","annotations":[]}]}]}`
		resp, err := (&ResponseOutbound{}).TransformResponse(context.Background(), &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
		})
		if err != nil {
			t.Fatal(err)
		}
		msg := resp.Choices[0].Message
		if msg.ResponsesAnnotations != nil || len(msg.ResponsesWebSearchItems) != tc.count {
			t.Fatalf("empty citations must not imply absence of search: %+v", msg)
		}
		wire, err := json.Marshal(msg)
		if err != nil || string(wire) != `{"role":"assistant","content":"plain"}` {
			t.Fatalf("ordinary Chat payload changed: %s (%v)", wire, err)
		}
	}
}
