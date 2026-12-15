package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

const (
	searchAdded = `{"id":"ws_a","type":"web_search_call","status":"in_progress","vendor":1}`
	searchDone  = `{"id":"ws_a","type":"web_search_call","status":"completed","action":{"query":"q","sources":[{"url":"https://source.example"}]},"results":[{"rank":1}]}`
	searchOther = `{"id":"ws_b","type":"web_search_call","status":"completed","results":[{"rank":2}]}`
	searchURL   = `{"type":"url_citation","url":"https://source.example","title":"A","start_index":0,"end_index":1,"extra":true}`
	searchNest  = `{"type":"url_citation","url_citation":{"url":"https://other.example","title":"B"},"score":0.9}`
)

func searchTextDelta(text string) *model.Message {
	msg := &model.Message{ResponsesItemID: lo.ToPtr("msg_test")}
	msg.Content.Content = &text
	return msg
}

func searchFrame(msg *model.Message) *model.InternalLLMResponse {
	return &model.InternalLLMResponse{
		ID: "resp_test", Model: "test", Created: 17,
		Choices: []model.Choice{{Delta: msg}},
	}
}

func searchStream(t *testing.T, i *ResponseInbound, deltas ...*model.Message) []byte {
	t.Helper()
	var wire []byte
	for _, msg := range deltas {
		b, err := i.TransformStream(context.Background(), searchFrame(msg))
		if err != nil {
			t.Fatal(err)
		}
		wire = append(wire, b...)
	}
	end, err := i.TransformStream(context.Background(), &model.InternalLLMResponse{Object: "[DONE]"})
	if err != nil {
		t.Fatal(err)
	}
	return append(wire, end...)
}

type searchEvent struct {
	ResponsesStreamEvent
	raw []byte
}

func searchEvents(t *testing.T, wire []byte) []searchEvent {
	t.Helper()
	var events []searchEvent
	for _, frame := range bytes.Split(wire, []byte("\n\n")) {
		if len(frame) == 0 || string(frame) == "data: [DONE]" {
			continue
		}
		event := searchEvent{raw: bytes.TrimPrefix(frame, []byte("data: "))}
		if err := json.Unmarshal(event.raw, &event.ResponsesStreamEvent); err != nil {
			t.Fatalf("%v: %s", err, frame)
		}
		if event.SequenceNumber != len(events) {
			t.Fatalf("sequence gap at %d: %s", len(events), frame)
		}
		events = append(events, event)
	}
	return events
}

