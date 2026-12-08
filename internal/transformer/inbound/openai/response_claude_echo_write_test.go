package openai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// escapedClaudeEchoMarker is how the marker appears inside the SSE/HTTP JSON body:
// encoding/json escapes the NUL byte as \u0000, so a literal-prefix count over the raw
// JSON would always be zero.
const escapedClaudeEchoMarker = `\u0000rs-claude:`

// The writer marks only bare Claude signatures: a signature that already carries a
// provider tag or the echo marker reaches the client byte-for-byte, through both the
// response and the event outer marshaling (never a second marker).
func TestClaudeEchoMarshalPreservesKnownSignaturesExactly(t *testing.T) {
	testCases := []struct {
		name  string
		value string
	}{
		{name: "gemini tagged", value: model.TagGeminiThoughtSignature("gemini-thought-signature")},
		{name: "redacted thinking tagged", value: model.EncodeRedactedThinkingSignature("redacted-opaque-data")},
		{name: "openai tagged", value: model.TagOpenAIEncryptedContent("gAAAAABalready-tagged")},
		{name: "already claude echo marked", value: reasoningSigClaudeEchoPrefix + "claude-signature"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			signature := testCase.value
			wantMarkers := strings.Count(signature, reasoningSigClaudeEchoPrefix)

			body, err := json.Marshal(ResponsesResponse{
				Object: "response",
				ID:     "resp_preserved",
				Output: []ResponsesItem{{Type: "reasoning", EncryptedContent: &signature}},
			})
			if err != nil {
				t.Fatalf("marshal response: %v", err)
			}
			var response ResponsesResponse
			if err := json.Unmarshal(body, &response); err != nil {
				t.Fatalf("decode response %s: %v", string(body), err)
			}
			item := reasoningItemOf(t, response.Output)
			if item.EncryptedContent == nil || *item.EncryptedContent != signature {
				t.Fatalf("response wire signature = %#v, want %q", item.EncryptedContent, signature)
			}
			if got := strings.Count(*item.EncryptedContent, reasoningSigClaudeEchoPrefix); got != wantMarkers {
				t.Fatalf("response wire marker count = %d, want %d: %q", got, wantMarkers, *item.EncryptedContent)
			}

			eventBody, err := json.Marshal(ResponsesStreamEvent{
				Type: "response.output_item.done",
				Item: &ResponsesItem{Type: "reasoning", EncryptedContent: &signature},
			})
			if err != nil {
				t.Fatalf("marshal event: %v", err)
			}
			var event ResponsesStreamEvent
			if err := json.Unmarshal(eventBody, &event); err != nil {
				t.Fatalf("decode event %s: %v", string(eventBody), err)
			}
			if event.Item == nil || event.Item.EncryptedContent == nil || *event.Item.EncryptedContent != signature {
				t.Fatalf("event wire signature = %#v, want %q", event.Item, signature)
			}
			if got := strings.Count(*event.Item.EncryptedContent, reasoningSigClaudeEchoPrefix); got != wantMarkers {
				t.Fatalf("event wire marker count = %d, want %d: %q", got, wantMarkers, *event.Item.EncryptedContent)
			}
		})
	}
}

// Non-stream Claude -> Responses wire -> inbound -> Anthropic replay: the wire value is
// marked, the internal value is the exact bare signature, and it satisfies the
// Anthropic outbound's replay gates (no provider tag, not redacted).
func TestClaudeResponsesNonStreamEchoRoundTripsToAnthropicSignature(t *testing.T) {
	const signature = "claude-thinking-signature-nonstream"
	internal := &model.InternalLLMResponse{
		ID:     "resp_echo",
		Object: "chat.completion",
		Model:  "claude-opus-4-8",
		Choices: []model.Choice{{
			Index: 0,
			Message: &model.Message{
				Role:               "assistant",
				ReasoningContent:   ptr("deep thought"),
				ReasoningSignature: ptr(signature),
				Content:            model.MessageContent{Content: ptr("final answer")},
			},
			FinishReason: ptr("stop"),
		}},
	}

	body, err := (&ResponseInbound{}).TransformResponse(context.Background(), internal)
	if err != nil {
		t.Fatalf("TransformResponse: %v", err)
	}

	var wire ResponsesResponse
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decode responses body %q: %v", string(body), err)
	}
	reasoning := reasoningItemOf(t, wire.Output)
	if reasoning.EncryptedContent == nil {
		t.Fatalf("reasoning.encrypted_content missing (body: %s)", string(body))
	}
	marked := *reasoning.EncryptedContent
	if !strings.HasPrefix(marked, reasoningSigClaudeEchoPrefix) {
		t.Fatalf("wire signature %q must carry the Claude echo marker", marked)
	}
	if decoded, ok := claudeEchoReasoningSignature(marked); !ok || decoded != signature {
		t.Fatalf("wire signature %q decodes to %q (ok=%v), want %q", marked, decoded, ok, signature)
	}

	// The client replays that exact wire item as input on the next turn.
	replay := `{"model":"claude-opus-4-8","input":[` +
		`{"type":"reasoning","summary":[{"type":"summary_text","text":"deep thought"}],` +
		`"encrypted_content":` + mustJSONString(t, marked) + `}]}`
	next, err := (&ResponseInbound{}).TransformRequest(context.Background(), []byte(replay))
	if err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	if len(next.Messages) != 1 {
		t.Fatalf("messages = %d, want 1: %#v", len(next.Messages), next.Messages)
	}
	replayed := next.Messages[0].ReasoningSignature
	if replayed == nil || *replayed != signature {
		t.Fatalf("replayed signature = %#v, want the bare %q", replayed, signature)
	}
	if model.HasProviderReasoningTag(replayed) || model.IsRedactedThinkingSignature(replayed) {
		t.Fatalf("replayed signature must stay replayable for the Anthropic outbound, got %q", *replayed)
	}
}

