package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func w3v1StringPtr(s string) *string { return &s }

func TestW3V1SnapshotOpenMessageMatchesRejectsCrossIDTextFallback(t *testing.T) {
	i := &ResponseInbound{
		messageItemID:         "msg_v1_open_A",
		messageOpenUpstreamID: "msg_v1_open_A",
	}
	i.accumulatedText.WriteString("SAME")

	if snapshotOpenMessageMatches(i, model.ResponsesOutputSlot{Kind: "message", Text: "SAME", ItemID: w3v1StringPtr("msg_v1_terminal_B")}) {
		t.Fatal("cross-ID terminal message with identical text must not match the open message by text fallback")
	}
	if !snapshotOpenMessageMatches(i, model.ResponsesOutputSlot{Kind: "message", Text: "SAME", ItemID: w3v1StringPtr("msg_v1_open_A")}) {
		t.Fatal("same-ID terminal message must still match the open message")
	}
	if !snapshotOpenMessageMatches(i, model.ResponsesOutputSlot{Kind: "message", Text: "SAME"}) {
		t.Fatal("slot without ID must still match by text when the open message carries an ID")
	}
}

func TestW3V1SnapshotCompletedItemMatchesRejectsCrossIDTextFallback(t *testing.T) {
	text := "SAME"
	completed := ResponsesItem{
		ID:   "msg_v1_done_A",
		Type: "message",
		Content: &ResponsesInput{Items: []ResponsesItem{{
			Type: "output_text",
			Text: &text,
		}}},
	}
	i := &ResponseInbound{completedItems: map[int]ResponsesItem{0: completed}}
	newState := func() *compactionSnapshotState {
		return &compactionSnapshotState{
			preCompleted:  map[int]bool{0: true},
			usedCompleted: map[int]bool{},
		}
	}

	state := newState()
	if i.snapshotCompletedItemMatches(model.ResponsesOutputSlot{Kind: "message", Text: "SAME", ItemID: w3v1StringPtr("msg_v1_done_B")}, state, "message") {
		t.Fatal("cross-ID terminal message with identical text must not match completed message by text fallback")
	}
	if state.usedCompleted[0] {
		t.Fatal("cross-ID rejection must not consume the completed item slot")
	}

	state = newState()
	if !i.snapshotCompletedItemMatches(model.ResponsesOutputSlot{Kind: "message", Text: "SAME", ItemID: w3v1StringPtr("msg_v1_done_A")}, state, "message") {
		t.Fatal("same-ID terminal message must still match the completed message")
	}
	if !state.usedCompleted[0] {
		t.Fatal("same-ID match must consume the completed item slot")
	}

	state = newState()
	if !i.snapshotCompletedItemMatches(model.ResponsesOutputSlot{Kind: "message", Text: "SAME"}, state, "message") {
		t.Fatal("slot without ID must still match completed message by text")
	}
}

func TestW3V1CrossIDSameTextCompactionSnapshotKeepsBothMessages(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_v1_cross_open","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_v1_stream_A","delta":"SAME"}`,
		`{"type":"response.completed","response":{"id":"resp_v1_cross_open","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_v1_terminal_B","type":"message","role":"assistant","content":[{"type":"output_text","text":"SAME"}]},` +
			`{"id":"cmp_v1_cross_C","type":"compaction","encrypted_content":"gAAAA_v1_cross_C"}` +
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
			lifecycle = append(lifecycle, "added:"+ev.Item.Type+":"+ev.Item.ID)
		case "response.output_item.done":
			lifecycle = append(lifecycle, "done:"+ev.Item.Type+":"+ev.Item.ID)
		}
	}
	wantLifecycle := []string{
		"added:message:msg_v1_stream_A",
		"done:message:msg_v1_stream_A",
		"added:message:msg_v1_terminal_B",
		"done:message:msg_v1_terminal_B",
		"added:compaction:cmp_v1_cross_C",
		"done:compaction:cmp_v1_cross_C",
	}
	if strings.Join(lifecycle, "|") != strings.Join(wantLifecycle, "|") {
		t.Fatalf("cross-ID same-text SSE lifecycle drifted:\n got=%v\nwant=%v\nraw=%s", lifecycle, wantLifecycle, raw)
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
		decoded.Output[0].ID != "msg_v1_stream_A" || decoded.Output[0].Content[0].Text != "SAME" ||
		decoded.Output[1].ID != "msg_v1_terminal_B" || decoded.Output[1].Content[0].Text != "SAME" ||
		decoded.Output[2].ID != "cmp_v1_cross_C" || decoded.Output[2].EncryptedContent != "gAAAA_v1_cross_C" {
		t.Fatalf("cross-ID same-text aggregate lost or merged items: %s", body)
	}
}

