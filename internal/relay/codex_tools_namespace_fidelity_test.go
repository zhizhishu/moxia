package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	openaiInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

const (
	ctfResponseID    = "resp_ctf_fidelity"
	ctfReasoningText = "plan namespaced lookups"
	ctfEncrypted     = "gAAAAABfidelity-cipher"
	ctfAssistantText = "checking namespaced tools"
	ctfFreeform      = "const r = await tools.freeform();"
	ctfAlphaArgs     = `{"id":"alpha-1"}`
	ctfBetaArgs      = `{"key":"beta-1"}`
	ctfPlainArgs     = `{"query":"plain"}`
	ctfMediaOutput   = `[` +
		`{"type":"input_text","text":"media text"},` +
		`{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo=","detail":"high"},` +
		`{"type":"input_file","filename":"report.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}` +
		`]`
)

func ctfFirstTurnBody() string {
	return `{` +
		`"model":"gpt-5.5",` +
		`"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Inspect both namespace tools."}]}],` +
		`"tools":` + ctnNamespaceToolsJSON + `,` +
		`"tool_choice":` + ctnNamespaceToolChoiceJSON + `,` +
		`"metadata":{"trace":"ctf-first"},` +
		`"text":{"verbosity":"medium"},` +
		`"reasoning":{"effort":"high","summary":"detailed"}` +
		`}`
}

func ctfUpstreamResponseJSON() string {
	return `{` +
		`"id":"` + ctfResponseID + `",` +
		`"object":"response",` +
		`"model":"gpt-5.5",` +
		`"created_at":1700000000,` +
		`"status":"completed",` +
		`"output":[` +
		`{"id":"rs_ns_fidelity","type":"reasoning","summary":[{"type":"summary_text","text":"` + ctfReasoningText + `"}],"encrypted_content":"` + ctfEncrypted + `"},` +
		`{"id":"msg_ns_fidelity","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"` + ctfAssistantText + `"}]},` +
		`{"id":"fc_ns_alpha","type":"function_call","call_id":"call_ns_alpha","name":"lookup","namespace":"ns_alpha","arguments":"{\"id\":\"alpha-1\"}","status":"completed"},` +
		`{"id":"fc_ns_beta","type":"function_call","call_id":"call_ns_beta","name":"lookup","namespace":"ns_beta","arguments":"{\"key\":\"beta-1\"}","status":"completed"},` +
		`{"id":"fc_plain","type":"function_call","call_id":"call_ns_plain","name":"standalone_fn","arguments":"{\"query\":\"plain\"}","status":"completed"},` +
		`{"id":"ctc_ns_free","type":"custom_tool_call","call_id":"call_ns_free","name":"freeform","input":"` + ctfFreeform + `","status":"completed"}` +
		`],` +
		`"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":0},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":18}` +
		`}`
}

