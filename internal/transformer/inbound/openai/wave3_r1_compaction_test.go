package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	outboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

type r1SSEEvent struct {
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

func parseR1SSE(t *testing.T, raw string) []r1SSEEvent {
	t.Helper()
	var events []r1SSEEvent
	for _, block := range strings.Split(raw, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		if !strings.HasPrefix(block, "data: ") {
			t.Fatalf("unexpected SSE block without data prefix: %q", block)
		}
		payload := strings.TrimPrefix(block, "data: ")
		if strings.TrimSpace(payload) == "[DONE]" {
			continue
		}
		var ev r1SSEEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			t.Fatalf("decode SSE payload %q: %v", payload, err)
		}
		events = append(events, ev)
	}
	return events
}

func r1ItemText(ev r1SSEEvent) string {
	if ev.Item == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range ev.Item.Content {
		if part.Type == "output_text" {
			b.WriteString(part.Text)
		}
	}
	return b.String()
}

func runR1OutboundInbound(t *testing.T, payloads []string) (string, *ResponseInbound) {
	t.Helper()
	ctx := context.Background()
	out := &outboundOpenAI.ResponseOutbound{}
	in := &ResponseInbound{}
	var raw bytes.Buffer
	for _, payload := range payloads {
		internal, err := out.TransformStream(ctx, []byte(payload))
		if err != nil {
			t.Fatalf("outbound TransformStream: %v payload=%s", err, payload)
		}
		if internal == nil {
			continue
		}
		chunk, err := in.TransformStream(ctx, internal)
		if err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
		raw.Write(chunk)
	}
	done, err := in.TransformStream(ctx, &model.InternalLLMResponse{Object: "[DONE]"})
	if err != nil {
		t.Fatalf("inbound [DONE]: %v", err)
	}
	raw.Write(done)
	return raw.String(), in
}

func r1AggregateJSON(t *testing.T, in *ResponseInbound) []byte {
	t.Helper()
	ctx := context.Background()
	internal, err := in.GetInternalResponse(ctx)
	if err != nil || internal == nil {
		t.Fatalf("GetInternalResponse: %v %#v", err, internal)
	}
	body, err := in.TransformResponse(ctx, internal)
	if err != nil {
		t.Fatalf("TransformResponse: %v", err)
	}
	return body
}