func TestResponseInboundSearchResult(t *testing.T) {
	msg := searchTextDelta("answer")
	msg.ReasoningContent = lo.ToPtr("thinking")
	msg.ResponsesWebSearchItems = []json.RawMessage{nil, []byte("null"), []byte(`{"type":"message"}`), []byte(searchDone)}
	msg.ResponsesAnnotations = []json.RawMessage{nil, []byte("{"), []byte("null"), []byte("[]"), []byte(searchURL), []byte(searchNest)}
	input := searchFrame(msg)
	input.Choices[0] = model.Choice{Message: msg}
	body, err := (&ResponseInbound{}).TransformResponse(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	var response ResponsesResponse
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	out := response.Output
	if len(out) != 3 || out[0].Type != "reasoning" || out[1].ID != "ws_a" || out[2].ID != "msg_test" ||
		!bytes.Contains(body, []byte(searchDone)) || !bytes.Contains(body, []byte(searchURL)) || !bytes.Contains(body, []byte(searchNest)) {
		t.Fatalf("non-stream output: %s", body)
	}
	a := out[2].Content.Items[0].Annotations
	if a == nil || len(*a) != 2 || (*a)[0].Type != "url_citation" || (*a)[0].URL == nil || *(*a)[0].URL != "https://source.example" ||
		(*a)[1].Title == nil || *(*a)[1].Title != "B" {
		t.Fatalf("annotations: %s", body)
	}
}

func TestResponseInboundSearchLifecycle(t *testing.T) {
	progress := func(kind, id, raw string) *model.Message {
		return &model.Message{ResponsesWebSearchEvents: []model.ResponsesWebSearchEvent{{
			Type: kind, ItemID: id, OutputIndex: 7, ItemRaw: []byte(raw),
		}}}
	}
	done := progress("output_item.done", "ws_a", searchDone)
	done.ResponsesWebSearchItems = []json.RawMessage{[]byte(searchDone)}
	searching := progress("response.web_search_call.searching", "", "")
	if chunkCarriesGeneratedContent(model.Choice{Delta: searching}) {
		t.Fatal("progress is not generated text or a tool delta")
	}
	wire := searchStream(t, &ResponseInbound{},
		progress("output_item.added", "ws_a", searchAdded),
		progress("response.web_search_call.in_progress", "ws_a", ""),
		searching, progress("response.web_search_call.completed", "ws_a", ""),
		done, done, searchTextDelta("answer"),
		&model.Message{ResponsesAnnotations: []json.RawMessage{[]byte(searchURL)}},
	)
	events := searchEvents(t, wire)
	want := []string{
		"response.created", "response.in_progress", "response.output_item.added",
		"response.web_search_call.in_progress", "response.web_search_call.searching",
		"response.web_search_call.completed", "response.output_item.done",
		"response.output_item.added", "response.content_part.added", "response.output_text.delta",
		"response.output_text.annotation.added", "response.output_text.done",
		"response.content_part.done", "response.output_item.done", "response.completed",
	}
	if len(events) != len(want) {
		t.Fatalf("event count = %d: %s", len(events), wire)
	}
	for n, kind := range want {
		e := events[n]
		if e.Type != kind {
			t.Fatalf("want %s: %s", kind, e.raw)
		}
		if n >= 2 && n <= 13 {
			index := 0
			if n >= 7 {
				index = 1
			}
			if e.OutputIndex == nil || *e.OutputIndex != index {
				t.Fatalf("output_index: %s", e.raw)
			}
		}
		if n >= 3 && n <= 5 && (e.ItemID == nil || *e.ItemID != "ws_a") {
			t.Fatalf("progress id: %s", e.raw)
		}
	}
	a := events[10]
	if a.ItemID == nil || *a.ItemID != "msg_test" || a.AnnotationIndex == nil || *a.AnnotationIndex != 0 ||
		a.ContentIndex == nil || *a.ContentIndex != 0 || string(a.Annotation) != searchURL {
		t.Fatalf("annotation binding: %s", a.raw)
	}
	for _, n := range []int{12, 13, 14} {
		if bytes.Count(events[n].raw, []byte(`"annotations":[`+searchURL+`]`)) != 1 {
			t.Fatalf("missing final citation: %s", events[n].raw)
		}
	}
	out := events[14].Response.Output
	if !bytes.Contains(events[2].raw, []byte(searchAdded)) || !bytes.Contains(events[6].raw, []byte(searchDone)) ||
		!bytes.Contains(events[14].raw, []byte(searchDone)) || len(out) != 2 || out[0].ID != "ws_a" || out[1].ID != "msg_test" {
		t.Fatalf("final items: %s", wire)
	}
}

func TestResponseInboundSearchPendingAndAggregate(t *testing.T) {
	i := &ResponseInbound{}
	pending := &model.Message{ResponsesAnnotations: []json.RawMessage{[]byte(searchURL)}}
	text := searchTextDelta("a")
	text.ResponsesAnnotations = []json.RawMessage{[]byte(searchNest)}
	wire := searchStream(t, i,
		&model.Message{ResponsesWebSearchEvents: []model.ResponsesWebSearchEvent{
			{Type: "response.web_search_call.searching", ItemID: "ws_a", OutputIndex: 4},
			{Type: "response.web_search_call.in_progress", OutputIndex: 9},
		}},
		&model.Message{
			ResponsesWebSearchEvents: []model.ResponsesWebSearchEvent{{
				Type: "output_item.done", ItemID: "ws_b", OutputIndex: 9, ItemRaw: []byte(searchOther),
			}},
			ResponsesWebSearchItems: []json.RawMessage{[]byte(searchOther)},
		},
		&model.Message{ResponsesWebSearchItems: []json.RawMessage{[]byte(searchDone), []byte(searchOther)}},
		pending, text, searchTextDelta("b"),
	)
	events := searchEvents(t, wire)
	var citations int
	for n, e := range events {
		switch e.Type {
		case "response.web_search_call.in_progress":
			if e.ItemID == nil || *e.ItemID != "ws_9" || e.OutputIndex == nil || *e.OutputIndex != 1 ||
				events[n-1].Item == nil || events[n-1].Item.ID != "ws_9" {
				t.Fatalf("anonymous progress: %s", wire)
			}
		case "response.output_text.annotation.added":
			if e.ItemID == nil || *e.ItemID != "msg_test" || e.AnnotationIndex == nil || *e.AnnotationIndex != citations ||
				e.OutputIndex == nil || *e.OutputIndex != 2 || (citations == 0 && events[n-1].Type != "response.output_text.delta") {
				t.Fatalf("pending annotation: %s", wire)
			}
			citations++
		}
	}
	out := events[len(events)-1].Response.Output
	if citations != 2 || len(out) != 3 || out[0].ID != "ws_a" || out[1].ID != "ws_b" || out[2].ID != "msg_test" {
		t.Fatalf("announcement order or pending citations: %s", wire)
	}

	// A repeated raw citation in the stored snapshots should not duplicate
	// the forced non-stream result. Neither should a repeated completed item.
	i.streamChunks = append(i.streamChunks, searchFrame(pending))
	result, err := i.GetInternalResponse(context.Background())
	if err != nil || result == nil || len(result.Choices) != 1 {
		t.Fatalf("aggregate: %v, %v", result, err)
	}
	msg := result.Choices[0].Message
	if len(msg.ResponsesAnnotations) != 2 || string(msg.ResponsesAnnotations[0]) != searchURL || string(msg.ResponsesAnnotations[1]) != searchNest ||
		len(msg.ResponsesWebSearchItems) != 2 || string(msg.ResponsesWebSearchItems[0]) != searchDone || string(msg.ResponsesWebSearchItems[1]) != searchOther {
		t.Fatalf("aggregate order: %+v", msg)
	}
	body, err := i.TransformResponse(context.Background(), result)
	if err != nil || bytes.Count(body, []byte(searchDone)) != 1 || bytes.Count(body, []byte(searchOther)) != 1 ||
		!bytes.Contains(body, []byte(`"text":"ab","annotations":[`+searchURL+","+searchNest+"]")) {
		t.Fatalf("aggregate rebuild: %v: %s", err, body)
	}
}

func TestResponseInboundSearchFallbackAndReset(t *testing.T) {
	i := &ResponseInbound{}
	msg := searchTextDelta("answer")
	msg.ResponsesAnnotations = []json.RawMessage{[]byte(searchURL)}
	msg.ResponsesWebSearchItems = []json.RawMessage{[]byte(searchDone)}
	first := searchStream(t, i, msg)
	events := searchEvents(t, first)
	out := events[len(events)-1].Response.Output
	if len(out) != 2 || out[0].ID != "ws_a" || out[1].ID != "msg_test" ||
		bytes.Count(first, []byte(searchDone)) != 2 || bytes.Count(first, []byte(searchURL)) != 4 {
		t.Fatalf("terminal-only recovery: %s", first)
	}
	i.ResetStreamAggregation()
	if second := searchStream(t, i, msg); !bytes.Equal(first, second) {
		t.Fatalf("state leaked across retries: %s", second)
	}
}

func TestResponseInboundSearchAbsentBytes(t *testing.T) {
	plain := searchTextDelta("ok")
	empty := searchTextDelta("ok")
	empty.ResponsesAnnotations = []json.RawMessage{}
	empty.ResponsesWebSearchItems = []json.RawMessage{}
	empty.ResponsesWebSearchEvents = []model.ResponsesWebSearchEvent{}
	const want = `{"object":"response","id":"resp_test","model":"test","created_at":17,"output":[{"content":[{"type":"output_text","text":"ok","annotations":[]}],"id":"msg_test","role":"assistant","status":"completed","type":"message"}],"status":"completed"}`
	for _, msg := range []*model.Message{plain, empty} {
		body, err := (&ResponseInbound{}).TransformResponse(context.Background(), searchFrame(msg))
		if err != nil || string(body) != want {
			t.Fatalf("plain response changed: %v: %s", err, body)
		}
	}
	first := searchStream(t, &ResponseInbound{}, plain)
	second := searchStream(t, &ResponseInbound{}, empty)
	if !bytes.Equal(first, second) || bytes.Contains(first, []byte("annotation")) || bytes.Contains(first, []byte("web_search")) {
		t.Fatalf("plain stream changed: %s / %s", first, second)
	}
	const done = `data: {"type":"response.output_item.done","sequence_number":7,"output_index":0,"item":{"content":[{"type":"output_text","text":"ok"}],"id":"msg_test","role":"assistant","status":"completed","type":"message"}}`
	if !bytes.Contains(first, []byte(done+"\n\n")) {
		t.Fatalf("plain message bytes: %s", first)
	}
}

func TestResponseInboundSearchCitationForNextMessage(t *testing.T) {
	first := searchTextDelta("first")
	first.ResponsesItemID = lo.ToPtr("msg_first")
	next := &model.Message{
		ResponsesItemID:      lo.ToPtr("msg_next"),
		ResponsesAnnotations: []json.RawMessage{[]byte(searchURL)},
	}
	last := &model.Message{}
	last.Content.Content = lo.ToPtr("second")
	wire := searchStream(t, &ResponseInbound{}, first, next, last)
	events := searchEvents(t, wire)
	out := events[len(events)-1].Response.Output
	if len(out) != 2 || out[0].ID != "msg_first" || out[1].ID != "msg_next" ||
		out[0].Content.Items[0].Annotations != nil || out[1].Content.Items[0].Annotations == nil ||
		!bytes.Contains(wire, []byte(`"item_id":"msg_next","content_index":0,"annotation":`+searchURL+`,"annotation_index":0`)) {
		t.Fatalf("citation leaked to the previous message: %s", wire)
	}
}