func ctfUpstreamStreamEvents() []string {
	return []string{
		`{"type":"response.created","response":{"id":"` + ctfResponseID + `","object":"response","model":"gpt-5.5","created_at":1700000000,"status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_ns_alpha","type":"function_call","call_id":"call_ns_alpha","name":"lookup","namespace":"ns_alpha","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_ns_alpha","output_index":0,"delta":"{\"id\":"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_ns_alpha","output_index":0,"delta":"\"alpha-1\"}"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_ns_alpha","type":"function_call","call_id":"call_ns_alpha","name":"lookup","namespace":"ns_alpha","arguments":"{\"id\":\"alpha-1\"}","status":"completed"}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_ns_beta","type":"function_call","call_id":"call_ns_beta","name":"lookup","namespace":"ns_beta","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_ns_beta","output_index":1,"delta":"{\"key\":\"beta-1\"}"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_ns_beta","type":"function_call","call_id":"call_ns_beta","name":"lookup","namespace":"ns_beta","arguments":"{\"key\":\"beta-1\"}","status":"completed"}}`,
		`{"type":"response.output_item.added","output_index":2,"item":{"id":"fc_plain","type":"function_call","call_id":"call_ns_plain","name":"standalone_fn","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_plain","output_index":2,"delta":"{\"query\":\"plain\"}"}`,
		`{"type":"response.output_item.done","output_index":2,"item":{"id":"fc_plain","type":"function_call","call_id":"call_ns_plain","name":"standalone_fn","arguments":"{\"query\":\"plain\"}","status":"completed"}}`,
		`{"type":"response.output_item.added","output_index":3,"item":{"id":"ctc_ns_free","type":"custom_tool_call","call_id":"call_ns_free","name":"freeform","input":"","status":"in_progress"}}`,
		`{"type":"response.custom_tool_call_input.delta","item_id":"ctc_ns_free","output_index":3,"delta":"` + ctfFreeform + `"}`,
		`{"type":"response.custom_tool_call_input.done","item_id":"ctc_ns_free","output_index":3,"call_id":"call_ns_free","name":"freeform","input":"` + ctfFreeform + `"}`,
		`{"type":"response.output_item.done","output_index":3,"item":{"id":"ctc_ns_free","type":"custom_tool_call","call_id":"call_ns_free","name":"freeform","input":"` + ctfFreeform + `","status":"completed"}}`,
		`{"type":"response.completed","response":{"id":"` + ctfResponseID + `","object":"response","model":"gpt-5.5","created_at":1700000000,"status":"completed","output":[` +
			`{"id":"msg_ns_fidelity","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"` + ctfAssistantText + `"}]},` +
			`{"id":"fc_ns_alpha","type":"function_call","call_id":"call_ns_alpha","name":"lookup","namespace":"ns_alpha","arguments":"{\"id\":\"alpha-1\"}","status":"completed"},` +
			`{"id":"fc_ns_beta","type":"function_call","call_id":"call_ns_beta","name":"lookup","namespace":"ns_beta","arguments":"{\"key\":\"beta-1\"}","status":"completed"},` +
			`{"id":"fc_plain","type":"function_call","call_id":"call_ns_plain","name":"standalone_fn","arguments":"{\"query\":\"plain\"}","status":"completed"},` +
			`{"id":"ctc_ns_free","type":"custom_tool_call","call_id":"call_ns_free","name":"freeform","input":"` + ctfFreeform + `","status":"completed"}` +
			`],"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":0},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":18}}}`,
	}
}

func ctfContinuationInputRaw() string {
	return `[` +
		`{"type":"function_call_output","call_id":"call_ns_beta","namespace":"ns_beta","output":"BETA-RESULT"},` +
		`{"type":"function_call_output","call_id":"call_ns_alpha","namespace":"ns_alpha","output":"ALPHA-RESULT"},` +
		`{"type":"function_call_output","call_id":"call_ns_plain","output":"PLAIN-RESULT"},` +
		`{"type":"custom_tool_call_output","call_id":"call_ns_free","output":` + ctfMediaOutput + `}` +
		`]`
}

func ctfContinuationBody(prev string) string {
	return `{` +
		`"model":"gpt-5.5",` +
		`"previous_response_id":"` + prev + `",` +
		`"input":` + ctfContinuationInputRaw() + `,` +
		`"tools":` + ctnNamespaceToolsJSON + `,` +
		`"tool_choice":` + ctnNamespaceToolChoiceJSON + `,` +
		`"metadata":{"trace":"ctf-continuation"},` +
		`"temperature":0.25,` +
		`"text":{"verbosity":"medium"},` +
		`"reasoning":{"effort":"high","summary":"detailed"}` +
		`}`
}

func ctfRecordingAttempt(t *testing.T, req *model.InternalLLMRequest) *relayAttempt {
	t.Helper()
	ra := mtNewAttempt(t, req, false)
	ra.apiKeyID = 42
	ra.userID = 7
	ra.channel.ID = 6
	ra.usedKey.ID = 7
	return ra
}

func ctfContinuationAttempt(t *testing.T, req *model.InternalLLMRequest, apiKeyID, userID int) *relayAttempt {
	t.Helper()
	ra := mtNewAttempt(t, req, false)
	ra.apiKeyID = apiKeyID
	ra.userID = userID
	ra.channel.ID = 6
	ra.usedKey.ID = 7
	return ra
}