func TestW3V1CrossIDSameTextCompletedMessageSnapshotKeepsBothMessages(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_v1_cross_done","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg_v1_done_A","delta":"SAME"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"cmp_v1_done_C","type":"compaction","encrypted_content":"gAAAA_v1_done_C"}}`,
		`{"type":"response.completed","response":{"id":"resp_v1_cross_done","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_v1_done_B","type":"message","role":"assistant","content":[{"type":"output_text","text":"SAME"}]},` +
			`{"id":"cmp_v1_done_C","type":"compaction","encrypted_content":"gAAAA_v1_done_C"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	events := parseR1SSE(t, raw)
	seenDone := map[string]bool{}
	for _, ev := range events {
		if ev.Type == "response.output_item.done" && ev.Item != nil {
			seenDone[ev.Item.Type+":"+ev.Item.ID] = true
		}
	}
	if !seenDone["message:msg_v1_done_A"] || !seenDone["message:msg_v1_done_B"] || !seenDone["compaction:cmp_v1_done_C"] {
		t.Fatalf("completed cross-ID same-text message was swallowed: done=%v raw=%s", seenDone, raw)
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
		decoded.Output[0].ID != "msg_v1_done_A" || decoded.Output[0].Content[0].Text != "SAME" ||
		decoded.Output[1].ID != "msg_v1_done_B" || decoded.Output[1].Content[0].Text != "SAME" ||
		decoded.Output[2].ID != "cmp_v1_done_C" || decoded.Output[2].EncryptedContent != "gAAAA_v1_done_C" {
		t.Fatalf("completed cross-ID same-text aggregate lost or merged items: %s", body)
	}
}

func TestW3V1MergeResponsesOutputSlotSameIDUpdatedCompactionKeepsSnapshot(t *testing.T) {
	existing := model.ResponsesOutputSlot{
		Kind: "compaction",
		Raw:  json.RawMessage(`{"id":"cmp_v1_same","type":"compaction","encrypted_content":"gAAAA_old","vendor":"keep"}`),
	}
	snapshot := model.ResponsesOutputSlot{
		Kind: "compaction",
		Raw:  json.RawMessage(`{"id":"cmp_v1_same","type":"compaction","encrypted_content":"gAAAA_new","vendor":"updated"}`),
	}
	merged := mergeResponsesOutputSlot(existing, snapshot)
	if string(merged.Raw) != string(snapshot.Raw) {
		t.Fatalf("same-ID updated compaction kept stale streamed bytes:\n got=%s\nwant=%s", merged.Raw, snapshot.Raw)
	}
}

func TestW3V1MergeResponsesOutputSlotSameIDCanonicalReorderedKeepsExistingRaw(t *testing.T) {
	existing := model.ResponsesOutputSlot{
		Kind: "compaction",
		Raw:  json.RawMessage(`{"id":"cmp_v1_reorder","type":"compaction","encrypted_content":"gAAAA_reorder","vendor":"keep"}`),
	}
	snapshot := model.ResponsesOutputSlot{
		Kind: "compaction",
		Raw:  json.RawMessage(`{"vendor":"keep","encrypted_content":"gAAAA_reorder","type":"compaction","id":"cmp_v1_reorder"}`),
	}
	merged := mergeResponsesOutputSlot(existing, snapshot)
	if string(merged.Raw) != string(existing.Raw) {
		t.Fatalf("canonical-equal reordered compaction should keep original streamed bytes:\n got=%s\nwant=%s", merged.Raw, existing.Raw)
	}
}

func TestW3V1CompactionSameIDTerminalUpdatePreservesUpdatedPayload(t *testing.T) {
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_v1_cmp_update","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_v1_same","type":"compaction","encrypted_content":"gAAAA_v1_old","vendor":"keep"}}`,
		`{"type":"response.completed","response":{"id":"resp_v1_cmp_update","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_v1_cmp_update","type":"message","role":"assistant","content":[{"type":"output_text","text":"DONE"}]},` +
			`{"id":"cmp_v1_same","type":"compaction","encrypted_content":"gAAAA_v1_new","vendor":"updated"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	_ = raw
	body := r1AggregateJSON(t, in)
	var decoded struct {
		Output []struct {
			ID               string `json:"id"`
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
			Vendor           string `json:"vendor"`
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
		decoded.Output[0].ID != "msg_v1_cmp_update" || decoded.Output[0].Content[0].Text != "DONE" ||
		decoded.Output[1].ID != "cmp_v1_same" || decoded.Output[1].EncryptedContent != "gAAAA_v1_new" ||
		decoded.Output[1].Vendor != "updated" {
		t.Fatalf("same-ID updated compaction payload was overwritten by stale streamed bytes: %s", body)
	}
	if strings.Contains(string(body), "gAAAA_v1_old") {
		t.Fatalf("aggregated JSON still carries stale compaction payload: %s", body)
	}
}

func TestW3V1CompactionSameIDCanonicalReorderedKeepsOriginalStreamedBytes(t *testing.T) {
	originalRaw := `"id":"cmp_v1_reorder","type":"compaction","encrypted_content":"gAAAA_v1_reorder","vendor":"keep"`
	raw, in := runR1OutboundInbound(t, []string{
		`{"type":"response.created","response":{"id":"resp_v1_cmp_reorder","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{` + originalRaw + `}}`,
		`{"type":"response.completed","response":{"id":"resp_v1_cmp_reorder","object":"response","model":"gpt-5.6-sol","status":"completed","output":[` +
			`{"id":"msg_v1_cmp_reorder","type":"message","role":"assistant","content":[{"type":"output_text","text":"DONE"}]},` +
			`{"vendor":"keep","encrypted_content":"gAAAA_v1_reorder","type":"compaction","id":"cmp_v1_reorder"}` +
			`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	})
	_ = raw
	body := r1AggregateJSON(t, in)
	if !strings.Contains(string(body), `{`+originalRaw+`}`) {
		t.Fatalf("canonical-equal reordered compaction did not keep original streamed bytes: %s", body)
	}
}
