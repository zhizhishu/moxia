package openai

import (
	"context"
	"reflect"
	"strings"
	"testing"

	inboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// A Responses upstream may stream raw reasoning content parts
// (response.reasoning_text.delta, the `content[]` entry keyed by content_index)
// instead of — or alongside — the curated summary stream
// (response.reasoning_summary_text.delta). Both are legitimate incremental
// reasoning and must land on the same internal ReasoningContent channel. The raw
// channel used to fall through to the default branch: the delta was dropped, the
// chunk carried nothing, so a reasoning-only turn streamed nothing to the client
// until the terminal event and the relay counted zero stream progress. These tests
// pin the delta passthrough, its parity with the existing summary handling, and
// that the normal text output plus the terminal/reasoning aggregation do not move.

func reasoningTextDeltaEvent(delta string) string {
	return `{"type":"response.reasoning_text.delta","item_id":"rs_raw","output_index":0,"content_index":0,"delta":"` + delta + `"}`
}

func reasoningSummaryDeltaEvent(delta string) string {
	return `{"type":"response.reasoning_summary_text.delta","item_id":"rs_sum","output_index":0,"summary_index":0,"delta":"` + delta + `"}`
}

func transformResponsesEvent(t *testing.T, eventJSON string) (*model.InternalLLMResponse, *ResponseOutbound) {
	t.Helper()
	outbound := &ResponseOutbound{}
	chunk, err := outbound.TransformStream(context.Background(), []byte(eventJSON))
	if err != nil {
		t.Fatalf("TransformStream(%s): %v", eventJSON, err)
	}
	return chunk, outbound
}

// TestResponseStreamReasoningTextDeltaPassesThroughAsReasoning is the core fix:
// a response.reasoning_text.delta chunk must be a valid assistant reasoning delta
// (never dropped, never leaked into text content or tool calls) and must register
// as reasoning stream progress.
func TestResponseStreamReasoningTextDeltaPassesThroughAsReasoning(t *testing.T) {
	chunk, outbound := transformResponsesEvent(t, reasoningTextDeltaEvent("raw step A"))

	if chunk == nil {
		t.Fatal("response.reasoning_text.delta must not be dropped")
	}
	if chunk.Object != "chat.completion.chunk" {
		t.Fatalf("expected a chat.completion.chunk, got %q", chunk.Object)
	}
	if len(chunk.Choices) != 1 {
		t.Fatalf("expected exactly one choice, got %#v", chunk.Choices)
	}
	choice := chunk.Choices[0]
	if choice.Index != 0 || choice.Delta == nil {
		t.Fatalf("expected choice 0 with a delta, got %#v", choice)
	}
	delta := choice.Delta
	if delta.Role != "assistant" {
		t.Fatalf("expected assistant role, got %q", delta.Role)
	}
	if delta.ReasoningContent == nil || *delta.ReasoningContent != "raw step A" {
		t.Fatalf("expected the raw reasoning delta passed through verbatim, got %#v", delta.ReasoningContent)
	}
	// Raw reasoning must not be reclassified as visible text or a tool call, and a
	// delta is not a terminal choice.
	if delta.Content.Content != nil {
		t.Fatalf("reasoning delta must not set text content, got %q", *delta.Content.Content)
	}
	if len(delta.ToolCalls) != 0 {
		t.Fatalf("reasoning delta must not emit tool calls, got %#v", delta.ToolCalls)
	}
	if choice.FinishReason != nil {
		t.Fatalf("reasoning delta must not carry a finish reason, got %q", *choice.FinishReason)
	}
	// hasReasoningStream is what marks stream progress and keeps the terminal
	// snapshot from double-counting reasoning already streamed.
	if !outbound.hasReasoningStream {
		t.Fatal("a non-empty reasoning_text delta must mark the reasoning stream as started")
	}
}

// TestResponseStreamReasoningTextDeltaMatchesSummaryHandling pins the reuse: the
// raw channel produces a chunk byte-identical (struct-identical) to the one the
// already-shipping summary channel produces for the same delta.
func TestResponseStreamReasoningTextDeltaMatchesSummaryHandling(t *testing.T) {
	raw, rawOutbound := transformResponsesEvent(t, reasoningTextDeltaEvent("step"))
	summary, summaryOutbound := transformResponsesEvent(t, reasoningSummaryDeltaEvent("step"))

	if !reflect.DeepEqual(raw, summary) {
		t.Fatalf("reasoning_text delta chunk must match the summary chunk shape:\nraw:     %#v\nsummary: %#v", raw, summary)
	}
	if summary == nil || len(summary.Choices) != 1 || summary.Choices[0].Delta == nil ||
		summary.Choices[0].Delta.ReasoningContent == nil ||
		*summary.Choices[0].Delta.ReasoningContent != "step" {
		t.Fatalf("existing summary handling changed, got %#v", summary)
	}
	if rawOutbound.hasReasoningStream != summaryOutbound.hasReasoningStream || !rawOutbound.hasReasoningStream {
		t.Fatalf("reasoning progress flag diverges: raw=%v summary=%v",
			rawOutbound.hasReasoningStream, summaryOutbound.hasReasoningStream)
	}
}

// TestResponseStreamReasoningTextDeltaParityOnEmptyDelta keeps the empty-delta edge
// identical too: the chunk is still emitted with an empty ReasoningContent (exactly
// what the summary channel does today) and neither channel marks reasoning progress.
func TestResponseStreamReasoningTextDeltaParityOnEmptyDelta(t *testing.T) {
	raw, rawOutbound := transformResponsesEvent(t, reasoningTextDeltaEvent(""))
	summary, summaryOutbound := transformResponsesEvent(t, reasoningSummaryDeltaEvent(""))

	if !reflect.DeepEqual(raw, summary) {
		t.Fatalf("empty reasoning_text delta must match empty summary delta:\nraw:     %#v\nsummary: %#v", raw, summary)
	}
	if raw == nil || len(raw.Choices) != 1 || raw.Choices[0].Delta == nil ||
		raw.Choices[0].Delta.ReasoningContent == nil || *raw.Choices[0].Delta.ReasoningContent != "" {
		t.Fatalf("expected an empty reasoning fragment, got %#v", raw)
	}
	if rawOutbound.hasReasoningStream || summaryOutbound.hasReasoningStream {
		t.Fatalf("an empty delta must not mark reasoning progress (summary semantics): raw=%v summary=%v",
			rawOutbound.hasReasoningStream, summaryOutbound.hasReasoningStream)
	}
}

// driveResponsesStreamEvents pushes upstream SSE events through the real
// upstream -> internal -> client path and returns the client-facing SSE bytes plus
// the aggregated internal response the relay would log.
func driveResponsesStreamEvents(t *testing.T, upstreamEvents []string) (string, *model.InternalLLMResponse) {
	t.Helper()

	outbound := &ResponseOutbound{}
	inbound := &inboundOpenAI.ResponseInbound{}

	var client strings.Builder
	for _, ev := range upstreamEvents {
		internal, err := outbound.TransformStream(context.Background(), []byte(ev))
		if err != nil {
			t.Fatalf("outbound TransformStream(%s): %v", ev, err)
		}
		if internal == nil {
			t.Fatalf("upstream event %s produced no internal chunk", ev)
		}
		chunk, err := inbound.TransformStream(context.Background(), internal)
		if err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
		client.Write(chunk)
	}

	done, err := inbound.TransformStream(context.Background(), &model.InternalLLMResponse{Object: "[DONE]"})
	if err != nil {
		t.Fatalf("inbound TransformStream([DONE]): %v", err)
	}
	client.Write(done)

	aggregated, err := inbound.GetInternalResponse(context.Background())
	if err != nil {
		t.Fatalf("GetInternalResponse: %v", err)
	}
	if aggregated == nil || len(aggregated.Choices) == 0 || aggregated.Choices[0].Message == nil {
		t.Fatalf("expected an aggregated response, got %#v", aggregated)
	}
	return client.String(), aggregated
}

func driveReasoningStream(t *testing.T, reasoningEvent func(delta string) string) (string, *model.InternalLLMResponse) {
	t.Helper()
	return driveResponsesStreamEvents(t, []string{
		`{"type":"response.created","response":{"id":"resp_1","object":"response","model":"gpt-5.6","status":"in_progress"}}`,
		reasoningEvent("weigh"),
		reasoningEvent(" options"),
		`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"answer"}`,
		`{"type":"response.completed","response":{"id":"resp_1","object":"response","model":"gpt-5.6","status":"completed","output":[]}}`,
	})
}

// TestResponseStreamReasoningTextDeltaReachesClientAndAggregates proves the raw
// delta is not merely parsed: it reaches the client as a reasoning stream and is
// aggregated into the stored reasoning content, while the visible text output and
// the clean stop finish are untouched.
func TestResponseStreamReasoningTextDeltaReachesClientAndAggregates(t *testing.T) {
	client, aggregated := driveReasoningStream(t, reasoningTextDeltaEvent)

	if !strings.Contains(client, "response.reasoning_summary_text.delta") {
		t.Fatalf("raw reasoning must reach the client as a reasoning stream, got %q", client)
	}
	if !strings.Contains(client, "weigh") || !strings.Contains(client, " options") {
		t.Fatalf("raw reasoning fragments missing from the client stream, got %q", client)
	}

	message := aggregated.Choices[0].Message
	if message.ReasoningContent == nil || *message.ReasoningContent != "weigh options" {
		t.Fatalf("expected the raw reasoning deltas aggregated in order, got %#v", message.ReasoningContent)
	}
	if message.Content.Content == nil || *message.Content.Content != "answer" {
		t.Fatalf("normal text output must be unaffected, got %#v", message.Content.Content)
	}
	if finish := aggregated.Choices[0].FinishReason; finish == nil || *finish != "stop" {
		t.Fatalf("expected a clean stop finish, got %#v", finish)
	}
}

// TestResponseStreamReasoningTextDeltaAggregatesLikeSummary pins parity end to end:
// the same turn streamed through the raw channel and through the summary channel
// aggregates to the same reasoning content, text content and finish reason.
func TestResponseStreamReasoningTextDeltaAggregatesLikeSummary(t *testing.T) {
	_, raw := driveReasoningStream(t, reasoningTextDeltaEvent)
	_, summary := driveReasoningStream(t, reasoningSummaryDeltaEvent)

	rawMessage := raw.Choices[0].Message
	summaryMessage := summary.Choices[0].Message
	if !reflect.DeepEqual(rawMessage.ReasoningContent, summaryMessage.ReasoningContent) {
		t.Fatalf("aggregated reasoning diverges: raw=%#v summary=%#v",
			rawMessage.ReasoningContent, summaryMessage.ReasoningContent)
	}
	if !reflect.DeepEqual(rawMessage.Content, summaryMessage.Content) {
		t.Fatalf("aggregated content diverges: raw=%#v summary=%#v", rawMessage.Content, summaryMessage.Content)
	}
	if !reflect.DeepEqual(raw.Choices[0].FinishReason, summary.Choices[0].FinishReason) {
		t.Fatalf("aggregated finish reason diverges: raw=%#v summary=%#v",
			raw.Choices[0].FinishReason, summary.Choices[0].FinishReason)
	}
}

// TestResponseStreamReasoningTextDeltaNotDoubleCountedAtTerminal guards the final
// aggregation semantic the summary channel already relies on: once reasoning has
// streamed, the terminal snapshot must not lift the same reasoning again, so the
// aggregated reasoning text appears exactly once.
func TestResponseStreamReasoningTextDeltaNotDoubleCountedAtTerminal(t *testing.T) {
	_, aggregated := driveResponsesStreamEvents(t, []string{
		reasoningTextDeltaEvent("abc"),
		`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"hi"}`,
		`{"type":"response.completed","response":{"id":"resp_1","object":"response","model":"gpt-5.6","status":"completed","output":[` +
			`{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"abc"}]},` +
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}]}}`,
	})

	message := aggregated.Choices[0].Message
	if message.ReasoningContent == nil || *message.ReasoningContent != "abc" {
		t.Fatalf("reasoning must be aggregated exactly once, got %#v", message.ReasoningContent)
	}
	if message.Content.Content == nil || *message.Content.Content != "hi" {
		t.Fatalf("text output must be aggregated exactly once, got %#v", message.Content.Content)
	}
}