func ctfRunUpstreamNonStream(t *testing.T) (*model.InternalLLMResponse, []byte) {
	t.Helper()
	httpResp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(ctfUpstreamResponseJSON())),
	}
	resp, err := (&openaiOutbound.ResponseOutbound{}).TransformResponse(context.Background(), httpResp)
	if err != nil {
		t.Fatalf("outbound TransformResponse: %v", err)
	}
	body, err := (&openaiInbound.ResponseInbound{}).TransformResponse(context.Background(), resp)
	if err != nil {
		t.Fatalf("inbound TransformResponse: %v", err)
	}
	return resp, body
}

func ctfRunUpstreamStream(t *testing.T) ([]byte, *model.InternalLLMResponse) {
	t.Helper()
	outbound := &openaiOutbound.ResponseOutbound{}
	inbound := &openaiInbound.ResponseInbound{}
	var clientSSE []byte
	feed := func(raw string) {
		chunk, err := outbound.TransformStream(context.Background(), []byte(raw))
		if err != nil {
			t.Fatalf("outbound TransformStream(%s): %v", raw, err)
		}
		if chunk == nil {
			return
		}
		out, err := inbound.TransformStream(context.Background(), chunk)
		if err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
		clientSSE = append(clientSSE, out...)
	}
	for _, event := range ctfUpstreamStreamEvents() {
		feed(event)
	}
	feed("[DONE]")
	aggregated, err := inbound.GetInternalResponse(context.Background())
	if err != nil {
		t.Fatalf("inbound GetInternalResponse: %v", err)
	}
	if aggregated == nil {
		t.Fatalf("inbound GetInternalResponse returned nil")
	}
	return clientSSE, aggregated
}

func ctfMapItems(t *testing.T, value any) []map[string]any {
	t.Helper()
	rawItems, ok := value.([]any)
	if !ok {
		t.Fatalf("value is not an array: %#v", value)
	}
	items := make([]map[string]any, 0, len(rawItems))
	for _, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("array item is not an object: %#v", raw)
		}
		items = append(items, item)
	}
	return items
}

func ctfParseSSE(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var events []map[string]any
	for _, block := range strings.Split(string(raw), "\n\n") {
		for _, line := range strings.Split(block, "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			payload := strings.TrimPrefix(line, "data: ")
			if strings.TrimSpace(payload) == "[DONE]" {
				continue
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(payload), &event); err != nil {
				t.Fatalf("decode SSE event %q: %v", payload, err)
			}
			events = append(events, event)
		}
	}
	return events
}

func ctfReasoningSummaryText(t *testing.T, item map[string]any) string {
	t.Helper()
	raw, ok := item["summary"].([]any)
	if !ok || len(raw) == 0 {
		return ""
	}
	part, _ := raw[0].(map[string]any)
	text, _ := part["text"].(string)
	return text
}

func ctfAssertCall(t *testing.T, label string, item map[string]any, wantType, wantNamespace string, wantNamespacePresent bool, wantName, wantCallID, payloadKey, wantPayload string, emptyPayload bool) {
	t.Helper()
	if item == nil {
		t.Fatalf("%s: missing tool call item", label)
	}
	if item["type"] != wantType {
		t.Fatalf("%s: type=%#v want %q item=%#v", label, item["type"], wantType, item)
	}
	if item["call_id"] != wantCallID {
		t.Fatalf("%s: call_id=%#v want %q item=%#v", label, item["call_id"], wantCallID, item)
	}
	if item["name"] != wantName {
		t.Fatalf("%s: name=%#v want %q item=%#v", label, item["name"], wantName, item)
	}
	namespace, hasNamespace := item["namespace"]
	if wantNamespacePresent {
		if !hasNamespace || namespace != wantNamespace {
			t.Fatalf("%s: namespace=%#v present=%v want %q item=%#v", label, namespace, hasNamespace, wantNamespace, item)
		}
	} else if hasNamespace {
		t.Fatalf("%s: ordinary/custom tool must not carry namespace: %#v", label, item)
	}
	if emptyPayload {
		wantPayload = ""
	}
	rawPayload, hasPayload := item[payloadKey]
	if !hasPayload {
		t.Fatalf("%s: missing %s item=%#v", label, payloadKey, item)
	}
	payload, ok := rawPayload.(string)
	if !ok || payload != wantPayload {
		t.Fatalf("%s: %s=%#v want %q item=%#v", label, payloadKey, rawPayload, wantPayload, item)
	}
	if payloadKey == "input" {
		if _, hasArguments := item["arguments"]; hasArguments {
			t.Fatalf("%s: custom_tool_call must not carry arguments: %#v", label, item)
		}
	}
}

