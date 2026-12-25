package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	outboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

type t1SSEOutputItem struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	EncryptedContent string `json:"encrypted_content"`
	Result           string `json:"result"`
	OutputFormat     string `json:"output_format"`
	Vendor           string `json:"vendor"`
	Content          []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type t1SSEEvent struct {
	Type        string `json:"type"`
	OutputIndex *int   `json:"output_index"`
	Delta       string `json:"delta"`
	Item        *struct {
		ID               string `json:"id"`
		Type             string `json:"type"`
		EncryptedContent string `json:"encrypted_content"`
		Result           string `json:"result"`
		OutputFormat     string `json:"output_format"`
		Vendor           string `json:"vendor"`
		Content          []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"item"`
	Response *struct {
		Status string            `json:"status"`
		Output []t1SSEOutputItem `json:"output"`
	} `json:"response"`
}

func t1ParseSSE(t *testing.T, raw string) ([]t1SSEEvent, int) {
	t.Helper()
	if !strings.HasSuffix(raw, "data: [DONE]\n\n") {
		t.Fatalf("SSE wire missing terminal [DONE]: %q", raw)
	}
	var events []t1SSEEvent
	doneCount := 0
	for _, block := range strings.Split(raw, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		if !strings.HasPrefix(block, "data: ") {
			t.Fatalf("unexpected SSE block: %q", block)
		}
		payload := strings.TrimPrefix(block, "data: ")
		if strings.TrimSpace(payload) == "[DONE]" {
			doneCount++
			continue
		}
		var ev t1SSEEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			t.Fatalf("decode SSE payload %q: %v", payload, err)
		}
		events = append(events, ev)
	}
	if doneCount != 1 {
		t.Fatalf("[DONE] count=%d want 1 raw=%s", doneCount, raw)
	}
	return events, doneCount
}

func t1ItemText(item *struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	EncryptedContent string `json:"encrypted_content"`
	Result           string `json:"result"`
	OutputFormat     string `json:"output_format"`
	Vendor           string `json:"vendor"`
	Content          []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}) string {
	if item == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range item.Content {
		if part.Type == "output_text" {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

func t1ItemLifecycle(events []t1SSEEvent) []string {
	var out []string
	for _, ev := range events {
		if ev.Item == nil || ev.OutputIndex == nil {
			continue
		}
		switch ev.Type {
		case "response.output_item.added", "response.output_item.done":
			out = append(out, fmt.Sprintf("%s:%s:%s:%d", strings.TrimPrefix(ev.Type, "response."), ev.Item.Type, ev.Item.ID, *ev.OutputIndex))
		}
	}
	return out
}

func t1OutputTypes(items []t1SSEOutputItem) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.Type
	}
	return out
}

func TestWave3R1T1TerminalCompactionImagePreservedInSSEAndAggregateJSON(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_t1_img","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.completed","response":{"id":"resp_t1_img","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"cmp_t1_img","type":"compaction","encrypted_content":"gAAAA_t1_img"},` +
			`{"id":"ig_t1_img","type":"image_generation_call","status":"completed","result":"aW1n","output_format":"png"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events, _ := t1ParseSSE(t, raw)
	lifecycle := t1ItemLifecycle(events)
	wantLifecycle := []string{
		"output_item.added:compaction:cmp_t1_img:0",
		"output_item.done:compaction:cmp_t1_img:0",
		"output_item.done:image_generation_call:ig_t1_img:1",
	}
	if strings.Join(lifecycle, "|") != strings.Join(wantLifecycle, "|") {
		t.Fatalf("image/compaction SSE lifecycle drifted:\n got=%v\nwant=%v\nraw=%s", lifecycle, wantLifecycle, raw)
	}
	var terminal *t1SSEEvent
	for i := range events {
		if events[i].Type == "response.completed" {
			terminal = &events[i]
		}
	}
	if terminal == nil || terminal.Response == nil {
		t.Fatalf("missing terminal response.completed: %s", raw)
	}
	if got := strings.Join(t1OutputTypes(terminal.Response.Output), ","); got != "compaction,image_generation_call" {
		t.Fatalf("terminal output order=%s want compaction,image_generation_call: %s", got, raw)
	}
	img := terminal.Response.Output[1]
	if img.ID != "ig_t1_img" || img.Result != "aW1n" || img.OutputFormat != "png" {
		t.Fatalf("terminal image identity drifted: %+v raw=%s", img, raw)
	}

	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []t1SSEOutputItem `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if got := strings.Join(t1OutputTypes(decoded.Output), ","); got != "compaction,image_generation_call" {
		t.Fatalf("aggregated output order=%s want compaction,image_generation_call: %s", got, body)
	}
	if decoded.Output[1].ID != "ig_t1_img" || decoded.Output[1].Result != "aW1n" || decoded.Output[1].OutputFormat != "png" {
		t.Fatalf("aggregated image identity drifted: %+v body=%s", decoded.Output[1], body)
	}
}

func TestWave3R1T1NonStreamCompactionImageJSONOrder(t *testing.T) {
	body := `{"id":"resp_t1_img_ns","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
		`{"id":"cmp_t1_img_ns","type":"compaction","encrypted_content":"gAAAA_t1_img_ns"},` +
		`{"id":"ig_t1_img_ns","type":"image_generation_call","status":"completed","result":"aW1n","output_format":"png"}` +
		`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	out := &outboundOpenAI.ResponseOutbound{}
	internal, err := out.TransformResponse(context.Background(), &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	})
	if err != nil {
		t.Fatalf("outbound TransformResponse: %v", err)
	}
	raw, err := (&ResponseInbound{}).TransformResponse(context.Background(), internal)
	if err != nil {
		t.Fatalf("inbound TransformResponse: %v", err)
	}
	var decoded struct {
		Output []t1SSEOutputItem `json:"output"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode JSON: %v body=%s", err, raw)
	}
	if got := strings.Join(t1OutputTypes(decoded.Output), ","); got != "compaction,image_generation_call" {
		t.Fatalf("non-stream output order=%s want compaction,image_generation_call: %s", got, raw)
	}
	if decoded.Output[1].ID != "ig_t1_img_ns" || decoded.Output[1].Result != "aW1n" || decoded.Output[1].OutputFormat != "png" {
		t.Fatalf("non-stream image identity drifted: %+v body=%s", decoded.Output[1], raw)
	}
}

func TestWave3R1T1TerminalReplenishedTextAfterCompactionDone(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_t1_replenish","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_t1_A","delta":"A"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"cmp_t1_C","type":"compaction","encrypted_content":"gAAAA_t1_C"}}`,
		`{"type":"response.completed","response":{"id":"resp_t1_replenish","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_t1_A","type":"message","role":"assistant","content":[{"type":"output_text","text":"A"}]},` +
			`{"id":"cmp_t1_C","type":"compaction","encrypted_content":"gAAAA_t1_C"},` +
			`{"id":"msg_t1_B","type":"message","role":"assistant","content":[{"type":"output_text","text":"B"}]}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events, _ := t1ParseSSE(t, raw)
	lifecycle := t1ItemLifecycle(events)
	wantLifecycle := []string{
		"output_item.added:message:msg_t1_A:0",
		"output_item.done:message:msg_t1_A:0",
		"output_item.added:compaction:cmp_t1_C:1",
		"output_item.done:compaction:cmp_t1_C:1",
		"output_item.added:message:msg_t1_B:2",
		"output_item.done:message:msg_t1_B:2",
	}
	if strings.Join(lifecycle, "|") != strings.Join(wantLifecycle, "|") {
		t.Fatalf("replenished text SSE lifecycle drifted:\n got=%v\nwant=%v\nraw=%s", lifecycle, wantLifecycle, raw)
	}
	var terminal *t1SSEEvent
	for i := range events {
		if events[i].Type == "response.completed" {
			terminal = &events[i]
		}
	}
	if terminal == nil || terminal.Response == nil {
		t.Fatalf("missing terminal response.completed: %s", raw)
	}
	if len(terminal.Response.Output) != 3 ||
		terminal.Response.Output[0].ID != "msg_t1_A" ||
		terminal.Response.Output[1].ID != "cmp_t1_C" ||
		terminal.Response.Output[2].ID != "msg_t1_B" ||
		terminal.Response.Output[2].Content[0].Text != "B" {
		t.Fatalf("replenished terminal output drifted: %+v raw=%s", terminal.Response.Output, raw)
	}

	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []t1SSEOutputItem `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if got := strings.Join(t1OutputTypes(decoded.Output), ","); got != "message,compaction,message" {
		t.Fatalf("replenished aggregate output order=%s: %s", got, body)
	}
	if decoded.Output[0].Content[0].Text != "A" || decoded.Output[1].EncryptedContent != "gAAAA_t1_C" || decoded.Output[2].Content[0].Text != "B" {
		t.Fatalf("replenished aggregate content drifted: %s", body)
	}
}

func TestWave3R1T1TerminalReplenishedTextWithoutCompaction(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_t1_replenish_plain","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_t1_plain","delta":"A"}`,
		`{"type":"response.completed","response":{"id":"resp_t1_replenish_plain","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_t1_plain","type":"message","role":"assistant","content":[{"type":"output_text","text":"AB"}]}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events, _ := t1ParseSSE(t, raw)
	var textDeltas strings.Builder
	var doneText string
	for _, ev := range events {
		switch ev.Type {
		case "response.output_text.delta":
			textDeltas.WriteString(ev.Delta)
		case "response.output_item.done":
			if ev.Item != nil && ev.Item.Type == "message" {
				doneText = t1ItemText(ev.Item)
			}
		}
	}
	if textDeltas.String() != "AB" || doneText != "AB" {
		t.Fatalf("plain replenished SSE text drifted: deltas=%q done=%q raw=%s", textDeltas.String(), doneText, raw)
	}
	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []t1SSEOutputItem `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if len(decoded.Output) != 1 || decoded.Output[0].Type != "message" || decoded.Output[0].Content[0].Text != "AB" {
		t.Fatalf("plain replenished aggregate drifted: %s", body)
	}
}

func TestWave3R1T1SparseTerminalNewIDDoesNotStealOpenMessage(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_t1_freeze","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_t1_open_A","delta":"A"}`,
		`{"type":"response.completed","response":{"id":"resp_t1_freeze","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_t1_new_B","type":"message","role":"assistant","content":[{"type":"output_text","text":"B"}]},` +
			`{"id":"cmp_t1_new_C","type":"compaction","encrypted_content":"gAAAA_t1_new_C"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events, _ := t1ParseSSE(t, raw)
	lifecycle := t1ItemLifecycle(events)
	wantLifecycle := []string{
		"output_item.added:message:msg_t1_open_A:0",
		"output_item.done:message:msg_t1_open_A:0",
		"output_item.added:message:msg_t1_new_B:1",
		"output_item.done:message:msg_t1_new_B:1",
		"output_item.added:compaction:cmp_t1_new_C:2",
		"output_item.done:compaction:cmp_t1_new_C:2",
	}
	if strings.Join(lifecycle, "|") != strings.Join(wantLifecycle, "|") {
		t.Fatalf("sparse terminal new-ID SSE lifecycle drifted:\n got=%v\nwant=%v\nraw=%s", lifecycle, wantLifecycle, raw)
	}
	var bDone string
	for _, ev := range events {
		if ev.Type == "response.output_item.done" && ev.Item != nil && ev.Item.ID == "msg_t1_new_B" {
			bDone = t1ItemText(ev.Item)
		}
	}
	if bDone != "B" {
		t.Fatalf("new terminal message B swallowed: %q raw=%s", bDone, raw)
	}

	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []t1SSEOutputItem `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if got := strings.Join(t1OutputTypes(decoded.Output), ","); got != "message,message,compaction" {
		t.Fatalf("sparse terminal new-ID aggregate order=%s: %s", got, body)
	}
	if decoded.Output[0].ID != "msg_t1_open_A" || decoded.Output[0].Content[0].Text != "A" ||
		decoded.Output[1].ID != "msg_t1_new_B" || decoded.Output[1].Content[0].Text != "B" ||
		decoded.Output[2].ID != "cmp_t1_new_C" || decoded.Output[2].EncryptedContent != "gAAAA_t1_new_C" {
		t.Fatalf("sparse terminal new-ID aggregate content drifted: %s", body)
	}
}

func TestWave3R1T1AnonymousCompactionAddedThenTerminalClosesSameSlot(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_t1_anon_add","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"compaction","encrypted_content":"gAAAA_t1_anon_x","vendor":"keep"}}`,
		`{"type":"response.completed","response":{"id":"resp_t1_anon_add","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"encrypted_content":"gAAAA_t1_anon_x","vendor":"keep","type":"compaction"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events, _ := t1ParseSSE(t, raw)
	added := map[int]int{}
	done := map[int]int{}
	addedCount, doneCount := 0, 0
	for _, ev := range events {
		if ev.Item == nil || ev.Item.Type != "compaction" || ev.OutputIndex == nil {
			continue
		}
		switch ev.Type {
		case "response.output_item.added":
			added[*ev.OutputIndex]++
			addedCount++
		case "response.output_item.done":
			done[*ev.OutputIndex]++
			doneCount++
		}
	}
	if addedCount != 1 || doneCount != 1 || added[0] != 1 || done[0] != 1 {
		t.Fatalf("anonymous added compaction slot not closed in place: added=%v done=%v raw=%s", added, done, raw)
	}

	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []t1SSEOutputItem `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if len(decoded.Output) != 1 || decoded.Output[0].Type != "compaction" ||
		decoded.Output[0].EncryptedContent != "gAAAA_t1_anon_x" || decoded.Output[0].Vendor != "keep" {
		t.Fatalf("anonymous added compaction aggregate drifted: %s", body)
	}
}

func TestWave3R1T1AnonymousCompactionReorderedFieldsNoDuplicate(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_t1_anon_reorder","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"compaction","encrypted_content":"gAAAA_t1_anon_y","vendor":"keep"}}`,
		`{"type":"response.completed","response":{"id":"resp_t1_anon_reorder","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"vendor":"keep","encrypted_content":"gAAAA_t1_anon_y","type":"compaction"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events, _ := t1ParseSSE(t, raw)
	added, done := 0, 0
	for _, ev := range events {
		if ev.Item == nil || ev.Item.Type != "compaction" {
			continue
		}
		switch ev.Type {
		case "response.output_item.added":
			added++
		case "response.output_item.done":
			done++
		}
	}
	if added != 1 || done != 1 {
		t.Fatalf("anonymous reordered compaction duplicated lifecycle: added=%d done=%d raw=%s", added, done, raw)
	}
	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []t1SSEOutputItem `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if len(decoded.Output) != 1 || decoded.Output[0].Type != "compaction" ||
		decoded.Output[0].EncryptedContent != "gAAAA_t1_anon_y" || decoded.Output[0].Vendor != "keep" {
		t.Fatalf("anonymous reordered compaction aggregate duplicated: %s", body)
	}
	if !strings.Contains(string(body), `"type":"compaction","encrypted_content":"gAAAA_t1_anon_y","vendor":"keep"`) {
		t.Fatalf("original opaque compaction bytes not preserved: %s", body)
	}
}

func TestWave3R1T1SameIDPartialTerminalTextEmitsOnlySuffix(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_t1_partial","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_t1_partial","type":"message","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_t1_partial","delta":"A"}`,
		`{"type":"response.completed","response":{"id":"resp_t1_partial","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_t1_partial","type":"message","role":"assistant","content":[{"type":"output_text","text":"AB"}]},` +
			`{"id":"cmp_t1_partial","type":"compaction","encrypted_content":"gAAAA_t1_partial"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events, _ := t1ParseSSE(t, raw)
	lifecycle := t1ItemLifecycle(events)
	wantLifecycle := []string{
		"output_item.added:message:msg_t1_partial:0",
		"output_item.done:message:msg_t1_partial:0",
		"output_item.added:compaction:cmp_t1_partial:1",
		"output_item.done:compaction:cmp_t1_partial:1",
	}
	if strings.Join(lifecycle, "|") != strings.Join(wantLifecycle, "|") {
		t.Fatalf("partial same-ID SSE lifecycle drifted:\n got=%v\nwant=%v\nraw=%s", lifecycle, wantLifecycle, raw)
	}
	var deltas strings.Builder
	var doneText string
	for _, ev := range events {
		switch ev.Type {
		case "response.output_text.delta":
			if ev.OutputIndex == nil || *ev.OutputIndex != 0 {
				t.Fatalf("partial suffix delta on wrong output index: %+v", ev)
			}
			deltas.WriteString(ev.Delta)
		case "response.output_item.done":
			if ev.Item != nil && ev.Item.ID == "msg_t1_partial" {
				doneText = t1ItemText(ev.Item)
			}
		}
	}
	if deltas.String() != "AB" || doneText != "AB" {
		t.Fatalf("partial same-ID SSE text drifted: deltas=%q done=%q raw=%s", deltas.String(), doneText, raw)
	}

	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []t1SSEOutputItem `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if got := strings.Join(t1OutputTypes(decoded.Output), ","); got != "message,compaction" {
		t.Fatalf("partial same-ID aggregate output order=%s: %s", got, body)
	}
	if decoded.Output[0].ID != "msg_t1_partial" || decoded.Output[0].Content[0].Text != "AB" ||
		decoded.Output[1].ID != "cmp_t1_partial" || decoded.Output[1].EncryptedContent != "gAAAA_t1_partial" {
		t.Fatalf("partial same-ID aggregate duplicated or lost suffix: %s", body)
	}
}
