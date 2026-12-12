package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	inboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Meta's Muse stream is a plain Responses stream, but the client is a plain Chat client: the
// reasoning summary must reach it exactly once, the three parallel tool calls must keep three
// distinct tool_calls[].index slots (a shared index collapses them), and the non-stream body of
// the same turn must number its tool calls the same way. Captured shape per
// dev.meta.ai/docs/reasoning and /docs/protocols/responses (checked 2026-12-12).

const metaReasoningOutputItem = `{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"Plan: run three tools."}],"content":[],"encrypted_content":"gAAAAmeta"}`

const metaBashOutputItem = `{"id":"fc_1","type":"function_call","call_id":"call_bash","name":"Bash","status":"completed","arguments":"{\"command\":\"ls\"}"}`

const metaSearchOutputItem = `{"id":"fc_2","type":"function_call","call_id":"call_search","name":"ToolSearch","status":"completed","arguments":"{\"query\":\"x\"}"}`

const metaTodoOutputItem = `{"id":"fc_3","type":"function_call","call_id":"call_todo","name":"TodoWrite","status":"completed","arguments":"{\"todos\":[]}"}`

// metaMuseStreamEvents is one Meta turn in wire order: summary deltas, the encrypted reasoning
// item, three parallel function calls whose argument deltas interleave, then the terminal event.
func metaMuseStreamEvents() []string {
	return []string{
		`{"type":"response.created","response":{"id":"resp_1","model":"muse-spark-1.3","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"content":[]}}`,
		`{"type":"response.reasoning_summary_part.added","item_id":"rs_1","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`,
		`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"Plan: "}`,
		`{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"run three tools."}`,
		`{"type":"response.reasoning_summary_text.done","item_id":"rs_1","output_index":0,"summary_index":0,"text":"Plan: run three tools."}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + metaReasoningOutputItem + `}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_bash","name":"Bash","status":"in_progress","arguments":""}}`,
		`{"type":"response.output_item.added","output_index":2,"item":{"id":"fc_2","type":"function_call","call_id":"call_search","name":"ToolSearch","status":"in_progress","arguments":""}}`,
		`{"type":"response.output_item.added","output_index":3,"item":{"id":"fc_3","type":"function_call","call_id":"call_todo","name":"TodoWrite","status":"in_progress","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"command\":"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_3","output_index":3,"delta":"{\"todos\":"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_2","output_index":2,"delta":"{\"query\":"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"\"ls\"}"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_3","output_index":3,"delta":"[]}"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_2","output_index":2,"delta":"\"x\"}"}`,
		`{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":1,"arguments":"{\"command\":\"ls\"}"}`,
		`{"type":"response.function_call_arguments.done","item_id":"fc_2","output_index":2,"arguments":"{\"query\":\"x\"}"}`,
		`{"type":"response.function_call_arguments.done","item_id":"fc_3","output_index":3,"arguments":"{\"todos\":[]}"}`,
		`{"type":"response.output_item.done","output_index":1,"item":` + metaBashOutputItem + `}`,
		`{"type":"response.output_item.done","output_index":2,"item":` + metaSearchOutputItem + `}`,
		`{"type":"response.output_item.done","output_index":3,"item":` + metaTodoOutputItem + `}`,
		`{"type":"response.completed","response":{"id":"resp_1","model":"muse-spark-1.3","status":"completed","output":[` +
			metaReasoningOutputItem + `,` + metaBashOutputItem + `,` + metaSearchOutputItem + `,` + metaTodoOutputItem +
			`],"usage":{"input_tokens":10,"output_tokens":20,"total_tokens":30,"output_tokens_details":{"reasoning_tokens":5}}}}`,
	}
}