func ctfAssertCalls(t *testing.T, label string, items []map[string]any, emptyPayload bool) {
	t.Helper()
	calls := map[string]map[string]any{}
	for _, item := range items {
		typ, _ := item["type"].(string)
		if typ != "function_call" && typ != "custom_tool_call" {
			continue
		}
		callID, _ := item["call_id"].(string)
		if callID == "" {
			t.Fatalf("%s: tool item missing call_id: %#v", label, item)
		}
		if _, exists := calls[callID]; exists {
			t.Fatalf("%s: duplicate tool item for %s: %#v", label, callID, items)
		}
		calls[callID] = item
	}
	if len(calls) != 4 {
		t.Fatalf("%s: got %d tool calls, want 4: %#v", label, len(calls), calls)
	}
	ctfAssertCall(t, label+" alpha", calls["call_ns_alpha"], "function_call", "ns_alpha", true, "lookup", "call_ns_alpha", "arguments", ctfAlphaArgs, emptyPayload)
	ctfAssertCall(t, label+" beta", calls["call_ns_beta"], "function_call", "ns_beta", true, "lookup", "call_ns_beta", "arguments", ctfBetaArgs, emptyPayload)
	ctfAssertCall(t, label+" plain", calls["call_ns_plain"], "function_call", "", false, "standalone_fn", "call_ns_plain", "arguments", ctfPlainArgs, emptyPayload)
	ctfAssertCall(t, label+" custom", calls["call_ns_free"], "custom_tool_call", "", false, "freeform", "call_ns_free", "input", ctfFreeform, emptyPayload)
}

func ctfAssertClientResponse(t *testing.T, body []byte) {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode client response: %v raw=%s", err, string(body))
	}
	items := ctfMapItems(t, decoded["output"])
	if len(items) != 6 {
		t.Fatalf("client response output items=%d want 6: %#v", len(items), items)
	}
	ctfAssertCalls(t, "client non-stream", items, false)
	var reasoning, message map[string]any
	for _, item := range items {
		switch item["type"] {
		case "reasoning":
			reasoning = item
		case "message":
			if item["role"] == "assistant" {
				message = item
			}
		}
	}
	if reasoning == nil || ctfReasoningSummaryText(t, reasoning) != ctfReasoningText {
		t.Fatalf("client reasoning item drifted: %#v", reasoning)
	}
	if message == nil || mtFirstTextPart(message["content"]) != ctfAssistantText {
		t.Fatalf("client assistant message drifted: %#v", message)
	}
}

func ctfAssertStreamClientEvents(t *testing.T, raw []byte) {
	t.Helper()
	events := ctfParseSSE(t, raw)
	var added, done []map[string]any
	var completed map[string]any
	for _, event := range events {
		typ, _ := event["type"].(string)
		switch typ {
		case "response.output_item.added":
			if item, ok := event["item"].(map[string]any); ok {
				if itemType, _ := item["type"].(string); itemType == "function_call" || itemType == "custom_tool_call" {
					added = append(added, item)
				}
			}
		case "response.output_item.done":
			if item, ok := event["item"].(map[string]any); ok {
				if itemType, _ := item["type"].(string); itemType == "function_call" || itemType == "custom_tool_call" {
					done = append(done, item)
				}
			}
		case "response.completed":
			completed = event
		}
	}
	ctfAssertCalls(t, "sse added", added, true)
	ctfAssertCalls(t, "sse done", done, false)
	if completed == nil {
		t.Fatalf("missing response.completed event: %s", string(raw))
	}
	response, _ := completed["response"].(map[string]any)
	if response == nil || response["status"] != "completed" {
		t.Fatalf("response.completed envelope drifted: %#v", completed)
	}
	ctfAssertCalls(t, "sse completed output", ctfMapItems(t, response["output"]), false)
}