// Stream round trip: response.output_item.done and the nested response.completed
// output both carry the marker exactly once and decode to the same signature.
func TestClaudeResponsesStreamEchoRoundTrip(t *testing.T) {
	inbound := &ResponseInbound{}
	const signature = "claude-thinking-signature-stream"
	finishReason := "stop"

	var raw strings.Builder
	feed := func(stream *model.InternalLLMResponse) {
		out, err := inbound.TransformStream(context.Background(), stream)
		if err != nil {
			t.Fatalf("TransformStream: %v", err)
		}
		raw.Write(out)
	}
	base := func() *model.InternalLLMResponse {
		return &model.InternalLLMResponse{ID: "chatcmpl_echo", Model: "claude-opus-4-8", Object: "chat.completion.chunk", Created: 1}
	}

	reasoning := base()
	reasoning.Choices = []model.Choice{{Index: 0, Delta: &model.Message{Role: "assistant", ReasoningContent: ptr("thinking...")}}}
	feed(reasoning)
	signatureChunk := base()
	signatureChunk.Choices = []model.Choice{{Index: 0, Delta: &model.Message{Role: "assistant", ReasoningSignature: ptr(signature)}}}
	feed(signatureChunk)
	finish := base()
	finish.Choices = []model.Choice{{Index: 0, FinishReason: &finishReason}}
	feed(finish)
	done, err := inbound.TransformStream(context.Background(), &model.InternalLLMResponse{Object: "[DONE]"})
	if err != nil {
		t.Fatalf("TransformStream done: %v", err)
	}
	raw.Write(done)

	events := parseResponsesStreamEvents(t, raw.String())
	var doneItem, completedItem *ResponsesItem
	var completed *ResponsesResponse
	for index := range events {
		event := events[index]
		if event.Type == "response.output_item.done" && event.Item != nil && event.Item.Type == "reasoning" {
			doneItem = event.Item
		}
		if event.Type == "response.completed" && event.Response != nil {
			completed = event.Response
			for itemIndex := range event.Response.Output {
				if event.Response.Output[itemIndex].Type == "reasoning" {
					completedItem = &event.Response.Output[itemIndex]
				}
			}
		}
	}
	if doneItem == nil || doneItem.EncryptedContent == nil {
		t.Fatalf("expected a reasoning output_item.done with encrypted_content, got %s", raw.String())
	}
	if completed == nil || completedItem == nil || completedItem.EncryptedContent == nil {
		t.Fatalf("expected response.completed to carry the reasoning item, got %s", raw.String())
	}
	wireValues := []struct {
		name  string
		value string
	}{
		{name: "output_item.done", value: *doneItem.EncryptedContent},
		{name: "response.completed", value: *completedItem.EncryptedContent},
	}
	for _, wire := range wireValues {
		decoded, marked := claudeEchoReasoningSignature(wire.value)
		if !marked {
			t.Fatalf("%s encrypted_content = %q, want the Claude echo marker", wire.name, wire.value)
		}
		if decoded != signature {
			t.Fatalf("%s encrypted_content decodes to %q, want %q", wire.name, decoded, signature)
		}
		if strings.Count(wire.value, reasoningSigClaudeEchoPrefix) != 1 {
			t.Fatalf("%s encrypted_content carries %d markers, want exactly 1: %q",
				wire.name, strings.Count(wire.value, reasoningSigClaudeEchoPrefix), wire.value)
		}
	}

	// No double marker across the whole stream. The SSE payload is JSON, so the NUL byte
	// is escaped: count the escaped wire literal (the raw prefix count is always zero),
	// which must match the two emitted reasoning items exactly.
	if got := strings.Count(raw.String(), escapedClaudeEchoMarker); got != 2 {
		t.Fatalf("expected one escaped marker per emitted reasoning item (2), got %d in %s", got, raw.String())
	}
	// Cross-check on the decoded events: exactly two marked signatures, each marked once.
	markedSignatures := 0
	for _, event := range events {
		if event.Item != nil && event.Item.EncryptedContent != nil &&
			strings.HasPrefix(*event.Item.EncryptedContent, reasoningSigClaudeEchoPrefix) {
			markedSignatures++
		}
		if event.Response == nil {
			continue
		}
		for _, item := range event.Response.Output {
			if item.EncryptedContent != nil && strings.HasPrefix(*item.EncryptedContent, reasoningSigClaudeEchoPrefix) {
				markedSignatures++
			}
		}
	}
	if markedSignatures != 2 {
		t.Fatalf("expected exactly 2 marked signatures across the decoded events, got %d in %s", markedSignatures, raw.String())
	}
}

