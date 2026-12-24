package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	inboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func alignRunStreamRoundTrip(t *testing.T, upstreamEvents []string) (string, *model.InternalLLMResponse) {
	t.Helper()

	outbound := &ResponseOutbound{}
	inbound := &inboundOpenAI.ResponseInbound{}
	var client strings.Builder
	for _, event := range upstreamEvents {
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
		t.Fatalf("inbound GetInternalResponse: %v", err)
	}
	if aggregated == nil || len(aggregated.Choices) == 0 || aggregated.Choices[0].Message == nil {
		t.Fatalf("expected an aggregated response, got %#v", aggregated)
	}
	return client.String(), aggregated
}

func alignParseSSE(t *testing.T, raw string) []ResponsesStreamEvent {
	t.Helper()

	var events []ResponsesStreamEvent
	for _, block := range strings.Split(raw, "\n\n") {
		for _, line := range strings.Split(block, "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			payload := strings.TrimPrefix(line, "data: ")
			if strings.TrimSpace(payload) == "[DONE]" {
				continue
			}
			var event ResponsesStreamEvent
			if err := json.Unmarshal([]byte(payload), &event); err != nil {
				t.Fatalf("decode client SSE event %q: %v", payload, err)
			}
			events = append(events, event)
		}
	}
	return events
}

func TestResponseStreamTerminalSnapshotAlignsStreamedToolsByIdentity(t *testing.T) {
	const (
		alphaArgs = `{"id":"alpha-1"}`
		betaArgs  = `{"key":"beta-1"}`
		freeInput = `const r = await tools.freeform();`
	)
	leadingMessage := `{"id":"msg_align_leading","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"leading message"}]}`
	alphaItem := fmt.Sprintf(`{"id":"fc_align_alpha","type":"function_call","call_id":"call_align_alpha","name":"lookup","arguments":%q,"status":"completed"}`, alphaArgs)
	betaItem := fmt.Sprintf(`{"id":"fc_align_beta","type":"function_call","call_id":"call_align_beta","name":"lookup","arguments":%q,"status":"completed"}`, betaArgs)
	freeItem := fmt.Sprintf(`{"id":"ctc_align_free","type":"custom_tool_call","call_id":"call_align_free","name":"freeform","input":%q,"status":"completed"}`, freeInput)

	events := []string{
		`{"type":"response.created","response":{"id":"resp_align","object":"response","model":"gpt-5.5","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_align_alpha","type":"function_call","call_id":"call_align_alpha","name":"lookup","arguments":"","status":"in_progress"}}`,
		fmt.Sprintf(`{"type":"response.function_call_arguments.delta","item_id":"fc_align_alpha","output_index":0,"delta":%q}`, alphaArgs),
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":%s}`, alphaItem),
		`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_align_beta","type":"function_call","call_id":"call_align_beta","name":"lookup","arguments":"","status":"in_progress"}}`,
		fmt.Sprintf(`{"type":"response.function_call_arguments.delta","item_id":"fc_align_beta","output_index":1,"delta":%q}`, betaArgs),
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":1,"item":%s}`, betaItem),
		`{"type":"response.output_item.added","output_index":2,"item":{"id":"ctc_align_free","type":"custom_tool_call","call_id":"call_align_free","name":"freeform","input":"","status":"in_progress"}}`,
		fmt.Sprintf(`{"type":"response.custom_tool_call_input.delta","item_id":"ctc_align_free","output_index":2,"delta":%q}`, freeInput),
		fmt.Sprintf(`{"type":"response.custom_tool_call_input.done","item_id":"ctc_align_free","output_index":2,"call_id":"call_align_free","name":"freeform","input":%q}`, freeInput),
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":2,"item":%s}`, freeItem),
		fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_align","object":"response","model":"gpt-5.5","status":"completed","output":[%s,%s,%s,%s],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`, leadingMessage, alphaItem, betaItem, freeItem),
	}

	clientSSE, _ := alignRunStreamRoundTrip(t, events)
	added := map[string]int{}
	done := map[string]int{}
	doneItems := map[string]ResponsesItem{}
	for _, event := range alignParseSSE(t, clientSSE) {
		if event.Item == nil {
			continue
		}
		if event.Item.Type != "function_call" && event.Item.Type != "custom_tool_call" {
			continue
		}
		switch event.Type {
		case "response.output_item.added":
			added[event.Item.CallID]++
		case "response.output_item.done":
			done[event.Item.CallID]++
			doneItems[event.Item.CallID] = *event.Item
		}
	}

	wantCalls := map[string]struct {
		typ, payloadKey, payload string
	}{
		"call_align_alpha": {"function_call", "arguments", alphaArgs},
		"call_align_beta":  {"function_call", "arguments", betaArgs},
		"call_align_free":  {"custom_tool_call", "input", freeInput},
	}
	if len(added) != len(wantCalls) || len(done) != len(wantCalls) {
		t.Fatalf("client tool lifecycle counts drifted: added=%v done=%v", added, done)
	}
	for callID, want := range wantCalls {
		if added[callID] != 1 || done[callID] != 1 {
			t.Fatalf("call %s must be added/done exactly once: added=%d done=%d\nSSE:\n%s", callID, added[callID], done[callID], clientSSE)
		}
		item := doneItems[callID]
		if item.Type != want.typ {
			t.Fatalf("call %s done type=%q want %q", callID, item.Type, want.typ)
		}
		gotPayload := item.Arguments
		if want.payloadKey == "input" {
			gotPayload = item.Input
		}
		if gotPayload != want.payload {
			t.Fatalf("call %s %s=%q want %q", callID, want.payloadKey, gotPayload, want.payload)
		}
	}
}