func ctfAssertAggregatedNamespaces(t *testing.T, resp *model.InternalLLMResponse) {
	t.Helper()
	if resp == nil || len(resp.Choices) == 0 || resp.Choices[0].Message == nil {
		t.Fatalf("aggregated response missing assistant message: %#v", resp)
	}
	message := resp.Choices[0].Message
	if message.Content.Content == nil || *message.Content.Content != ctfAssistantText {
		t.Fatalf("aggregated assistant text drifted: %#v", message.Content)
	}
	calls := map[string]model.ToolCall{}
	for _, toolCall := range message.ToolCalls {
		calls[toolCall.ID] = toolCall
	}
	if len(calls) != 4 {
		t.Fatalf("aggregated tool calls=%d want 4: %#v", len(calls), calls)
	}
	for _, tc := range []struct {
		id, namespace, name, args string
	}{
		{id: "call_ns_alpha", namespace: "ns_alpha", name: "lookup", args: ctfAlphaArgs},
		{id: "call_ns_beta", namespace: "ns_beta", name: "lookup", args: ctfBetaArgs},
		{id: "call_ns_plain", namespace: "", name: "standalone_fn", args: ctfPlainArgs},
	} {
		got := calls[tc.id]
		if got.Function.Namespace != tc.namespace || got.Function.Name != tc.name || got.Function.Arguments != tc.args {
			t.Fatalf("aggregated call %s drifted: %#v", tc.id, got)
		}
	}
	custom := calls["call_ns_free"]
	if custom.Type != model.ToolCallTypeCustom || custom.Function.Namespace != "" || custom.Function.Name != "freeform" || custom.Function.Arguments != ctfFreeform {
		t.Fatalf("aggregated custom call drifted: %#v", custom)
	}
}

func ctfAssertOutput(t *testing.T, label string, item map[string]any, wantType, wantNamespace string, wantNamespacePresent bool, wantOutput string) {
	t.Helper()
	if item == nil {
		t.Fatalf("%s: missing output item", label)
	}
	if item["type"] != wantType {
		t.Fatalf("%s: type=%#v want %q item=%#v", label, item["type"], wantType, item)
	}
	if item["output"] != wantOutput {
		t.Fatalf("%s: output=%#v want %q item=%#v", label, item["output"], wantOutput, item)
	}
	namespace, hasNamespace := item["namespace"]
	if wantNamespacePresent {
		if !hasNamespace || namespace != wantNamespace {
			t.Fatalf("%s: namespace=%#v present=%v want %q item=%#v", label, namespace, hasNamespace, wantNamespace, item)
		}
	} else if hasNamespace {
		t.Fatalf("%s: output must not carry namespace: %#v", label, item)
	}
}

