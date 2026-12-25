package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestWave3Q1TerminalOnlyCompactionWithIDDoesNotPanic(t *testing.T) {
	o := &ResponseOutbound{}
	if _, err := o.TransformStream(context.Background(), []byte(`{"type":"response.created","response":{"id":"resp_q1","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`)); err != nil {
		t.Fatalf("response.created: %v", err)
	}
	completed := `{"type":"response.completed","response":{"id":"resp_q1","object":"response","model":"gpt-5.6-sol","status":"completed","output":[{"id":"cmp_q1_terminal","type":"compaction","encrypted_content":"gAAAAterminal"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
	resp, err := o.TransformStream(context.Background(), []byte(completed))
	if err != nil {
		t.Fatalf("response.completed: %v", err)
	}
	if resp == nil || len(resp.Choices) != 1 || resp.Choices[0].Delta == nil {
		t.Fatalf("expected terminal compaction delta, got %#v", resp)
	}
	delta := resp.Choices[0].Delta
	if len(delta.ResponsesCompactionItems) != 1 {
		t.Fatalf("terminal compaction items=%d, want 1: %#v", len(delta.ResponsesCompactionItems), delta)
	}
	if !strings.Contains(string(delta.ResponsesCompactionItems[0]), "gAAAAterminal") {
		t.Fatalf("terminal compaction item changed: %s", delta.ResponsesCompactionItems[0])
	}
	if len(delta.ResponsesCompactionItemSlots) != 1 || delta.ResponsesCompactionItemSlots[0].SourceSlot != "idx:0" {
		t.Fatalf("terminal compaction slot=%#v", delta.ResponsesCompactionItemSlots)
	}
}

func TestWave3Q1TerminalCompactionIDPrependKeepsNewID(t *testing.T) {
	o := &ResponseOutbound{}
	if _, err := o.TransformStream(context.Background(), []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_old","type":"compaction","encrypted_content":"gAAAAold"}}`)); err != nil {
		t.Fatalf("streamed compaction: %v", err)
	}
	completed := `{"type":"response.completed","response":{"id":"resp_q1_prepend","object":"response","model":"gpt-5.6-sol","status":"completed","output":[{"id":"cmp_new","type":"compaction","encrypted_content":"gAAAAnew"},{"id":"cmp_old","type":"compaction","encrypted_content":"gAAAAold"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
	resp, err := o.TransformStream(context.Background(), []byte(completed))
	if err != nil {
		t.Fatalf("response.completed: %v", err)
	}
	if resp == nil || len(resp.Choices) != 1 || resp.Choices[0].Delta == nil {
		t.Fatalf("expected terminal delta, got %#v", resp)
	}
	items := resp.Choices[0].Delta.ResponsesCompactionItems
	if len(items) != 1 {
		t.Fatalf("terminal compaction items=%d, want only prepended cmp_new: %s", len(items), items)
	}
	var got struct {
		ID               string `json:"id"`
		EncryptedContent string `json:"encrypted_content"`
	}
	if err := json.Unmarshal(items[0], &got); err != nil {
		t.Fatalf("decode kept item: %v", err)
	}
	if got.ID != "cmp_new" || got.EncryptedContent != "gAAAAnew" {
		t.Fatalf("wrong compaction kept: %+v raw=%s", got, items[0])
	}
	slots := resp.Choices[0].Delta.ResponsesCompactionItemSlots
	if len(slots) != 1 || slots[0].SourceSlot != "idx:0" {
		t.Fatalf("kept slot=%#v", slots)
	}
}

func TestWave3Q1TerminalAnonymousPrependNotSwallowedByStreamedIDIndex(t *testing.T) {
	o := &ResponseOutbound{}
	if _, err := o.TransformStream(context.Background(), []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_old_id","type":"compaction","encrypted_content":"gAAAAold_id"}}`)); err != nil {
		t.Fatalf("streamed ID compaction: %v", err)
	}
	completed := `{"type":"response.completed","response":{"id":"resp_q1_anon_prepend","object":"response","model":"gpt-5.6-sol","status":"completed","output":[{"type":"compaction","encrypted_content":"gAAAAnew_anon"},{"id":"cmp_old_id","type":"compaction","encrypted_content":"gAAAAold_id"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
	resp, err := o.TransformStream(context.Background(), []byte(completed))
	if err != nil {
		t.Fatalf("response.completed: %v", err)
	}
	if resp == nil || len(resp.Choices) != 1 || resp.Choices[0].Delta == nil {
		t.Fatalf("expected terminal delta, got %#v", resp)
	}
	items := resp.Choices[0].Delta.ResponsesCompactionItems
	if len(items) != 1 || !strings.Contains(string(items[0]), "gAAAAnew_anon") {
		t.Fatalf("prepended anonymous compaction swallowed by old ID slot: %s", items)
	}
}

func TestWave3Q1TerminalAnonymousCompactionDedupOneToOne(t *testing.T) {
	o := &ResponseOutbound{}
	if _, err := o.TransformStream(context.Background(), []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"compaction","encrypted_content":"gAAAAanon_streamed"}}`)); err != nil {
		t.Fatalf("streamed anonymous compaction: %v", err)
	}
	completed := `{"type":"response.completed","response":{"id":"resp_q1_anon","object":"response","model":"gpt-5.6-sol","status":"completed","output":[{"type":"compaction","encrypted_content":"gAAAAanon_streamed"},{"type":"compaction","encrypted_content":"gAAAAanon_terminal_only"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`
	resp, err := o.TransformStream(context.Background(), []byte(completed))
	if err != nil {
		t.Fatalf("response.completed: %v", err)
	}
	if resp == nil || len(resp.Choices) != 1 || resp.Choices[0].Delta == nil {
		t.Fatalf("expected terminal delta, got %#v", resp)
	}
	items := resp.Choices[0].Delta.ResponsesCompactionItems
	if len(items) != 1 || !strings.Contains(string(items[0]), "gAAAAanon_terminal_only") {
		t.Fatalf("anonymous one-to-one dedup drifted: %s", items)
	}
}

func TestWave3Q1TerminalCompactionNonStreamEntry(t *testing.T) {
	o := &ResponseOutbound{}
	body := `{"id":"resp_q1_ns","object":"response","model":"gpt-5.6-sol","status":"completed","output":[{"id":"cmp_ns","type":"compaction","encrypted_content":"gAAAA_ns"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	httpResp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	resp, err := o.TransformResponse(context.Background(), httpResp)
	if err != nil {
		t.Fatalf("non-stream TransformResponse: %v", err)
	}
	if resp == nil || len(resp.Choices) != 1 || len(resp.Choices[0].Message.ResponsesCompactionItems) != 1 {
		t.Fatalf("non-stream compaction lost: %#v", resp)
	}
	if !o.UpstreamTerminalObserved() {
		t.Fatal("non-stream response must count as a real upstream terminal")
	}
}