// Marshaling must not mutate the response/event/item it serializes, so the stored
// aggregation, the billing snapshot and later events keep the bare signature.
func TestReasoningEchoMarshalDoesNotMutateOriginals(t *testing.T) {
	const signature = "claude-signature-mutation-guard"
	response := &ResponsesResponse{
		Object: "response",
		ID:     "resp_mutation",
		Output: []ResponsesItem{{
			Type:             "reasoning",
			EncryptedContent: ptr(signature),
		}},
	}
	first, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if response.Output[0].EncryptedContent == nil || *response.Output[0].EncryptedContent != signature {
		t.Fatalf("response item was mutated by marshaling: %#v", response.Output[0].EncryptedContent)
	}
	second, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal response again: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("marshaling is not stable:\nfirst:  %s\nsecond: %s", first, second)
	}

	item := &ResponsesItem{Type: "reasoning", EncryptedContent: ptr(signature)}
	event := &ResponsesStreamEvent{Type: "response.output_item.done", Item: item}
	if _, err := json.Marshal(event); err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	if item.EncryptedContent == nil || *item.EncryptedContent != signature {
		t.Fatalf("event item was mutated by marshaling: %#v", item.EncryptedContent)
	}
	if event.Item != item {
		t.Fatal("event item pointer was replaced on the original event")
	}
}

// Every unrelated field and item keeps its exact wire shape: only the reasoning item's
// encrypted_content gains the marker.
func TestReasoningEchoMarshalPreservesUnrelatedFields(t *testing.T) {
	answer := "done"
	response := &ResponsesResponse{
		Object:    "response",
		ID:        "resp_shape",
		Model:     "claude-opus-4-8",
		CreatedAt: 7,
		Status:    ptr("completed"),
		Output: []ResponsesItem{
			{Type: "reasoning", EncryptedContent: ptr("claude-signature-shape")},
			{Type: "function_call", CallID: "call_1", Name: "lookup", Arguments: ptr(`{"q":"x"}`)},
			{
				Type:   "function_call_output",
				CallID: "call_1",
				Output: &ResponsesInput{Items: []ResponsesItem{
					{Type: "input_text", Text: &answer},
					{Type: "input_image", ImageURL: ptr("https://files.example.com/i.png")},
				}},
			},
		},
	}

	body, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode body %s: %v", string(body), err)
	}
	for _, field := range []string{"object", "id", "model", "created_at", "status", "output"} {
		if _, ok := decoded[field]; !ok {
			t.Fatalf("field %q missing from %s", field, string(body))
		}
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(decoded["output"], &items); err != nil {
		t.Fatalf("decode output %s: %v", string(decoded["output"]), err)
	}
	if len(items) != 3 {
		t.Fatalf("output items = %d, want 3: %s", len(items), string(decoded["output"]))
	}
	if string(items[1]["type"]) != `"function_call"` || string(items[1]["call_id"]) != `"call_1"` ||
		string(items[1]["name"]) != `"lookup"` || string(items[1]["arguments"]) != `"{\"q\":\"x\"}"` {
		t.Fatalf("function_call item was rewritten: %s", string(decoded["output"]))
	}
	if string(items[2]["type"]) != `"function_call_output"` || string(items[2]["call_id"]) != `"call_1"` {
		t.Fatalf("function_call_output item was rewritten: %s", string(decoded["output"]))
	}
	var output []map[string]json.RawMessage
	if err := json.Unmarshal(items[2]["output"], &output); err != nil {
		t.Fatalf("function_call_output.output must stay an array: %v", err)
	}
	if len(output) != 2 || string(output[1]["type"]) != `"input_image"` ||
		string(output[1]["image_url"]) != `"https://files.example.com/i.png"` {
		t.Fatalf("function_call_output parts were rewritten: %s", string(items[2]["output"]))
	}
	var reasoningSignature string
	if err := json.Unmarshal(items[0]["encrypted_content"], &reasoningSignature); err != nil {
		t.Fatalf("decode reasoning encrypted_content: %v", err)
	}
	if reasoningSignature != reasoningSigClaudeEchoPrefix+"claude-signature-shape" {
		t.Fatalf("reasoning encrypted_content = %q, want the marked signature", reasoningSignature)
	}
}

// reasoningItemOf returns the first reasoning output item, failing when absent.
func reasoningItemOf(t *testing.T, items []ResponsesItem) ResponsesItem {
	t.Helper()
	for _, item := range items {
		if item.Type == "reasoning" {
			return item
		}
	}
	t.Fatalf("expected a reasoning output item, got %#v", items)
	return ResponsesItem{}
}

// mustJSONString encodes value as a JSON string literal (used to splice the wire
// signature back into a request body).
func mustJSONString(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %q: %v", value, err)
	}
	return string(encoded)
}
