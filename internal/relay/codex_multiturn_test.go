package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	openaiInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func mtStrPtr(value string) *string { return &value }

func mtNewAttempt(t *testing.T, req *model.InternalLLMRequest, codexClient bool) *relayAttempt {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	if codexClient {
		c.Request.Header.Set("Originator", defaultCodexOriginator)
	}
	return &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: req,
			apiKeyID:        1,
			userID:          1,
		},
		channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse},
	}
}

func mtTransformResponses(t *testing.T, body string) *model.InternalLLMRequest {
	t.Helper()
	req, err := (&openaiInbound.ResponseInbound{}).TransformRequest(context.Background(), []byte(body))
	if err != nil {
		t.Fatalf("ResponseInbound.TransformRequest: %v", err)
	}
	return req
}

func mtRecordTurn(t *testing.T, responseID string, ra *relayAttempt, assistant *model.Message) {
	t.Helper()
	resp := &model.InternalLLMResponse{ID: responseID}
	if assistant != nil {
		resp.Choices = []model.Choice{{Index: 0, Message: assistant}}
	}
	messages := ra.responsesSessionTranscriptFromResponse(resp)
	if len(messages) == 0 {
		t.Fatalf("recording turn %s produced empty transcript", responseID)
	}
	recordResponsesSessionTranscriptOwned(responseID, messages, cloneResponsesSessionTools(ra.internalRequest.Tools), ra.apiKeyID, ra.userID)
}

func mtRawItems(t *testing.T, raw json.RawMessage) []map[string]any {
	t.Helper()
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode ResponsesInputRaw: %v raw=%s", err, string(raw))
	}
	return items
}

func mtWireBody(t *testing.T, req *model.InternalLLMRequest) map[string]any {
	t.Helper()
	httpReq, err := (&openaiOutbound.ResponseOutbound{}).TransformRequest(
		context.Background(), req, "https://upstream.example", "synthetic-test-key")
	if err != nil {
		t.Fatalf("ResponseOutbound.TransformRequest: %v", err)
	}
	defer httpReq.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(httpReq.Body).Decode(&body); err != nil {
		t.Fatalf("decode outbound body: %v", err)
	}
	return body
}

func mtFirstTextPart(content any) string {
	parts, ok := content.([]any)
	if !ok {
		return ""
	}
	for _, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if text, ok := part["text"].(string); ok {
			return text
		}
	}
	return ""
}