func TestWave3R1TerminalOnlyCompactionSSEBytesAndAggregateOrder(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_r1_terminal","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.completed","response":{"id":"resp_r1_terminal","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_r1_A","type":"message","role":"assistant","content":[{"type":"output_text","text":"A"}]},` +
			`{"id":"cmp_r1_mid","type":"compaction","encrypted_content":"gAAAA_r1_mid"},` +
			`{"id":"msg_r1_B","type":"message","role":"assistant","content":[{"type":"output_text","text":"B"}]}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events := parseR1SSE(t, raw)
	var lifecycle []string
	var deltas = map[int]string{}
	var terminal *r1SSEEvent
	for _, ev := range events {
		switch ev.Type {
		case "response.output_item.added":
			if ev.Item == nil || ev.OutputIndex == nil {
				t.Fatalf("added event missing item/output_index: %+v", ev)
			}
			lifecycle = append(lifecycle, fmt.Sprintf("added:%s:%s:%d", ev.Item.Type, ev.Item.ID, *ev.OutputIndex))
		case "response.output_item.done":
			if ev.Item == nil || ev.OutputIndex == nil {
				t.Fatalf("done event missing item/output_index: %+v", ev)
			}
			lifecycle = append(lifecycle, fmt.Sprintf("done:%s:%s:%d", ev.Item.Type, ev.Item.ID, *ev.OutputIndex))
			if ev.Item.Type == "message" && r1ItemText(ev) == "AB" {
				t.Fatalf("message boundary lost, done item merged A+B: %s", raw)
			}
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
		"added:message:msg_r1_A:0",
		"done:message:msg_r1_A:0",
		"added:compaction:cmp_r1_mid:1",
		"done:compaction:cmp_r1_mid:1",
		"added:message:msg_r1_B:2",
		"done:message:msg_r1_B:2",
	}
	if strings.Join(lifecycle, "|") != strings.Join(wantLifecycle, "|") {
		t.Fatalf("SSE lifecycle order/boundaries drifted:\n got=%v\nwant=%v\nraw=%s", lifecycle, wantLifecycle, raw)
	}
	if deltas[0] != "A" || deltas[1] != "" || deltas[2] != "B" || len(deltas) != 2 {
		t.Fatalf("output_text deltas not split by item: %#v\nraw=%s", deltas, raw)
	}
	if terminal == nil || terminal.Response == nil {
		t.Fatalf("missing terminal response.completed: %s", raw)
	}
	if terminal.Response.Status != "completed" || len(terminal.Response.Output) != 3 {
		t.Fatalf("terminal response status/output drifted: %+v", terminal.Response)
	}
	if terminal.Response.Output[0].Type != "message" || terminal.Response.Output[0].ID != "msg_r1_A" ||
		terminal.Response.Output[0].Content[0].Text != "A" ||
		terminal.Response.Output[1].Type != "compaction" || terminal.Response.Output[1].ID != "cmp_r1_mid" ||
		terminal.Response.Output[1].EncryptedContent != "gAAAA_r1_mid" ||
		terminal.Response.Output[2].Type != "message" || terminal.Response.Output[2].ID != "msg_r1_B" ||
		terminal.Response.Output[2].Content[0].Text != "B" {
		t.Fatalf("terminal output order/content drifted: %+v", terminal.Response.Output)
	}

	body := r1AggregateJSON(t, in)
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
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if len(decoded.Output) != 3 ||
		decoded.Output[0].Type != "message" || decoded.Output[0].Content[0].Text != "A" ||
		decoded.Output[1].Type != "compaction" || decoded.Output[1].EncryptedContent != "gAAAA_r1_mid" ||
		decoded.Output[2].Type != "message" || decoded.Output[2].Content[0].Text != "B" {
		t.Fatalf("aggregated JSON order/content drifted: %s", body)
	}
}

func TestWave3R1PrependedCompactionIDNotSwallowedByOldDoneSlot(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_r1_prepend_id","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_r1_old","type":"compaction","encrypted_content":"gAAAA_r1_old"}}`,
		`{"type":"response.completed","response":{"id":"resp_r1_prepend_id","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"cmp_r1_new","type":"compaction","encrypted_content":"gAAAA_r1_new"},` +
			`{"id":"cmp_r1_old","type":"compaction","encrypted_content":"gAAAA_r1_old"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events := parseR1SSE(t, raw)
	added := map[string]int{}
	done := map[string]int{}
	doneIdx := map[string]int{}
	for _, ev := range events {
		if ev.Item == nil || ev.Item.Type != "compaction" || ev.OutputIndex == nil {
			continue
		}
		switch ev.Type {
		case "response.output_item.added":
			added[ev.Item.ID]++
		case "response.output_item.done":
			done[ev.Item.ID]++
			doneIdx[ev.Item.ID] = *ev.OutputIndex
		}
	}
	if added["cmp_r1_old"] != 1 || done["cmp_r1_old"] != 1 || added["cmp_r1_new"] != 1 || done["cmp_r1_new"] != 1 {
		t.Fatalf("prepended ID compaction swallowed/duplicated: added=%v done=%v raw=%s", added, done, raw)
	}
	if doneIdx["cmp_r1_old"] == doneIdx["cmp_r1_new"] {
		t.Fatalf("compaction items reused downstream output_index: %v\nraw=%s", doneIdx, raw)
	}

	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []struct {
			ID               string `json:"id"`
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if len(decoded.Output) != 2 ||
		decoded.Output[0].ID != "cmp_r1_new" || decoded.Output[0].EncryptedContent != "gAAAA_r1_new" ||
		decoded.Output[1].ID != "cmp_r1_old" || decoded.Output[1].EncryptedContent != "gAAAA_r1_old" {
		t.Fatalf("aggregated prepended compaction IDs drifted: %s", body)
	}
}

func TestWave3R1AnonymousCompactionPrependAndOneToOneSSE(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_r1_prepend_anon","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"compaction","encrypted_content":"gAAAA_r1_anon_x"}}`,
		`{"type":"response.completed","response":{"id":"resp_r1_prepend_anon","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"type":"compaction","encrypted_content":"gAAAA_r1_anon_y"},` +
			`{"type":"compaction","encrypted_content":"gAAAA_r1_anon_x"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events := parseR1SSE(t, raw)
	added := map[string]int{}
	done := map[string]int{}
	doneIdx := map[string]int{}
	for _, ev := range events {
		if ev.Item == nil || ev.Item.Type != "compaction" || ev.OutputIndex == nil {
			continue
		}
		switch ev.Type {
		case "response.output_item.added":
			added[ev.Item.EncryptedContent]++
		case "response.output_item.done":
			done[ev.Item.EncryptedContent]++
			doneIdx[ev.Item.EncryptedContent] = *ev.OutputIndex
		}
	}
	if added["gAAAA_r1_anon_x"] != 1 || done["gAAAA_r1_anon_x"] != 1 ||
		added["gAAAA_r1_anon_y"] != 1 || done["gAAAA_r1_anon_y"] != 1 {
		t.Fatalf("anonymous prepend/one-to-one claim drifted: added=%v done=%v raw=%s", added, done, raw)
	}
	if doneIdx["gAAAA_r1_anon_x"] == doneIdx["gAAAA_r1_anon_y"] {
		t.Fatalf("anonymous compaction items reused downstream output_index: %v\nraw=%s", doneIdx, raw)
	}

	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if len(decoded.Output) != 2 ||
		decoded.Output[0].EncryptedContent != "gAAAA_r1_anon_y" ||
		decoded.Output[1].EncryptedContent != "gAAAA_r1_anon_x" {
		t.Fatalf("aggregated anonymous prepend order/content drifted: %s", body)
	}
}

func TestWave3R1SparseTerminalCompactionKeepsStreamedMessage(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_r1_sparse","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_r1_stream_A","delta":"A"}`,
		`{"type":"response.completed","response":{"id":"resp_r1_sparse","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"cmp_r1_sparse","type":"compaction","encrypted_content":"gAAAA_r1_sparse"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events := parseR1SSE(t, raw)
	var lifecycle []string
	for _, ev := range events {
		if ev.Item == nil || ev.OutputIndex == nil {
			continue
		}
		switch ev.Type {
		case "response.output_item.added":
			lifecycle = append(lifecycle, fmt.Sprintf("added:%s:%d", ev.Item.Type, *ev.OutputIndex))
		case "response.output_item.done":
			lifecycle = append(lifecycle, fmt.Sprintf("done:%s:%d", ev.Item.Type, *ev.OutputIndex))
			if ev.Item.Type == "message" && r1ItemText(ev) != "A" {
				t.Fatalf("streamed message A changed: %q", r1ItemText(ev))
			}
		}
	}
	want := "added:message:0|done:message:0|added:compaction:1|done:compaction:1"
	if strings.Join(lifecycle, "|") != want {
		t.Fatalf("sparse terminal SSE lifecycle drifted: got=%v want=%s\nraw=%s", lifecycle, want, raw)
	}

	body := r1AggregateJSON(t, in)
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
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode aggregated JSON: %v body=%s", err, body)
	}
	if len(decoded.Output) != 2 ||
		decoded.Output[0].Type != "message" || decoded.Output[0].Content[0].Text != "A" ||
		decoded.Output[1].Type != "compaction" || decoded.Output[1].EncryptedContent != "gAAAA_r1_sparse" {
		t.Fatalf("sparse terminal aggregation lost streamed A or order: %s", body)
	}
}