// driveMetaResponsesStreamToChat replays those upstream events through the real outbound and then
// the Chat client encoder, and returns the client SSE bytes plus the aggregated internal response.
func driveMetaResponsesStreamToChat(t *testing.T) (string, *model.InternalLLMResponse) {
	t.Helper()

	outbound := &ResponseOutbound{}
	inbound := &inboundOpenAI.ChatInbound{}

	var client strings.Builder
	for _, event := range metaMuseStreamEvents() {
		internal, err := outbound.TransformStream(context.Background(), []byte(event))
		if err != nil {
			t.Fatalf("outbound TransformStream(%s): %v", event, err)
		}
		if internal == nil {
			continue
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
		t.Fatalf("expected an aggregated chat response, got %#v", aggregated)
	}
	return client.String(), aggregated
}

// metaChatFrames decodes the client-facing Chat SSE bytes into internal chunks.
func metaChatFrames(t *testing.T, wire string) []model.InternalLLMResponse {
	t.Helper()

	var frames []model.InternalLLMResponse
	for _, block := range strings.Split(wire, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		payload, ok := strings.CutPrefix(block, "data: ")
		if !ok {
			t.Fatalf("unexpected Chat SSE block %q", block)
		}
		if payload == "[DONE]" {
			continue
		}
		var frame model.InternalLLMResponse
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			t.Fatalf("chat frame %q is not JSON: %v", payload, err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func TestMetaResponsesStreamToChatClientKeepsReasoningAndParallelTools(t *testing.T) {
	wantIDs := []string{"call_bash", "call_search", "call_todo"}
	wantNames := []string{"Bash", "ToolSearch", "TodoWrite"}
	wantArguments := []string{`{"command":"ls"}`, `{"query":"x"}`, `{"todos":[]}`}
	wantReasoning := "Plan: run three tools."

	t.Run("streamed to a chat client", func(t *testing.T) {
		wire, aggregated := driveMetaResponsesStreamToChat(t)
		if !strings.HasSuffix(wire, "data: [DONE]\n\n") {
			t.Fatalf("client wire must end with the [DONE] frame, got %q", wire)
		}

		var reasoning strings.Builder
		var finishReason *string
		var usage *model.Usage
		idsByIndex := map[int][]string{}
		namesByIndex := map[int][]string{}
		argsByIndex := map[int]string{}
		for _, frame := range metaChatFrames(t, wire) {
			if frame.Usage != nil {
				usage = frame.Usage
			}
			for _, choice := range frame.Choices {
				if choice.FinishReason != nil {
					finishReason = choice.FinishReason
				}
				if choice.Delta == nil {
					continue
				}
				if choice.Delta.Content.Content != nil && *choice.Delta.Content.Content != "" {
					t.Fatalf("a tool-only turn must not stream assistant text, got %q", *choice.Delta.Content.Content)
				}
				if choice.Delta.ReasoningContent != nil {
					reasoning.WriteString(*choice.Delta.ReasoningContent)
				}
				for _, toolCall := range choice.Delta.ToolCalls {
					if toolCall.ID != "" {
						idsByIndex[toolCall.Index] = append(idsByIndex[toolCall.Index], toolCall.ID)
					}
					if toolCall.Function.Name != "" {
						namesByIndex[toolCall.Index] = append(namesByIndex[toolCall.Index], toolCall.Function.Name)
					}
					argsByIndex[toolCall.Index] += toolCall.Function.Arguments
				}
			}
		}

		if got := reasoning.String(); got != wantReasoning {
			t.Fatalf("streamed reasoning = %q, want %q exactly once", got, wantReasoning)
		}
		if len(idsByIndex) != len(wantIDs) {
			t.Fatalf("tool_calls slots = %#v, want exactly 0..%d", idsByIndex, len(wantIDs)-1)
		}
		for index := range wantIDs {
			if got := namesByIndex[index]; !reflect.DeepEqual(got, []string{wantNames[index]}) {
				t.Fatalf("tool_calls[%d] names = %#v, want the name exactly once", index, got)
			}
			if len(idsByIndex[index]) == 0 {
				t.Fatalf("tool_calls[%d] never carried an id", index)
			}
			for _, id := range idsByIndex[index] {
				if id != wantIDs[index] {
					t.Fatalf("tool_calls[%d] id = %q, want %q", index, id, wantIDs[index])
				}
			}
			if got := argsByIndex[index]; got != wantArguments[index] {
				t.Fatalf("tool_calls[%d] arguments = %q, want %q", index, got, wantArguments[index])
			}
		}
		if finishReason == nil || *finishReason != "tool_calls" {
			t.Fatalf("finish_reason = %#v, want tool_calls", finishReason)
		}
		if usage == nil || usage.PromptTokens != 10 || usage.CompletionTokens != 20 {
			t.Fatalf("usage = %#v, want prompt_tokens 10 / completion_tokens 20", usage)
		}

		message := aggregated.Choices[0].Message
		if len(message.ToolCalls) != len(wantIDs) {
			t.Fatalf("aggregated tool calls = %#v, want %d", message.ToolCalls, len(wantIDs))
		}
		for index := range wantIDs {
			call := message.ToolCalls[index]
			if call.Index != index || call.ID != wantIDs[index] || call.Function.Name != wantNames[index] || call.Function.Arguments != wantArguments[index] {
				t.Fatalf("aggregated tool call %d = %#v, want index %d / %s / %s / %s",
					index, call, index, wantIDs[index], wantNames[index], wantArguments[index])
			}
		}
		if message.ReasoningContent == nil || *message.ReasoningContent != wantReasoning {
			t.Fatalf("aggregated reasoning = %#v, want %q", message.ReasoningContent, wantReasoning)
		}
		if finish := aggregated.Choices[0].FinishReason; finish == nil || *finish != "tool_calls" {
			t.Fatalf("aggregated finish_reason = %#v, want tool_calls", finish)
		}
	})

	t.Run("non-stream upstream keeps dense tool call indexes", func(t *testing.T) {
		body := `{"id":"resp_1","object":"response","model":"muse-spark-1.3","status":"completed","output":[` +
			metaReasoningOutputItem + `,` + metaBashOutputItem + `,` + metaSearchOutputItem + `,` + metaTodoOutputItem +
			`],"usage":{"input_tokens":10,"output_tokens":20,"total_tokens":30,"output_tokens_details":{"reasoning_tokens":5}}}`

		internal, err := (&ResponseOutbound{}).TransformResponse(context.Background(), &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
		})
		if err != nil {
			t.Fatalf("TransformResponse: %v", err)
		}
		if internal == nil || len(internal.Choices) != 1 || internal.Choices[0].Message == nil {
			t.Fatalf("unexpected non-stream conversion: %#v", internal)
		}

		message := internal.Choices[0].Message
		if len(message.ToolCalls) != len(wantIDs) {
			t.Fatalf("tool calls = %#v, want %d", message.ToolCalls, len(wantIDs))
		}
		for index := range wantIDs {
			call := message.ToolCalls[index]
			// A non-stream body re-streamed to a Chat or Anthropic client is merged by index, so a
			// shared zero index would collapse the three parallel calls into one.
			if call.Index != index {
				t.Fatalf("non-stream tool call %d has Index %d, want %d", index, call.Index, index)
			}
			if call.ID != wantIDs[index] || call.Function.Name != wantNames[index] || call.Function.Arguments != wantArguments[index] {
				t.Fatalf("non-stream tool call %d = %#v, want %s / %s / %s",
					index, call, wantIDs[index], wantNames[index], wantArguments[index])
			}
		}
		if message.ReasoningContent == nil || *message.ReasoningContent != wantReasoning {
			t.Fatalf("non-stream reasoning = %#v, want %q", message.ReasoningContent, wantReasoning)
		}
		if finish := internal.Choices[0].FinishReason; finish == nil || *finish != "tool_calls" {
			t.Fatalf("non-stream finish_reason = %#v, want tool_calls", finish)
		}
	})
}
