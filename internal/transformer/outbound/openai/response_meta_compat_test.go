package openai

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"sort"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Meta's Responses API refuses reasoning.effort "none", message.output_text.logprobs and any
// tool_choice other than "auto", streams reasoning summaries only when reasoning.summary is set,
// and replays reasoning from encrypted_content with a summary attached (dev.meta.ai/docs/reasoning,
// /docs/protocols/responses, /docs/tool-calling, checked 2026-12-12). applyMetaMuseResponsesCompat
// applies exactly those corrections to Meta-bound requests and leaves every other upstream
// byte-identical. These tests drive the real ResponseOutbound.TransformRequest.

func metaCompatString(value string) *string {
	return &value
}

// metaCompatToolLoopRequest is the Chat-client turn the compat subtests mutate: one tool round
// whose reasoning carries no signature, then one whose reasoning carries Meta's encrypted_content
// plus visible text.
func metaCompatToolLoopRequest() *model.InternalLLMRequest {
	empty := ""
	budget := int64(1024)
	toolChoice := "required"
	return &model.InternalLLMRequest{
		Model:           "muse-spark-1.3",
		RawAPIFormat:    model.APIFormatOpenAIChatCompletion,
		ReasoningEffort: "none",
		ReasoningBudget: &budget,
		ToolChoice:      &model.ToolChoice{ToolChoice: &toolChoice},
		Tools: []model.Tool{{
			Type: "function",
			Function: model.Function{
				Name:       "Bash",
				Parameters: json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}}}`),
			},
		}},
		Messages: []model.Message{
			{Role: "system", Content: model.MessageContent{Content: metaCompatString("You are helpful.")}},
			{Role: "user", Content: model.MessageContent{Content: metaCompatString("list files")}},
			{
				Role:             "assistant",
				ReasoningContent: metaCompatString("thinking"),
				Content:          model.MessageContent{Content: &empty},
				ToolCalls: []model.ToolCall{{
					ID:       "call_bash",
					Type:     "function",
					Function: model.FunctionCall{Name: "Bash", Arguments: `{"command":"ls"}`},
				}},
			},
			{
				Role:       "tool",
				ToolCallID: metaCompatString("call_bash"),
				Content:    model.MessageContent{Content: metaCompatString("a.txt")},
			},
			{
				Role:               "assistant",
				ReasoningContent:   metaCompatString("plan"),
				ReasoningSignature: metaCompatString(model.TagOpenAIEncryptedContent("enc-meta")),
				Content:            model.MessageContent{Content: metaCompatString("Running the search.")},
				ToolCalls: []model.ToolCall{{
					ID:       "call_search",
					Type:     "function",
					Function: model.FunctionCall{Name: "ToolSearch", Arguments: `{"query":"x"}`},
				}},
			},
			{
				Role:       "tool",
				ToolCallID: metaCompatString("call_search"),
				Content:    model.MessageContent{Content: metaCompatString("found")},
			},
		},
	}
}

// metaCompatNativeRequest is a native Responses client turn: it owns its own reasoning.summary,
// include, store and input, so nothing but the documented Meta corrections may change it.
func metaCompatNativeRequest(toolChoice string) *model.InternalLLMRequest {
	req := &model.InternalLLMRequest{
		Model:           "muse-ember-1.1",
		RawAPIFormat:    model.APIFormatOpenAIResponse,
		ReasoningEffort: "none",
		Include:         []string{"message.output_text.logprobs", "reasoning.encrypted_content"},
		Messages: []model.Message{{
			Role:    "user",
			Content: model.MessageContent{Content: metaCompatString("hi")},
		}},
	}
	req.ResponsesToolChoiceRaw = json.RawMessage(`"` + toolChoice + `"`)
	return req
}

func metaCompatRequest(t *testing.T, req *model.InternalLLMRequest, baseURL string) (string, map[string]any) {
	t.Helper()

	httpReq, err := (&ResponseOutbound{}).TransformRequest(context.Background(), req, baseURL, "test-key")
	if err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	bodyBytes, err := io.ReadAll(httpReq.Body)
	if err != nil {
		t.Fatalf("read request body: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(bodyBytes, &body); err != nil {
		t.Fatalf("request body is not JSON: %v: %s", err, string(bodyBytes))
	}
	return httpReq.URL.String(), body
}

func metaCompatInputItems(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()

	rawItems, ok := body["input"].([]any)
	if !ok {
		t.Fatalf("input is not an array: %#v", body["input"])
	}
	items := make([]map[string]any, 0, len(rawItems))
	for _, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("input item is not an object: %#v", raw)
		}
		items = append(items, item)
	}
	return items
}

func metaCompatKeys(value map[string]any) []string {
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func TestMetaMuseResponsesCompat(t *testing.T) {
	t.Run("chat tool loop to api.meta.ai", func(t *testing.T) {
		url, body := metaCompatRequest(t, metaCompatToolLoopRequest(), "https://api.meta.ai/v1")

		if url != "https://api.meta.ai/v1/responses" {
			t.Fatalf("target URL = %q, want https://api.meta.ai/v1/responses", url)
		}
		if want := map[string]any{"effort": "minimal", "summary": "auto"}; !reflect.DeepEqual(body["reasoning"], want) {
			t.Fatalf("reasoning = %#v, want %#v (no max_tokens, summary filled for a non-Responses client)", body["reasoning"], want)
		}
		if _, ok := body["tool_choice"]; ok {
			t.Fatalf("tool_choice must be dropped for Meta (only auto is accepted), got %#v", body["tool_choice"])
		}
		if store, ok := body["store"]; !ok || store != false {
			t.Fatalf("store = %#v (present=%v), want false", store, ok)
		}
		if want := []any{"reasoning.encrypted_content"}; !reflect.DeepEqual(body["include"], want) {
			t.Fatalf("include = %#v, want %#v", body["include"], want)
		}

		items := metaCompatInputItems(t, body)
		gotTypes := make([]string, 0, len(items))
		for _, item := range items {
			typ, _ := item["type"].(string)
			gotTypes = append(gotTypes, typ)
		}
		wantTypes := []string{
			"message", "function_call", "function_call_output",
			"reasoning", "function_call", "message", "function_call_output",
		}
		if !reflect.DeepEqual(gotTypes, wantTypes) {
			t.Fatalf("input item types = %#v, want %#v (summary-only reasoning and the empty assistant message are dropped)", gotTypes, wantTypes)
		}

		reasoningItem := items[3]
		if got := reasoningItem["encrypted_content"]; got != "enc-meta" {
			t.Fatalf("replayed reasoning encrypted_content = %#v, want enc-meta", got)
		}
		wantSummary := []any{map[string]any{"type": "summary_text", "text": "plan"}}
		if !reflect.DeepEqual(reasoningItem["summary"], wantSummary) {
			t.Fatalf("replayed reasoning summary = %#v, want %#v", reasoningItem["summary"], wantSummary)
		}

		wantCallIDs := []string{"call_bash", "call_search"}
		callIndex := 0
		for _, item := range items {
			if item["type"] != "function_call" {
				continue
			}
			if got := metaCompatKeys(item); !reflect.DeepEqual(got, []string{"arguments", "call_id", "name", "type"}) {
				t.Fatalf("function_call keys = %#v, want exactly type/call_id/name/arguments", got)
			}
			if item["call_id"] != wantCallIDs[callIndex] {
				t.Fatalf("function_call[%d].call_id = %#v, want %q", callIndex, item["call_id"], wantCallIDs[callIndex])
			}
			callIndex++
		}
		if callIndex != len(wantCallIDs) {
			t.Fatalf("function_call items = %d, want %d", callIndex, len(wantCallIDs))
		}
	})

	t.Run("native responses client keeps its own choices", func(t *testing.T) {
		url, body := metaCompatRequest(t, metaCompatNativeRequest("auto"), "https://api.meta.ai")

		if url != "https://api.meta.ai/v1/responses" {
			t.Fatalf("target URL = %q, want https://api.meta.ai/v1/responses", url)
		}
		if want := map[string]any{"effort": "minimal"}; !reflect.DeepEqual(body["reasoning"], want) {
			t.Fatalf("reasoning = %#v, want %#v (a native client keeps its own missing summary)", body["reasoning"], want)
		}
		if want := []any{"reasoning.encrypted_content"}; !reflect.DeepEqual(body["include"], want) {
			t.Fatalf("include = %#v, want %#v", body["include"], want)
		}
		if body["tool_choice"] != "auto" {
			t.Fatalf("tool_choice = %#v, want auto", body["tool_choice"])
		}
		if _, ok := body["store"]; ok {
			t.Fatalf("a native client's store choice must not be filled, got %#v", body["store"])
		}

		_, required := metaCompatRequest(t, metaCompatNativeRequest("required"), "https://api.meta.ai")
		if _, ok := required["tool_choice"]; ok {
			t.Fatalf("tool_choice=required must be dropped for Meta, got %#v", required["tool_choice"])
		}
	})

	t.Run("other upstreams keep their shape", func(t *testing.T) {
		req := metaCompatToolLoopRequest()
		req.Model = "gpt-5.6-sol"
		_, body := metaCompatRequest(t, req, "https://api.openai.com/v1")

		reasoning, ok := body["reasoning"].(map[string]any)
		if !ok {
			t.Fatalf("reasoning is not an object: %#v", body["reasoning"])
		}
		if reasoning["effort"] != "none" {
			t.Fatalf("reasoning.effort = %#v, want the client's verbatim none", reasoning["effort"])
		}
		if _, ok := reasoning["summary"]; ok {
			t.Fatalf("no summary may be invented for a non-Meta upstream, got %#v", reasoning["summary"])
		}
		if body["tool_choice"] != "required" {
			t.Fatalf("tool_choice = %#v, want required", body["tool_choice"])
		}
		if _, ok := body["store"]; ok {
			t.Fatalf("store must not be filled for a non-Meta upstream, got %#v", body["store"])
		}
		if _, ok := body["include"]; ok {
			t.Fatalf("include must not be filled for a non-Meta upstream, got %#v", body["include"])
		}

		items := metaCompatInputItems(t, body)
		reasoningItems := 0
		emptyAssistantMessage := false
		for _, item := range items {
			switch item["type"] {
			case "reasoning":
				reasoningItems++
			case "message":
				content, _ := item["content"].([]any)
				if item["role"] != "assistant" || len(content) != 1 {
					continue
				}
				part, _ := content[0].(map[string]any)
				if part["type"] == "output_text" && part["text"] == "" {
					emptyAssistantMessage = true
				}
			}
		}
		if reasoningItems != 2 {
			t.Fatalf("input reasoning items = %d, want 2 (nothing dropped)", reasoningItems)
		}
		if !emptyAssistantMessage {
			t.Fatalf("input lost the assistant message with empty output_text: %#v", items)
		}
	})

	t.Run("target detection", func(t *testing.T) {
		// Columns: name, model, base URL, want.
		testCases := []struct {
			name  string
			model string
			host  string
			want  bool
		}{
			{"muse model behind a proxy", "muse-spark-1.3", "https://proxy.example/v1", true},
			{"vendor-prefixed muse model", "meta/Muse-Wonder-1.0", "", true},
			{"foreign model on the meta host", "gpt-5.6-sol", "https://api.meta.ai/v1", true},
			{"meta host as a subdomain suffix", "gpt-5.6-sol", "https://api.meta.ai.proxy.example/v1", false},
			{"openai official", "gpt-5.6-sol", "https://api.openai.com/v1", false},
			{"muse-like name without the prefix", "musette", "", false},
		}
		for _, testCase := range testCases {
			t.Run(testCase.name, func(t *testing.T) {
				got := IsMetaMuseResponsesTarget(testCase.model, testCase.host)
				if got != testCase.want {
					t.Fatalf("IsMetaMuseResponsesTarget(%q, %q) = %v, want %v", testCase.model, testCase.host, got, testCase.want)
				}
			})
		}
	})
}

func TestMetaMuseFloatCreatedAtAndResponseDone(t *testing.T) {
	outbound := &ResponseOutbound{}

	// api.meta.ai emits float timestamps like 1797074104.0 in Responses SSE events.
	createdEvt := []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_meta_1","object":"response","created_at":1797074104.0,"status":"in_progress","model":"muse-ember-1.1","output":[]}}`)
	chunk, err := outbound.TransformStream(context.Background(), createdEvt)
	if err != nil {
		t.Fatalf("TransformStream(response.created with float created_at) failed: %v", err)
	}
	if chunk == nil || chunk.ID != "resp_meta_1" || chunk.Model != "muse-ember-1.1" {
		t.Fatalf("unexpected created chunk: %+v", chunk)
	}

	doneEvt := []byte(`{"type":"response.done","sequence_number":5,"response":{"id":"resp_meta_1","object":"response","created_at":1797074104.5,"status":"completed","model":"muse-ember-1.1","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15}}}`)
	doneChunk, err := outbound.TransformStream(context.Background(), doneEvt)
	if err != nil {
		t.Fatalf("TransformStream(response.done with float created_at) failed: %v", err)
	}
	if doneChunk == nil || len(doneChunk.Choices) != 1 || doneChunk.Choices[0].FinishReason == nil || *doneChunk.Choices[0].FinishReason != "stop" {
		t.Fatalf("unexpected done chunk: %+v", doneChunk)
	}
	if doneChunk.Usage == nil || doneChunk.Usage.PromptTokens != 12 || doneChunk.Usage.CompletionTokens != 3 {
		t.Fatalf("unexpected usage on response.done: %+v", doneChunk.Usage)
	}

	var rawResp ResponsesResponse
	if err := json.Unmarshal([]byte(`{"id":"resp_meta_2","object":"response","created_at":1797074104.0,"model":"muse-ember-1.1","output":[]}`), &rawResp); err != nil {
		t.Fatalf("ResponsesResponse float created_at unmarshal failed: %v", err)
	}
	if rawResp.CreatedAt != 1797074104 {
		t.Fatalf("CreatedAt = %d, want 1797074104", rawResp.CreatedAt)
	}
}
