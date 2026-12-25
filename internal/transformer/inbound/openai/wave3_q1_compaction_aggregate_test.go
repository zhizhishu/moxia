package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	outboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func TestWave3Q1TerminalOnlyCompactionPreservesMessageBoundaries(t *testing.T) {
	out := &outboundOpenAI.ResponseOutbound{}
	in := &ResponseInbound{}
	feed := func(raw string) {
		t.Helper()
		internal, err := out.TransformStream(context.Background(), []byte(raw))
		if err != nil {
			t.Fatalf("outbound TransformStream(%s): %v", raw, err)
		}
		if internal == nil {
			return
		}
		if _, err := in.TransformStream(context.Background(), internal); err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
	}
	feed(`{"type":"response.created","response":{"id":"resp_q1_order","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`)
	feed(`{"type":"response.completed","response":{"id":"resp_q1_order","object":"response","model":"gpt-5.6-sol","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"A"}]},{"type":"compaction","encrypted_content":"gAAAAmid_q1"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"B"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
	if _, err := in.TransformStream(context.Background(), &model.InternalLLMResponse{Object: "[DONE]"}); err != nil {
		t.Fatalf("inbound [DONE]: %v", err)
	}
	internal, err := in.GetInternalResponse(context.Background())
	if err != nil || internal == nil || len(internal.Choices) == 0 || internal.Choices[0].Message == nil {
		t.Fatalf("aggregate response: %v %#v", err, internal)
	}
	msg := internal.Choices[0].Message
	if len(msg.ResponsesOutputSlots) != 3 {
		t.Fatalf("source slots=%#v, want 3 ordered slots", msg.ResponsesOutputSlots)
	}
	if msg.ResponsesOutputSlots[0].Kind != "message" || msg.ResponsesOutputSlots[0].Text != "A" ||
		msg.ResponsesOutputSlots[1].Kind != "compaction" ||
		msg.ResponsesOutputSlots[2].Kind != "message" || msg.ResponsesOutputSlots[2].Text != "B" {
		t.Fatalf("slot order/boundaries drifted: %#v", msg.ResponsesOutputSlots)
	}
	raw, err := in.TransformResponse(context.Background(), internal)
	if err != nil {
		t.Fatalf("inbound TransformResponse: %v", err)
	}
	var decoded struct {
		Output []struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
			Content          []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode output: %v body=%s", err, raw)
	}
	if len(decoded.Output) != 3 ||
		decoded.Output[0].Type != "message" || decoded.Output[0].Content[0].Text != "A" ||
		decoded.Output[1].Type != "compaction" || decoded.Output[1].EncryptedContent != "gAAAAmid_q1" ||
		decoded.Output[2].Type != "message" || decoded.Output[2].Content[0].Text != "B" {
		t.Fatalf("aggregated output order drifted: %s", raw)
	}
}

func TestWave3Q1TerminalOnlyCompactionNonStreamAggregateEntry(t *testing.T) {
	body := `{"id":"resp_q1_order_ns","object":"response","model":"gpt-5.6-sol","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"A"}]},{"type":"compaction","encrypted_content":"gAAAAmid_ns"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"B"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	out := &outboundOpenAI.ResponseOutbound{}
	internal, err := out.TransformResponse(context.Background(), &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	})
	if err != nil {
		t.Fatalf("outbound TransformResponse: %v", err)
	}
	in := &ResponseInbound{}
	raw, err := in.TransformResponse(context.Background(), internal)
	if err != nil {
		t.Fatalf("inbound TransformResponse: %v", err)
	}
	var decoded struct {
		Output []struct {
			Type string `json:"type"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode output: %v body=%s", err, raw)
	}
	if len(decoded.Output) != 3 || decoded.Output[0].Type != "message" || decoded.Output[1].Type != "compaction" || decoded.Output[2].Type != "message" {
		t.Fatalf("non-stream aggregate order drifted: %s", raw)
	}
}