// Two-turn bridge with parallel tool calls: the rebuilt codex input must keep the
// conversation context, pair every function_call_output to its own call_id, prune the
// unanswered sibling call, and preserve continuation + non-target fields on the wire.
func TestCodexMultiturnBridgeKeepsParallelToolCallPairsAndContext(t *testing.T) {
	clearResponsesSessionCacheForTest()
	prev := "resp_mt_parallel_1"
	encrypted := model.TagOpenAIEncryptedContent("gAAAAABmt-parallel-cipher")
	reasoningSummary := "plan both reads"
	phase := "commentary"
	assistantText := "checking both files"
	recordResponsesSessionTranscriptOwned(prev, []model.Message{
		{Role: "user", Content: model.MessageContent{Content: mtStrPtr("read a.go and b.go")}},
		{
			Role:               "assistant",
			Content:            model.MessageContent{Content: &assistantText},
			ReasoningSignature: &encrypted,
			ReasoningContent:   &reasoningSummary,
			ResponsesPhase:     &phase,
			ToolCalls: []model.ToolCall{
				{ID: "call_a", Type: "function", Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"a.go"}`}},
				{ID: "call_b", Type: "function", Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"b.go"}`}},
				{ID: "call_orphan", Type: "function", Function: model.FunctionCall{Name: "read_file", Arguments: `{"path":"orphan.go"}`}},
			},
		},
	}, []model.Tool{{Type: "function", Function: model.Function{Name: "read_file"}}}, 1, 1)

	req := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_mt_parallel_1",
		"input":[
			{"type":"function_call_output","call_id":"call_b","output":"B-BODY"},
			{"type":"function_call_output","call_id":"call_a","output":"A-BODY"}
		],
		"metadata":{"trace":"mt-keep"},
		"temperature":0.25,
		"reasoning":{"effort":"high","summary":"detailed"},
		"text":{"verbosity":"medium"}
	}`)
	ra := mtNewAttempt(t, req, false)
	ra.prepareCodexRequestShape()

	if req.PreviousResponseID != nil {
		t.Fatalf("bridged continuation must drop previous_response_id, got %#v", req.PreviousResponseID)
	}
	if len(req.Tools) != 0 || req.ToolChoice != nil {
		t.Fatalf("tool-output continuation must not inject default tools/tool_choice, tools=%#v choice=%#v", req.Tools, req.ToolChoice)
	}
	if req.Store == nil || *req.Store {
		t.Fatalf("codex shape must force store=false, got %#v", req.Store)
	}
	if !containsString(req.Include, "reasoning.encrypted_content") {
		t.Fatalf("missing reasoning.encrypted_content include: %#v", req.Include)
	}
	if req.ParallelToolCalls == nil || *req.ParallelToolCalls {
		t.Fatalf("Lite model must force parallel_tool_calls=false, got %#v", req.ParallelToolCalls)
	}
	if req.ReasoningContext != "all_turns" {
		t.Fatalf("Lite model must set reasoning.context=all_turns, got %q", req.ReasoningContext)
	}
	if req.ReasoningEffort != "high" || req.ReasoningSummary != "detailed" {
		t.Fatalf("client reasoning fields must survive, effort=%q summary=%q", req.ReasoningEffort, req.ReasoningSummary)
	}
	if string(req.ResponsesTextRaw) != `{"verbosity":"medium"}` {
		t.Fatalf("explicit text raw must survive, got %s", string(req.ResponsesTextRaw))
	}
	if req.Metadata["trace"] != "mt-keep" || req.Temperature == nil || *req.Temperature != 0.25 {
		t.Fatalf("non-target request fields must survive, metadata=%#v temperature=%#v", req.Metadata, req.Temperature)
	}

	items := mtRawItems(t, req.ResponsesInputRaw)
	callArgs := map[string]string{}
	callCount := map[string]int{}
	outputText := map[string]string{}
	var userText, assistantMsg string
	var assistantPhase any
	var reasoningEncrypted string
	for _, item := range items {
		switch item["type"] {
		case "message":
			switch item["role"] {
			case "user":
				userText = mtFirstTextPart(item["content"])
			case "assistant":
				assistantMsg = mtFirstTextPart(item["content"])
				assistantPhase = item["phase"]
			}
		case "reasoning":
			if s, ok := item["encrypted_content"].(string); ok {
				reasoningEncrypted = s
			}
		case "function_call":
			id, _ := item["call_id"].(string)
			callCount[id]++
			if args, ok := item["arguments"].(string); ok {
				callArgs[id] = args
			}
		case "function_call_output":
			id, _ := item["call_id"].(string)
			if out, ok := item["output"].(string); ok {
				outputText[id] = out
			}
		}
	}
	if userText != "read a.go and b.go" || assistantMsg != "checking both files" {
		t.Fatalf("conversation context lost, user=%q assistant=%q items=%#v", userText, assistantMsg, items)
	}
	if assistantPhase != "commentary" {
		t.Fatalf("assistant message phase must survive transcript resynthesis, got %#v items=%#v", assistantPhase, items)
	}
	if reasoningEncrypted != "gAAAAABmt-parallel-cipher" {
		t.Fatalf("encrypted reasoning continuity lost, got %q items=%#v", reasoningEncrypted, items)
	}
	if callCount["call_a"] != 1 || callCount["call_b"] != 1 || callCount["call_orphan"] != 0 {
		t.Fatalf("expected both answered calls once and orphan pruned, got counts=%#v items=%#v", callCount, items)
	}
	if callArgs["call_a"] != `{"path":"a.go"}` || callArgs["call_b"] != `{"path":"b.go"}` {
		t.Fatalf("tool call arguments/call_id mapping drifted: %#v", callArgs)
	}
	if outputText["call_a"] != "A-BODY" || outputText["call_b"] != "B-BODY" {
		t.Fatalf("tool outputs must stay matched to their call_id: %#v", outputText)
	}

	wire := mtWireBody(t, req)
	if wire["store"] != false {
		t.Fatalf("wire store=%#v, want false", wire["store"])
	}
	if wire["parallel_tool_calls"] != false {
		t.Fatalf("wire parallel_tool_calls=%#v, want false", wire["parallel_tool_calls"])
	}
	if _, ok := wire["previous_response_id"]; ok {
		t.Fatalf("wire must not forward previous_response_id after rebuild: %#v", wire["previous_response_id"])
	}
	reasoning, ok := wire["reasoning"].(map[string]any)
	if !ok || reasoning["context"] != "all_turns" || reasoning["effort"] != "high" || reasoning["summary"] != "detailed" {
		t.Fatalf("wire reasoning fields drifted: %#v", wire["reasoning"])
	}
	if !arrayContainsString(wire["include"], "reasoning.encrypted_content") {
		t.Fatalf("wire include missing reasoning.encrypted_content: %#v", wire["include"])
	}
	metadata, _ := wire["metadata"].(map[string]any)
	if metadata["trace"] != "mt-keep" {
		t.Fatalf("wire metadata lost: %#v", wire["metadata"])
	}
	if wire["temperature"] != 0.25 {
		t.Fatalf("wire temperature=%#v, want 0.25", wire["temperature"])
	}
	if text, _ := wire["text"].(map[string]any); text["verbosity"] != "medium" {
		t.Fatalf("wire text lost explicit verbosity: %#v", wire["text"])
	}
}

// A bridged custom (freeform) tool call must keep its custom_tool_call type and put the
// freeform payload in `input`, not flatten into function_call/arguments, and its tool
// output must pair back as custom_tool_call_output (never function_call_output).
func TestCodexMultiturnBridgePreservesCustomToolCallFreeformInput(t *testing.T) {
	clearResponsesSessionCacheForTest()
	prev := "resp_mt_custom_1"
	freeform := "const r = await tools.shell_command({\"command\":\"pwd\"});\ntext(r);\n"
	recordResponsesSessionTranscriptOwned(prev, []model.Message{
		{Role: "user", Content: model.MessageContent{Content: mtStrPtr("run custom tool")}},
		{Role: "assistant", ToolCalls: []model.ToolCall{{
			ID: "call_custom_mt", Type: model.ToolCallTypeCustom,
			Function: model.FunctionCall{Name: "exec", Arguments: freeform},
		}}},
	}, []model.Tool{{Type: "function", Function: model.Function{Name: "exec"}}}, 1, 1)

	req := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_mt_custom_1",
		"input":[
			{"type":"custom_tool_call_output","call_id":"call_custom_mt","output":"custom-ok"}
		]
	}`)
	ra := mtNewAttempt(t, req, false)
	ra.prepareCodexRequestShape()
	items := mtRawItems(t, req.ResponsesInputRaw)
	customCount := 0
	functionCallCount := 0
	customOutputCount := 0
	functionOutputCount := 0
	var outputText string
	for _, item := range items {
		switch item["type"] {
		case "custom_tool_call":
			customCount++
			if item["call_id"] != "call_custom_mt" || item["name"] != "exec" {
				t.Fatalf("unexpected custom_tool_call item: %#v", item)
			}
			if got, _ := item["input"].(string); got != freeform {
				t.Fatalf("custom freeform input lost: got %q want %q (item=%#v)", got, freeform, item)
			}
			if _, hasArgs := item["arguments"]; hasArgs {
				t.Fatalf("custom_tool_call must not carry arguments: %#v", item)
			}
		case "function_call":
			if item["call_id"] == "call_custom_mt" {
				functionCallCount++
			}
		case "custom_tool_call_output":
			if item["call_id"] == "call_custom_mt" {
				customOutputCount++
				outputText, _ = item["output"].(string)
				if _, hasArgs := item["arguments"]; hasArgs {
					t.Fatalf("custom_tool_call_output must not carry arguments: %#v", item)
				}
			}
		case "function_call_output":
			if item["call_id"] == "call_custom_mt" {
				functionOutputCount++
			}
		}
	}
	if customCount != 1 || functionCallCount != 0 {
		t.Fatalf("custom tool call must resynthesize as custom_tool_call (not function_call), custom=%d function=%d items=%#v",
			customCount, functionCallCount, items)
	}
	if customOutputCount != 1 || functionOutputCount != 0 {
		t.Fatalf("custom tool output must pair as custom_tool_call_output (not function_call_output), custom=%d function=%d items=%#v",
			customOutputCount, functionOutputCount, items)
	}
	if outputText != "custom-ok" {
		t.Fatalf("custom tool output pairing lost: %q items=%#v", outputText, items)
	}
}