func ctfAssertRebuiltWire(t *testing.T, req *model.InternalLLMRequest, label string, expectReasoning bool) {
	t.Helper()
	if req.PreviousResponseID != nil {
		t.Fatalf("%s: same-owner rebuild must clear previous_response_id, got %#v", label, req.PreviousResponseID)
	}
	wire := mtWireBody(t, req)
	if _, ok := wire["previous_response_id"]; ok {
		t.Fatalf("%s: wire must not forward previous_response_id after rebuild: %#v", label, wire["previous_response_id"])
	}
	if got, want := wire["tools"], ctnDecodeJSON(t, ctnNamespaceToolsJSON); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: wire tools drifted:\n got: %#v\nwant: %#v", label, got, want)
	}
	if got, want := wire["tool_choice"], ctnDecodeJSON(t, ctnNamespaceToolChoiceJSON); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: wire tool_choice drifted:\n got: %#v\nwant: %#v", label, got, want)
	}
	metadata, _ := wire["metadata"].(map[string]any)
	if metadata["trace"] != "ctf-continuation" {
		t.Fatalf("%s: wire metadata drifted: %#v", label, wire["metadata"])
	}
	if wire["temperature"] != 0.25 {
		t.Fatalf("%s: wire temperature drifted: %#v", label, wire["temperature"])
	}
	text, _ := wire["text"].(map[string]any)
	if text["verbosity"] != "medium" {
		t.Fatalf("%s: wire text drifted: %#v", label, wire["text"])
	}
	reasoningRequest, _ := wire["reasoning"].(map[string]any)
	if reasoningRequest["effort"] != "high" || reasoningRequest["summary"] != "detailed" {
		t.Fatalf("%s: wire reasoning drifted: %#v", label, wire["reasoning"])
	}

	items := ctnWireInputItems(t, wire)
	ctfAssertCalls(t, label+" rebuilt calls", items, false)
	var userText, assistantText string
	var reasoningItem map[string]any
	for _, item := range items {
		switch item["type"] {
		case "message":
			switch item["role"] {
			case "user":
				userText = mtFirstTextPart(item["content"])
			case "assistant":
				assistantText = mtFirstTextPart(item["content"])
			}
		case "reasoning":
			reasoningItem = item
		}
	}
	if userText != "Inspect both namespace tools." {
		t.Fatalf("%s: prior user context lost: %q items=%#v", label, userText, items)
	}
	if assistantText != ctfAssistantText {
		t.Fatalf("%s: prior assistant text lost: %q items=%#v", label, assistantText, items)
	}
	if expectReasoning {
		if reasoningItem == nil || reasoningItem["encrypted_content"] != ctfEncrypted || ctfReasoningSummaryText(t, reasoningItem) != ctfReasoningText {
			t.Fatalf("%s: reasoning continuity drifted: %#v items=%#v", label, reasoningItem, items)
		}
	} else if reasoningItem != nil {
		t.Fatalf("%s: unexpected reasoning item in streaming rebuild: %#v", label, reasoningItem)
	}

	outputs := map[string]map[string]any{}
	for _, item := range items {
		typ, _ := item["type"].(string)
		if typ != "function_call_output" && typ != "custom_tool_call_output" {
			continue
		}
		callID, _ := item["call_id"].(string)
		if callID == "" {
			t.Fatalf("%s: tool output missing call_id: %#v", label, item)
		}
		if _, exists := outputs[callID]; exists {
			t.Fatalf("%s: duplicate tool output for %s: %#v", label, callID, items)
		}
		outputs[callID] = item
	}
	if len(outputs) != 4 {
		t.Fatalf("%s: got %d tool outputs, want 4: %#v", label, len(outputs), outputs)
	}
	ctfAssertOutput(t, label+" alpha output", outputs["call_ns_alpha"], "function_call_output", "ns_alpha", true, "ALPHA-RESULT")
	ctfAssertOutput(t, label+" beta output", outputs["call_ns_beta"], "function_call_output", "ns_beta", true, "BETA-RESULT")
	ctfAssertOutput(t, label+" plain output", outputs["call_ns_plain"], "function_call_output", "", false, "PLAIN-RESULT")
	customOutput := outputs["call_ns_free"]
	if customOutput == nil || customOutput["type"] != "custom_tool_call_output" {
		t.Fatalf("%s: custom output drifted: %#v", label, customOutput)
	}
	if _, hasNamespace := customOutput["namespace"]; hasNamespace {
		t.Fatalf("%s: custom_tool_call_output must not carry namespace: %#v", label, customOutput)
	}
	if got, want := customOutput["output"], ctnDecodeJSON(t, ctfMediaOutput); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: custom media output drifted:\n got: %#v\nwant: %#v", label, got, want)
	}
}