func TestResponseStreamTerminalSnapshotAllocatesFreshIndexForUnstreamedTool(t *testing.T) {
	outbound := &ResponseOutbound{}
	feed := func(payload string) *model.InternalLLMResponse {
		t.Helper()
		resp, err := outbound.TransformStream(context.Background(), []byte(payload))
		if err != nil {
			t.Fatalf("TransformStream(%s): %v", payload, err)
		}
		return resp
	}

	feed(`{"type":"response.created","response":{"id":"resp_fresh","model":"gpt-5.5","status":"in_progress","output":[]}}`)
	feed(`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_stream_a","type":"function_call","call_id":"call_stream_a","name":"streamed_a","arguments":"","status":"in_progress"}}`)
	feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_stream_a","output_index":1,"delta":"{\"a\":1}"}`)
	feed(`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_stream_a","type":"function_call","call_id":"call_stream_a","name":"streamed_a","arguments":"{\"a\":1}","status":"completed"}}`)
	completed := feed(`{"type":"response.completed","response":{"id":"resp_fresh","model":"gpt-5.5","status":"completed","output":[` +
		`{"id":"msg_fresh","type":"message","role":"assistant","content":[{"type":"output_text","text":"unstreamed message"}]},` +
		`{"id":"fc_fresh","type":"function_call","call_id":"call_fresh","name":"fresh","arguments":"{}"},` +
		`{"id":"fc_stream_a","type":"function_call","call_id":"call_stream_a","name":"streamed_a","arguments":"{\"a\":1}"}` +
		`]}}`)

	if completed == nil || len(completed.Choices) != 1 || completed.Choices[0].Delta == nil {
		t.Fatalf("expected terminal delta, got %#v", completed)
	}
	toolCalls := completed.Choices[0].Delta.ToolCalls
	if len(toolCalls) != 1 {
		t.Fatalf("terminal snapshot must emit only the unstreamed tool, got %#v", toolCalls)
	}
	toolCall := toolCalls[0]
	if toolCall.ID != "call_fresh" || toolCall.Function.Name != "fresh" || toolCall.Function.Arguments != "{}" || toolCall.Index != 1 {
		t.Fatalf("unstreamed tool alignment drifted: %#v", toolCall)
	}
	if outbound.toolCallIDByOutputIndex[1] != "call_stream_a" || outbound.toolCallArgsByOutputIndex[1] != `{"a":1}` {
		t.Fatalf("existing streaming state was touched: id=%q args=%q", outbound.toolCallIDByOutputIndex[1], outbound.toolCallArgsByOutputIndex[1])
	}
	if outbound.toolCallSlotByOutputIndex[2] != 1 {
		t.Fatalf("fresh index must be above every seen streaming index, slot map=%v", outbound.toolCallSlotByOutputIndex)
	}
}

func TestResponseStreamLateNamespaceReachesClientDoneAndAggregation(t *testing.T) {
	const (
		lateArgs      = `{"q":"late"}`
		lateNamespace = "ns_late"
		lateCallID    = "call_late_ns"
	)
	lateItem := fmt.Sprintf(`{"id":"fc_late_ns","type":"function_call","call_id":%q,"name":"lookup","namespace":%q,"arguments":%q,"status":"completed"}`, lateCallID, lateNamespace, lateArgs)

	events := []string{
		`{"type":"response.created","response":{"id":"resp_late_ns","object":"response","model":"gpt-5.5","status":"in_progress","output":[]}}`,
		fmt.Sprintf(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_late_ns","type":"function_call","call_id":%q,"name":"lookup","arguments":"","status":"in_progress"}}`, lateCallID),
		fmt.Sprintf(`{"type":"response.function_call_arguments.delta","item_id":"fc_late_ns","output_index":0,"delta":%q}`, lateArgs),
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":%s}`, lateItem),
		fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_late_ns","object":"response","model":"gpt-5.5","status":"completed","output":[%s],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`, lateItem),
	}

	clientSSE, aggregated := alignRunStreamRoundTrip(t, events)
	clientDone := 0
	for _, event := range alignParseSSE(t, clientSSE) {
		if event.Type != "response.output_item.done" || event.Item == nil || event.Item.CallID != lateCallID {
			continue
		}
		clientDone++
		if event.Item.Namespace != lateNamespace {
			t.Fatalf("client done namespace=%q want %q item=%#v", event.Item.Namespace, lateNamespace, event.Item)
		}
	}
	if clientDone != 1 {
		t.Fatalf("client done for %s=%d want 1\nSSE:\n%s", lateCallID, clientDone, clientSSE)
	}

	var aggregatedCall *model.ToolCall
	for i := range aggregated.Choices[0].Message.ToolCalls {
		if aggregated.Choices[0].Message.ToolCalls[i].ID == lateCallID {
			aggregatedCall = &aggregated.Choices[0].Message.ToolCalls[i]
			break
		}
	}
	if aggregatedCall == nil {
		t.Fatalf("aggregated response missing %s: %#v", lateCallID, aggregated.Choices[0].Message.ToolCalls)
	}
	if aggregatedCall.Function.Namespace != lateNamespace || aggregatedCall.Function.Name != "lookup" || aggregatedCall.Function.Arguments != lateArgs {
		t.Fatalf("aggregated call drifted: %#v", *aggregatedCall)
	}
}