// Three-turn conversation recorded through the production transcript helper: user and
// assistant context from earlier turns, a tool call issued on turn 2, and its output on
// turn 3 must all survive the codex-shape rebuild with matching call_id and wire fields.
func TestCodexMultiturnBridgeKeepsThreeTurnContextAndToolOutput(t *testing.T) {
	clearResponsesSessionCacheForTest()

	turn1 := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"input":"Remember CTX-MT-1",
		"stream":true
	}`)
	ra1 := mtNewAttempt(t, turn1, false)
	ra1.prepareCodexRequestShape()
	turn1Phase := "commentary"
	turn1Reply := "ack-mt-1"
	mtRecordTurn(t, "resp_mt_turn_1", ra1, &model.Message{
		Role:           "assistant",
		Content:        model.MessageContent{Content: &turn1Reply},
		ResponsesPhase: &turn1Phase,
	})

	turn2 := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_mt_turn_1",
		"input":"Call the lookup tool"
	}`)
	ra2 := mtNewAttempt(t, turn2, false)
	ra2.prepareCodexRequestShape()
	if turn2.PreviousResponseID != nil {
		t.Fatalf("turn2 must rebuild from transcript and drop previous_response_id")
	}
	mtRecordTurn(t, "resp_mt_turn_2", ra2, &model.Message{
		Role: "assistant",
		ToolCalls: []model.ToolCall{{
			ID: "call_mt_2", Type: "function",
			Function: model.FunctionCall{Name: "lookup", Arguments: `{"q":"ctx"}`},
		}},
	})

	turn3 := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_mt_turn_2",
		"input":[
			{"type":"function_call_output","call_id":"call_mt_2","output":"X-RESULT"}
		],
		"metadata":{"trace":"mt-turn3"},
		"temperature":0.5,
		"reasoning":{"effort":"high","summary":"detailed"},
		"text":{"verbosity":"medium"}
	}`)
	ra3 := mtNewAttempt(t, turn3, false)
	ra3.prepareCodexRequestShape()

	if turn3.PreviousResponseID != nil {
		t.Fatalf("turn3 must drop previous_response_id after rebuild, got %#v", turn3.PreviousResponseID)
	}
	if len(turn3.Tools) != 0 || turn3.ToolChoice != nil {
		t.Fatalf("turn3 tool-output continuation must not inject default tools/tool_choice, tools=%#v choice=%#v", turn3.Tools, turn3.ToolChoice)
	}
	if turn3.Store == nil || *turn3.Store || turn3.ParallelToolCalls == nil || *turn3.ParallelToolCalls || turn3.ReasoningContext != "all_turns" {
		t.Fatalf("continuation fields drifted: store=%#v parallel=%#v context=%q", turn3.Store, turn3.ParallelToolCalls, turn3.ReasoningContext)
	}
	if turn3.Metadata["trace"] != "mt-turn3" || turn3.Temperature == nil || *turn3.Temperature != 0.5 {
		t.Fatalf("non-target fields drifted: metadata=%#v temperature=%#v", turn3.Metadata, turn3.Temperature)
	}

	items := mtRawItems(t, turn3.ResponsesInputRaw)
	var texts []string
	var assistantPhase any
	var sawCall, sawOutput bool
	for _, item := range items {
		switch item["type"] {
		case "message":
			if item["role"] == "assistant" && item["phase"] != nil {
				assistantPhase = item["phase"]
			}
			if txt := mtFirstTextPart(item["content"]); txt != "" {
				role, _ := item["role"].(string)
				texts = append(texts, role+":"+txt)
			}
		case "function_call":
			if item["call_id"] == "call_mt_2" && item["name"] == "lookup" && item["arguments"] == `{"q":"ctx"}` {
				sawCall = true
			}
		case "function_call_output":
			if item["call_id"] == "call_mt_2" && item["output"] == "X-RESULT" {
				sawOutput = true
			}
		}
	}
	joined := strings.Join(texts, "|")
	for _, want := range []string{"user:Remember CTX-MT-1", "assistant:ack-mt-1", "user:Call the lookup tool"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("three-turn context lost %q: got %q items=%#v", want, joined, items)
		}
	}
	if assistantPhase != "commentary" {
		t.Fatalf("turn1 assistant phase lost across three turns: got %#v items=%#v", assistantPhase, items)
	}
	if !sawCall || !sawOutput {
		t.Fatalf("prior turn call + current tool output not paired by call_id: call=%v output=%v items=%#v", sawCall, sawOutput, items)
	}

	wire := mtWireBody(t, turn3)
	if _, ok := wire["previous_response_id"]; ok {
		t.Fatalf("wire must not carry previous_response_id after rebuild: %#v", wire["previous_response_id"])
	}
	if wire["store"] != false || wire["parallel_tool_calls"] != false {
		t.Fatalf("wire continuation fields drifted: store=%#v parallel=%#v", wire["store"], wire["parallel_tool_calls"])
	}
	if reasoning, _ := wire["reasoning"].(map[string]any); reasoning["context"] != "all_turns" {
		t.Fatalf("wire reasoning.context drifted: %#v", wire["reasoning"])
	}
	if text, _ := wire["text"].(map[string]any); text["verbosity"] != "medium" {
		t.Fatalf("wire text drifted: %#v", wire["text"])
	}
	if wire["temperature"] != 0.5 {
		t.Fatalf("wire temperature drifted: %#v", wire["temperature"])
	}
	if metadata, _ := wire["metadata"].(map[string]any); metadata["trace"] != "mt-turn3" {
		t.Fatalf("wire metadata drifted: %#v", wire["metadata"])
	}
}

// A genuine codex-shaped multi-turn input (developer + user + reasoning + parallel
// function/custom calls + outputs) is forwarded byte-for-byte: no transcript rebuild,
// no default agent/tool injection, and the explicit continuation fields are coerced
// while non-target fields survive to the outbound wire.
func TestCodexMultiturnRealCodexRawInputForwardedWithContinuationFields(t *testing.T) {
	clearResponsesSessionCacheForTest()
	rawInput := `[{"type":"message","role":"developer","content":[{"type":"input_text","text":"You are a coding agent."}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"run two tools"}]},` +
		`{"type":"reasoning","encrypted_content":"gAAAAABmt-raw","summary":[]},` +
		`{"type":"function_call","call_id":"call_raw_a","name":"shell_command","arguments":"{\"command\":\"pwd\"}"},` +
		`{"type":"custom_tool_call","call_id":"call_raw_c","name":"exec","input":"echo hi"},` +
		`{"type":"function_call_output","call_id":"call_raw_a","output":"/work"},` +
		`{"type":"custom_tool_call_output","call_id":"call_raw_c","output":"hi"}]`
	body := `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_real_codex_prev",
		"input":` + rawInput + `,
		"include":["custom.keep"],
		"store":false,
		"parallel_tool_calls":false,
		"reasoning":{"effort":"high","summary":"auto","context":"client_chosen"},
		"text":{"verbosity":"high"},
		"tool_choice":"auto",
		"tools":[{"type":"function","name":"shell_command","parameters":{"type":"object"}}],
		"metadata":{"trace":"raw-mt"},
		"temperature":0.1
	}`
	req := mtTransformResponses(t, body)
	ra := mtNewAttempt(t, req, true)
	ra.prepareCodexRequestShape()

	if string(req.ResponsesInputRaw) != rawInput {
		t.Fatalf("genuine codex raw input must be forwarded byte-for-byte:\n got: %s\nwant: %s", string(req.ResponsesInputRaw), rawInput)
	}
	if req.PreviousResponseID == nil || *req.PreviousResponseID != "resp_real_codex_prev" {
		t.Fatalf("real codex continuation cursor must not be bridged away, got %#v", req.PreviousResponseID)
	}
	if req.Store == nil || *req.Store || req.ParallelToolCalls == nil || *req.ParallelToolCalls {
		t.Fatalf("explicit store=false/parallel_tool_calls=false must survive the shaper, store=%#v parallel=%#v", req.Store, req.ParallelToolCalls)
	}
	if req.ReasoningContext != "all_turns" || req.ReasoningSummary != "auto" || req.ReasoningEffort != "high" {
		t.Fatalf("reasoning continuation fields drifted: context=%q summary=%q effort=%q", req.ReasoningContext, req.ReasoningSummary, req.ReasoningEffort)
	}
	if len(req.Include) != 2 || req.Include[0] != "custom.keep" || req.Include[1] != "reasoning.encrypted_content" {
		t.Fatalf("include must keep existing entries and append encrypted_content, got %#v", req.Include)
	}
	if req.ResponsesInstructions == nil || *req.ResponsesInstructions != "" {
		t.Fatalf("self-contained codex turn must suppress hoisted instructions, got %#v", req.ResponsesInstructions)
	}
	if len(req.ResponsesToolsRaw) != 1 {
		t.Fatalf("explicit raw tools must survive, got %#v", req.ResponsesToolsRaw)
	}
	for _, msg := range req.Messages {
		if msg.Content.Content != nil && strings.Contains(*msg.Content.Content, "You are Codex, a coding agent based on GPT-5") {
			t.Fatalf("self-contained codex turn must not inject default agent context, got %#v", req.Messages)
		}
	}
	if string(req.ResponsesTextRaw) != `{"verbosity":"high"}` {
		t.Fatalf("explicit text raw must survive, got %s", string(req.ResponsesTextRaw))
	}
	if req.Metadata["trace"] != "raw-mt" || req.Temperature == nil || *req.Temperature != 0.1 {
		t.Fatalf("non-target fields drifted: metadata=%#v temperature=%#v", req.Metadata, req.Temperature)
	}

	wire := mtWireBody(t, req)
	if wire["previous_response_id"] != "resp_real_codex_prev" {
		t.Fatalf("wire previous_response_id drifted: %#v", wire["previous_response_id"])
	}
	if wire["store"] != false || wire["parallel_tool_calls"] != false {
		t.Fatalf("wire continuation fields drifted: store=%#v parallel=%#v", wire["store"], wire["parallel_tool_calls"])
	}
	if reasoning, _ := wire["reasoning"].(map[string]any); reasoning["context"] != "all_turns" || reasoning["summary"] != "auto" || reasoning["effort"] != "high" {
		t.Fatalf("wire reasoning fields drifted: %#v", wire["reasoning"])
	}
	if text, _ := wire["text"].(map[string]any); text["verbosity"] != "high" {
		t.Fatalf("wire text drifted: %#v", wire["text"])
	}
	if wire["tool_choice"] != "auto" {
		t.Fatalf("wire tool_choice drifted: %#v", wire["tool_choice"])
	}
	if _, ok := wire["instructions"]; ok {
		t.Fatalf("self-contained codex wire must omit hoisted instructions: %#v", wire["instructions"])
	}
	tools, _ := wire["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("wire raw tools drifted: %#v", wire["tools"])
	}
	wireInput, ok := wire["input"].([]any)
	if !ok || len(wireInput) != 7 {
		t.Fatalf("wire raw input item count drifted: %#v", wire["input"])
	}
	seenTypes := map[string]int{}
	for _, raw := range wireInput {
		item, _ := raw.(map[string]any)
		if typ, _ := item["type"].(string); typ != "" {
			seenTypes[typ]++
		}
	}
	for _, want := range []string{"reasoning", "function_call", "custom_tool_call", "function_call_output", "custom_tool_call_output"} {
		if seenTypes[want] != 1 {
			t.Fatalf("wire raw input lost %q: %#v", want, seenTypes)
		}
	}
	if metadata, _ := wire["metadata"].(map[string]any); metadata["trace"] != "raw-mt" {
		t.Fatalf("wire metadata drifted: %#v", wire["metadata"])
	}
	if wire["temperature"] != 0.1 {
		t.Fatalf("wire temperature drifted: %#v", wire["temperature"])
	}
}
