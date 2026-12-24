package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"testing"

	inboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func assertNoJSONKey(t *testing.T, raw []byte, forbidden string) {
	t.Helper()

	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode JSON: %v raw=%s", err, string(raw))
	}
	var walk func(value any, path string)
	walk = func(value any, path string) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				childPath := path + "." + key
				if key == forbidden {
					t.Fatalf("JSON contains forbidden %q key at %s: %s", forbidden, childPath, string(raw))
				}
				walk(child, childPath)
			}
		case []any:
			for index, child := range typed {
				walk(child, fmt.Sprintf("%s[%d]", path, index))
			}
		}
	}
	walk(decoded, "$")
}

// A Responses client's replayed namespaced function_call history must reach a
// Chat upstream without the Responses-only namespace key, while the call's id,
// name, and arguments survive intact. Namespace remains available on the
// in-memory Go model for Responses-side replay, but not in internal JSON.
func TestResponsesNamespacedFunctionCallHistoryDoesNotLeakIntoChatWire(t *testing.T) {
	const body = `{` +
		`"model":"gpt-4o-mini",` +
		`"input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"Run both lookups."}]},` +
		`{"type":"function_call","call_id":"call_ns_alpha","name":"lookup","namespace":"ns_alpha","arguments":"{\"id\":\"alpha-1\"}"},` +
		`{"type":"function_call","call_id":"call_ns_beta","name":"lookup","namespace":"ns_beta","arguments":"{\"key\":\"beta-1\"}"},` +
		`{"type":"function_call_output","call_id":"call_ns_alpha","namespace":"ns_alpha","output":"ALPHA-RESULT"},` +
		`{"type":"function_call_output","call_id":"call_ns_beta","namespace":"ns_beta","output":"BETA-RESULT"}` +
		`]` +
		`}`

	internalReq, err := (&inboundOpenAI.ResponseInbound{}).TransformRequest(context.Background(), []byte(body))
	if err != nil {
		t.Fatalf("inbound TransformRequest: %v", err)
	}

	gotNamespaces := map[string]string{}
	for _, message := range internalReq.Messages {
		for _, toolCall := range message.ToolCalls {
			gotNamespaces[toolCall.ID] = toolCall.Function.Namespace
		}
	}
	if gotNamespaces["call_ns_alpha"] != "ns_alpha" || gotNamespaces["call_ns_beta"] != "ns_beta" {
		t.Fatalf("inbound namespace was not carried on the internal Go model: %#v", gotNamespaces)
	}

	internalJSON, err := json.Marshal(internalReq)
	if err != nil {
		t.Fatalf("marshal internal request: %v", err)
	}
	assertNoJSONKey(t, internalJSON, "namespace")

	httpReq, err := (&ChatOutbound{}).TransformRequest(context.Background(), internalReq, "https://upstream.example", "test-key")
	if err != nil {
		t.Fatalf("chat outbound TransformRequest: %v", err)
	}
	defer httpReq.Body.Close()
	raw, err := io.ReadAll(httpReq.Body)
	if err != nil {
		t.Fatalf("read chat outbound body: %v", err)
	}
	assertNoJSONKey(t, raw, "namespace")

	var wire struct {
		Messages []struct {
			Role      string `json:"role"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode chat outbound body: %v raw=%s", err, string(raw))
	}

	type toolCallFields struct {
		id, typ, name, arguments string
	}
	gotCalls := map[string]toolCallFields{}
	for _, message := range wire.Messages {
		for _, toolCall := range message.ToolCalls {
			gotCalls[toolCall.ID] = toolCallFields{
				id:        toolCall.ID,
				typ:       toolCall.Type,
				name:      toolCall.Function.Name,
				arguments: toolCall.Function.Arguments,
			}
		}
	}
	wantCalls := map[string]toolCallFields{
		"call_ns_alpha": {id: "call_ns_alpha", typ: "function", name: "lookup", arguments: `{"id":"alpha-1"}`},
		"call_ns_beta":  {id: "call_ns_beta", typ: "function", name: "lookup", arguments: `{"key":"beta-1"}`},
	}
	if len(gotCalls) != len(wantCalls) {
		t.Fatalf("chat wire tool_calls=%d want %d: %#v", len(gotCalls), len(wantCalls), gotCalls)
	}
	for id, want := range wantCalls {
		got, ok := gotCalls[id]
		if !ok {
			t.Fatalf("chat wire missing tool_call %s: %#v", id, gotCalls)
		}
		if got != want {
			t.Fatalf("chat wire tool_call %s drifted: got %#v want %#v", id, got, want)
		}
	}
}

// Chat clients must not receive the Responses-only namespace field either when
// an internal response carrying it is serialized directly to the Chat wire.
func TestChatInboundDoesNotLeakFunctionCallNamespace(t *testing.T) {
	response := &model.InternalLLMResponse{
		ID:      "chatcmpl_ns",
		Object:  "chat.completion",
		Created: 1700000000,
		Model:   "gpt-4o-mini",
		Choices: []model.Choice{{
			Index: 0,
			Message: &model.Message{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:    "call_ns_alpha",
					Type:  "function",
					Index: 0,
					Function: model.FunctionCall{
						Name:      "lookup",
						Namespace: "ns_alpha",
						Arguments: `{"id":"alpha-1"}`,
					},
				}},
			},
		}},
	}

	body, err := (&inboundOpenAI.ChatInbound{}).TransformResponse(context.Background(), response)
	if err != nil {
		t.Fatalf("chat inbound TransformResponse: %v", err)
	}
	assertNoJSONKey(t, body, "namespace")

	var wire struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decode chat inbound body: %v raw=%s", err, string(body))
	}
	if len(wire.Choices) != 1 || len(wire.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("chat inbound response lost tool_calls: %s", string(body))
	}
	call := wire.Choices[0].Message.ToolCalls[0]
	if call.ID != "call_ns_alpha" || call.Function.Name != "lookup" || call.Function.Arguments != `{"id":"alpha-1"}` {
		t.Fatalf("chat inbound tool_call drifted: %#v", call)
	}
}