func TestCodexResponsesNamespacedToolCallResponseFidelity(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	channel := dbmodel.Channel{
		Name: "ctf-fidelity", Type: outbound.OutboundTypeOpenAIResponse, Enabled: true, Model: "gpt-5.5",
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "ctf-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	for _, tc := range []struct {
		name            string
		stream          bool
		expectReasoning bool
	}{
		{name: "non_stream_response", stream: false, expectReasoning: true},
		{name: "stream_sse_terminal", stream: true, expectReasoning: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearResponsesSessionCacheForTest()
			firstReq := mtTransformResponses(t, ctfFirstTurnBody())
			ra := ctfRecordingAttempt(t, firstReq)
			ra.channel = reloaded
			ra.usedKey = reloaded.Keys[0]
			ra.prepareCodexRequestShape()

			var resp *model.InternalLLMResponse
			if tc.stream {
				clientSSE, aggregated := ctfRunUpstreamStream(t)
				ctfAssertStreamClientEvents(t, clientSSE)
				ctfAssertAggregatedNamespaces(t, aggregated)
				resp = aggregated
			} else {
				internalResp, clientBody := ctfRunUpstreamNonStream(t)
				ctfAssertClientResponse(t, clientBody)
				resp = internalResp
			}
			ra.recordResponsesSessionFromInbound(resp)

			prev := resp.ID
			if prev != ctfResponseID {
				t.Fatalf("recorded response id=%q want %q", prev, ctfResponseID)
			}

			req := mtTransformResponses(t, ctfContinuationBody(prev))
			ra2 := ctfContinuationAttempt(t, req, 42, 7)
			ra2.channel = reloaded
			ra2.usedKey = reloaded.Keys[0]
			ra2.prepareCodexRequestShape()
			ctfAssertRebuiltWire(t, req, tc.name, tc.expectReasoning)

			reqForeign := mtTransformResponses(t, ctfContinuationBody(prev))
			raForeign := ctfContinuationAttempt(t, reqForeign, 99, 8)
			raForeign.channel = reloaded
			raForeign.usedKey = reloaded.Keys[0]
			raForeign.prepareCodexRequestShape()
			if reqForeign.PreviousResponseID == nil || *reqForeign.PreviousResponseID != prev {
				t.Fatalf("foreign-owner cursor must stay untouched, got %#v", reqForeign.PreviousResponseID)
			}
			wireForeign := mtWireBody(t, reqForeign)
			if wireForeign["previous_response_id"] != prev {
				t.Fatalf("foreign-owner wire previous_response_id drifted: %#v", wireForeign["previous_response_id"])
			}
			ctnAssertRawToolFields(t, wireForeign, ctfContinuationInputRaw())
		})
	}

	t.Run("native_opaque_cursor_preserved", func(t *testing.T) {
		clearResponsesSessionCacheForTest()
		const prev = "resp_ctf_native_opaque"
		inputRaw := `[` +
			`{"type":"function_call_output","call_id":"call_ns_beta","namespace":"ns_beta","output":"BETA-RESULT"},` +
			`{"type":"function_call_output","call_id":"call_ns_alpha","namespace":"ns_alpha","output":"ALPHA-RESULT"}` +
			`]`
		body := `{` +
			`"model":"gpt-5.5",` +
			`"previous_response_id":"` + prev + `",` +
			`"input":` + inputRaw + `,` +
			`"tools":` + ctnNamespaceToolsJSON + `,` +
			`"tool_choice":` + ctnNamespaceToolChoiceJSON + `,` +
			`"metadata":{"trace":"ctf-native-opaque"}` +
			`}`
		req := mtTransformResponses(t, body)
		ra := mtNewAttempt(t, req, true)
		ra.prepareCodexRequestShape()
		if req.PreviousResponseID == nil || *req.PreviousResponseID != prev {
			t.Fatalf("native opaque previous_response_id must be preserved, got %#v", req.PreviousResponseID)
		}
		wire := mtWireBody(t, req)
		if wire["previous_response_id"] != prev {
			t.Fatalf("native opaque wire previous_response_id drifted: %#v", wire["previous_response_id"])
		}
		ctnAssertRawToolFields(t, wire, inputRaw)
		metadata, _ := wire["metadata"].(map[string]any)
		if metadata["trace"] != "ctf-native-opaque" {
			t.Fatalf("native opaque wire metadata drifted: %#v", wire["metadata"])
		}
	})
}
