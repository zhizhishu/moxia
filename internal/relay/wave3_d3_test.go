package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	inboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	outboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func TestWave3SchemaStrictAndVerbosityPreservation(t *testing.T) {
	inboundReq, err := (&inboundOpenAI.ResponseInbound{}).TransformRequest(context.Background(), []byte(`{
		"model":"gpt-5.6-sol",
		"input":"return json",
		"text":{"format":{"type":"json_schema","name":"result","description":"desc","strict":false,"schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}}}
	}`))
	if err != nil {
		t.Fatalf("inbound TransformRequest: %v", err)
	}
	if inboundReq.ResponseFormat == nil || !strings.Contains(string(inboundReq.ResponseFormat.JSONSchema), `"strict":false`) ||
		!strings.Contains(string(inboundReq.ResponseFormat.JSONSchema), `"name":"result"`) ||
		!strings.Contains(string(inboundReq.ResponseFormat.JSONSchema), `"description":"desc"`) {
		t.Fatalf("inbound did not preserve json_schema wrapper: %#v raw=%s", inboundReq.ResponseFormat, inboundReq.ResponseFormat.JSONSchema)
	}
	// Simulate a Chat-origin internal request (no raw Responses text override) to
	// verify the wrapper is unpacked into native Responses text.format fields.
	inboundReq.ResponsesTextRaw = nil
	converted := outboundOpenAI.ConvertToResponsesRequest(inboundReq)
	if converted.Text == nil || converted.Text.Format == nil {
		t.Fatalf("missing converted text format: %#v", converted.Text)
	}
	f := converted.Text.Format
	if f.Type != "json_schema" || f.Name != "result" || f.Description != "desc" || f.Strict == nil || *f.Strict != false {
		t.Fatalf("converted text.format lost fields: %#v", f)
	}
	if !strings.Contains(string(f.Schema), `"ok"`) || strings.Contains(string(f.Schema), `"name":"result"`) {
		t.Fatalf("converted schema not unwrapped: %s", f.Schema)
	}
	wire, err := json.Marshal(converted)
	if err != nil {
		t.Fatalf("marshal converted: %v", err)
	}
	var decoded struct {
		Text map[string]any `json:"text"`
	}
	_ = json.Unmarshal(wire, &decoded)
	format, _ := decoded.Text["format"].(map[string]any)
	if format["type"] != "json_schema" || format["name"] != "result" || format["description"] != "desc" || format["strict"] != false {
		t.Fatalf("wire text.format drifted: %s", wire)
	}
	if _, ok := decoded.Text["verbosity"]; ok {
		t.Fatalf("typed format must not gain default verbosity: %s", wire)
	}

	// Codex verbosity default must not overwrite an explicit typed format.
	ensureCodexTextVerbosity(inboundReq)
	if len(inboundReq.ResponsesTextRaw) != 0 {
		t.Fatalf("typed format request must not receive default verbosity raw: %s", inboundReq.ResponsesTextRaw)
	}

	// A raw Responses request preserves its text raw bytes verbatim (including format).
	rawInbound, err := (&inboundOpenAI.ResponseInbound{}).TransformRequest(context.Background(), []byte(`{"model":"gpt-5.6-sol","input":"return json","text":{"format":{"type":"json_schema","name":"result","description":"desc","strict":false,"schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}}}}`))
	if err != nil {
		t.Fatalf("raw inbound: %v", err)
	}
	rawWireOut, _ := json.Marshal(outboundOpenAI.ConvertToResponsesRequest(rawInbound))
	if !strings.Contains(string(rawWireOut), `"format":{"type":"json_schema","name":"result","description":"desc","strict":false,"schema":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}}`) {
		t.Fatalf("raw text format was rewritten: %s", rawWireOut)
	}

	// Native raw text is never rewritten.
	rawText := json.RawMessage(`{"format":{"type":"json_schema","name":"x","schema":{"type":"object"}},"verbosity":"high"}`)
	rawReq := &model.InternalLLMRequest{
		Model:            "gpt-5.6-sol",
		RawAPIFormat:     model.APIFormatOpenAIResponse,
		ResponsesTextRaw: rawText,
		Messages:         []model.Message{{Role: "user", Content: model.MessageContent{Content: strPtr("hi")}}},
	}
	ensureCodexTextVerbosity(rawReq)
	rawWire, _ := json.Marshal(outboundOpenAI.ConvertToResponsesRequest(rawReq))
	if !strings.Contains(string(rawWire), `"text":{"format":{"type":"json_schema","name":"x","schema":{"type":"object"}},"verbosity":"high"}`) {
		t.Fatalf("native raw text was rewritten: %s", rawWire)
	}
}

func TestWave3StoreAndParallelTriState(t *testing.T) {
	// Public conversion preserves absent/true/false; it never forces store=false.
	for _, tc := range []struct {
		name string
		val  *bool
		want string
	}{
		{"absent", nil, `"store"`},
		{"true", boolPtr(true), `"store":true`},
		{"false", boolPtr(false), `"store":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &model.InternalLLMRequest{Model: "gpt-5.6-sol", Store: tc.val, Messages: []model.Message{{Role: "user", Content: model.MessageContent{Content: strPtr("hi")}}}}
			wire, err := json.Marshal(outboundOpenAI.ConvertToResponsesRequest(req))
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "absent" {
				if strings.Contains(string(wire), `"store"`) {
					t.Fatalf("absent store must stay absent: %s", wire)
				}
			} else if !strings.Contains(string(wire), tc.want) {
				t.Fatalf("store wire=%s want %s", wire, tc.want)
			}
		})
	}
	// Codex shaper tri-state: absent -> false, false preserved, true rejected.
	absent := &model.InternalLLMRequest{Model: "gpt-5.6-sol", RawAPIFormat: model.APIFormatOpenAIResponse, Messages: []model.Message{{Role: "user", Content: model.MessageContent{Content: strPtr("hi")}}}}
	ra := &relayAttempt{relayRequest: &relayRequest{inboundType: inbound.InboundTypeOpenAIResponse, internalRequest: absent}, channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse}}
	if err := ra.prepareCodexRequestShape(); err != nil || absent.Store == nil || *absent.Store {
		t.Fatalf("absent store on codex shape: err=%v store=%#v", err, absent.Store)
	}
	falseReq := &model.InternalLLMRequest{Model: "gpt-5.6-sol", RawAPIFormat: model.APIFormatOpenAIResponse, Store: boolPtr(false), Messages: []model.Message{{Role: "user", Content: model.MessageContent{Content: strPtr("hi")}}}}
	ra.internalRequest = falseReq
	if err := ra.prepareCodexRequestShape(); err != nil || falseReq.Store == nil || *falseReq.Store {
		t.Fatalf("explicit false store: err=%v store=%#v", err, falseReq.Store)
	}
	trueReq := &model.InternalLLMRequest{Model: "gpt-5.6-sol", RawAPIFormat: model.APIFormatOpenAIResponse, Store: boolPtr(true), Messages: []model.Message{{Role: "user", Content: model.MessageContent{Content: strPtr("hi")}}}}
	ra.internalRequest = trueReq
	if err := ra.prepareCodexRequestShape(); err == nil {
		t.Fatal("explicit store=true must be rejected")
	}

	// parallel_tool_calls tri-state on the Lite contract.
	for _, tc := range []struct {
		name    string
		val     *bool
		want    *bool
		wantErr bool
	}{
		{"absent", nil, boolPtr(false), false},
		{"false", boolPtr(false), boolPtr(false), false},
		{"true", boolPtr(true), boolPtr(true), true},
	} {
		req := &model.InternalLLMRequest{Model: "gpt-5.6-sol", ParallelToolCalls: tc.val}
		err := ensureCodexParallelToolCalls(req)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("%s: expected explicit error", tc.name)
			}
			if req.ParallelToolCalls == nil || *req.ParallelToolCalls != *tc.want {
				t.Fatalf("%s: rejected value rewritten: %#v", tc.name, req.ParallelToolCalls)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: unexpected error %v", tc.name, err)
		}
		if req.ParallelToolCalls == nil || *req.ParallelToolCalls != *tc.want {
			t.Fatalf("%s: got %#v want %v", tc.name, req.ParallelToolCalls, *tc.want)
		}
	}
	// Denylisted model (no Lite header) keeps explicit true.
	denied := &model.InternalLLMRequest{Model: "gpt-5.5", ParallelToolCalls: boolPtr(true)}
	if err := ensureCodexParallelToolCalls(denied); err != nil || denied.ParallelToolCalls == nil || !*denied.ParallelToolCalls {
		t.Fatalf("Lite-denied explicit true drifted: err=%v val=%#v", err, denied.ParallelToolCalls)
	}
}

func TestWave3ExplicitEmptyToolsPresenceAndHistoryRestore(t *testing.T) {
	emptyReq, err := (&inboundOpenAI.ResponseInbound{}).TransformRequest(context.Background(), []byte(`{"model":"gpt-5.6-sol","input":"hi","tools":[]}`))
	if err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	if !emptyReq.ResponsesToolsPresent {
		t.Fatal("explicit empty tools presence lost")
	}
	ra := &relayAttempt{relayRequest: &relayRequest{inboundType: inbound.InboundTypeOpenAIResponse, internalRequest: emptyReq, apiKeyID: 1, userID: 1}, channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse}}
	if err := ra.prepareCodexRequestShape(); err != nil {
		t.Fatalf("prepareCodexRequestShape: %v", err)
	}
	if len(emptyReq.Tools) != 0 || len(emptyReq.ResponsesToolsRaw) != 0 {
		t.Fatalf("explicit empty tools must not gain default tools: %#v", emptyReq.Tools)
	}
	wireReq, err := (&outboundOpenAI.ResponseOutbound{}).TransformRequest(context.Background(), emptyReq, "https://upstream.example", "sk-test")
	if err != nil {
		t.Fatalf("outbound TransformRequest: %v", err)
	}
	wireBytes, _ := io.ReadAll(wireReq.Body)
	var wire map[string]json.RawMessage
	_ = json.Unmarshal(wireBytes, &wire)
	if got, ok := wire["tools"]; !ok || strings.TrimSpace(string(got)) != "[]" {
		t.Fatalf("explicit empty tools not serialized as []: %s", wireBytes)
	}

	// Explicit [] must also block cross-protocol session tool restoration.
	const prev = "resp_wave3_empty_tools_restore"
	recordResponsesSessionTranscriptOwned(prev, []model.Message{{Role: "user", Content: model.MessageContent{Content: strPtr("hi")}}}, []model.Tool{{Type: "function", Function: model.Function{Name: "shell"}}}, 1, 1)
	prevCopy := prev
	emptyReq.PreviousResponseID = &prevCopy
	ra.restoreCodexToolsForStatelessOutbound()
	if len(emptyReq.Tools) != 0 {
		t.Fatalf("explicit empty tools were revived by history restore: %#v", emptyReq.Tools)
	}

	// Omitted tools still get the codex default and history restore.
	omitted, err := (&inboundOpenAI.ResponseInbound{}).TransformRequest(context.Background(), []byte(`{"model":"gpt-5.6-sol","input":"hi"}`))
	if err != nil {
		t.Fatalf("TransformRequest omitted: %v", err)
	}
	if omitted.ResponsesToolsPresent {
		t.Fatal("omitted tools must not set presence")
	}
	raOmitted := &relayAttempt{relayRequest: &relayRequest{inboundType: inbound.InboundTypeOpenAIResponse, internalRequest: omitted}, channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse}}
	if err := raOmitted.prepareCodexRequestShape(); err != nil {
		t.Fatalf("prepare omitted: %v", err)
	}
	if len(omitted.Tools) == 0 {
		t.Fatal("omitted tools should receive codex defaults")
	}
}

func TestWave3InlineToolsNotHoistedToTopLevel(t *testing.T) {
	rawInput := `[{"type":"message","role":"developer","content":[{"type":"input_text","text":"developer"}]},` +
		`{"type":"additional_tools","tools":[{"type":"function","name":"inline_tool","parameters":{"type":"object"}}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]`
	req, err := (&inboundOpenAI.ResponseInbound{}).TransformRequest(context.Background(), []byte(`{"model":"gpt-5.6-sol","input":`+rawInput+`}`))
	if err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	ra := &relayAttempt{relayRequest: &relayRequest{inboundType: inbound.InboundTypeOpenAIResponse, internalRequest: req}, channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse}}
	if err := ra.prepareCodexRequestShape(); err != nil {
		t.Fatalf("prepareCodexRequestShape: %v", err)
	}
	wireReq, err := (&outboundOpenAI.ResponseOutbound{}).TransformRequest(context.Background(), req, "https://upstream.example", "sk-test")
	if err != nil {
		t.Fatalf("outbound TransformRequest: %v", err)
	}
	body, _ := io.ReadAll(wireReq.Body)
	var decoded map[string]json.RawMessage
	_ = json.Unmarshal(body, &decoded)
	if _, exists := decoded["tools"]; exists {
		t.Fatalf("inline tools must not be hoisted to top-level tools: %s", body)
	}
	if !strings.Contains(string(body), `"type":"additional_tools"`) {
		t.Fatalf("inline tools input item lost: %s", body)
	}
}

func TestWave3LateNamespaceMetadataOnlyOnce(t *testing.T) {
	outboundAdapter := &outboundOpenAI.ResponseOutbound{}
	inboundAdapter := &inboundOpenAI.ResponseInbound{}
	feed := func(raw string) string {
		t.Helper()
		internal, err := outboundAdapter.TransformStream(context.Background(), []byte(raw))
		if err != nil {
			t.Fatalf("outbound TransformStream: %v", err)
		}
		if internal == nil {
			return ""
		}
		data, err := inboundAdapter.TransformStream(context.Background(), internal)
		if err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
		return string(data)
	}
	events := []string{
		`{"type":"response.created","response":{"id":"resp_ns_late","object":"response","model":"gpt-5.5","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_late","type":"function_call","call_id":"call_late","name":"lookup","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"q\":1}"}`,
		// Terminal snapshot is the first frame carrying namespace.
		`{"type":"response.completed","response":{"id":"resp_ns_late","object":"response","model":"gpt-5.5","status":"completed","output":[{"id":"fc_late","type":"function_call","call_id":"call_late","name":"lookup","namespace":"ns_terminal","arguments":"{\"q\":1}","status":"completed"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	}
	var all strings.Builder
	for _, ev := range events {
		all.WriteString(feed(ev))
	}
	all.WriteString(feed(`[DONE]`))
	client := all.String()
	var doneNamespace string
	doneCount := 0
	argDeltaCount := 0
	for _, block := range strings.Split(client, "\n\n") {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(block), "data:"))
		if line == "" || line == "[DONE]" {
			continue
		}
		var ev struct {
			Type        string `json:"type"`
			OutputIndex *int   `json:"output_index"`
			Delta       string `json:"delta"`
			Item        *struct {
				Type      string `json:"type"`
				Namespace string `json:"namespace"`
				Arguments string `json:"arguments"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.Type == "response.function_call_arguments.delta" {
			argDeltaCount++
		}
		if ev.Type == "response.output_item.done" && ev.Item != nil && ev.Item.Type == "function_call" {
			doneCount++
			doneNamespace = ev.Item.Namespace
			if ev.Item.Arguments != `{"q":1}` {
				t.Fatalf("done arguments drifted: %#v", ev.Item)
			}
		}
	}
	if doneCount != 1 || doneNamespace != "ns_terminal" {
		t.Fatalf("late terminal namespace not delivered once: done=%d ns=%q SSE=%s", doneCount, doneNamespace, client)
	}
	if argDeltaCount != 1 {
		t.Fatalf("arguments were re-sent with late namespace metadata: deltas=%d SSE=%s", argDeltaCount, client)
	}
	aggregated, err := inboundAdapter.GetInternalResponse(context.Background())
	if err != nil || aggregated == nil || len(aggregated.Choices) == 0 || aggregated.Choices[0].Message == nil {
		t.Fatalf("aggregate failed: %v %#v", err, aggregated)
	}
	calls := aggregated.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Namespace != "ns_terminal" || calls[0].Function.Arguments != `{"q":1}` {
		t.Fatalf("aggregated namespace/args drifted: %#v", calls)
	}
}

func TestWave3SameNameDualNamespaceTerminalSnapshot(t *testing.T) {
	outboundAdapter := &outboundOpenAI.ResponseOutbound{}
	inboundAdapter := &inboundOpenAI.ResponseInbound{}
	feed := func(raw string) string {
		t.Helper()
		internal, err := outboundAdapter.TransformStream(context.Background(), []byte(raw))
		if err != nil {
			t.Fatalf("outbound TransformStream: %v", err)
		}
		if internal == nil {
			return ""
		}
		data, err := inboundAdapter.TransformStream(context.Background(), internal)
		if err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
		return string(data)
	}
	events := []string{
		`{"type":"response.created","response":{"id":"resp_dual_ns","object":"response","model":"gpt-5.5","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"lookup","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"id\":\"a\"}"}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"lookup","arguments":"","status":"in_progress"}}`,
		`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"id\":\"b\"}"}`,
		// Terminal snapshot is in reverse order and is the first frame with namespaces.
		`{"type":"response.completed","response":{"id":"resp_dual_ns","object":"response","model":"gpt-5.5","status":"completed","output":[{"id":"fc_b","type":"function_call","call_id":"call_b","name":"lookup","namespace":"ns_beta","arguments":"{\"id\":\"b\"}","status":"completed"},{"id":"fc_a","type":"function_call","call_id":"call_a","name":"lookup","namespace":"ns_alpha","arguments":"{\"id\":\"a\"}","status":"completed"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	}
	var all strings.Builder
	for _, ev := range events {
		all.WriteString(feed(ev))
	}
	all.WriteString(feed(`[DONE]`))
	doneNS := map[string]string{}
	doneArgs := map[string]string{}
	doneCounts := map[string]int{}
	for _, block := range strings.Split(all.String(), "\n\n") {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(block), "data:"))
		if line == "" || line == "[DONE]" {
			continue
		}
		var ev struct {
			Type string `json:"type"`
			Item *struct {
				Type      string `json:"type"`
				CallID    string `json:"call_id"`
				Namespace string `json:"namespace"`
				Arguments string `json:"arguments"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.Type == "response.output_item.done" && ev.Item != nil && ev.Item.Type == "function_call" {
			doneCounts[ev.Item.CallID]++
			doneNS[ev.Item.CallID] = ev.Item.Namespace
			doneArgs[ev.Item.CallID] = ev.Item.Arguments
		}
	}
	if doneCounts["call_a"] != 1 || doneCounts["call_b"] != 1 || doneNS["call_a"] != "ns_alpha" || doneNS["call_b"] != "ns_beta" {
		t.Fatalf("dual namespace done drifted: counts=%v ns=%v SSE=%s", doneCounts, doneNS, all.String())
	}
	if doneArgs["call_a"] != `{"id":"a"}` || doneArgs["call_b"] != `{"id":"b"}` {
		t.Fatalf("dual namespace arguments drifted: %v", doneArgs)
	}
	aggregated, err := inboundAdapter.GetInternalResponse(context.Background())
	if err != nil || aggregated == nil || len(aggregated.Choices) == 0 {
		t.Fatalf("aggregate: %v %#v", err, aggregated)
	}
	nsByID := map[string]string{}
	for _, tc := range aggregated.Choices[0].Message.ToolCalls {
		nsByID[tc.ID] = tc.Function.Namespace
	}
	if nsByID["call_a"] != "ns_alpha" || nsByID["call_b"] != "ns_beta" {
		t.Fatalf("aggregated dual namespaces drifted: %#v", aggregated.Choices[0].Message.ToolCalls)
	}
}

func TestWave3CodexTurnStateBindingAndHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	otherKey, otherUser := seedRelayTestPrincipal(t)

	var (
		mu          sync.Mutex
		seenHeaders []string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHeaders = append(seenHeaders, r.Header.Get(codexTurnStateHeader))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(codexTurnStateHeader, "opaque-A")
		_, _ = io.WriteString(w, `{"id":"resp_turn_state","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"completed","output":[{"id":"msg_ts","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(upstream.Close)
	channel := createPathTestChannel(t, ctx, "wave3-turn-state", outbound.OutboundTypeOpenAIResponse, upstream.URL, "wave3-turn-state-model", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	_ = channel
	headers := func(turnID string) map[string]string {
		return map[string]string{
			"Content-Type":          "application/json",
			"Session-Id":            "wave3-turn-session",
			"X-Codex-Turn-Metadata": `{"turn_id":"` + turnID + `","session_id":"wave3-turn-session"}`,
		}
	}
	do := func(apiKeyID, userID int, turnID, body string, extra map[string]string) *httptest.ResponseRecorder {
		h := headers(turnID)
		for k, v := range extra {
			h[k] = v
		}
		return wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses", body, h, apiKeyID, userID)
	}
	body := `{"model":"wave3-turn-state-model","stream":false,"input":"hello"}`
	first := do(key.ID, user.ID, "turn-1", body, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("first turn status=%d body=%s", first.Code, first.Body.String())
	}
	if got := first.Header().Get(codexTurnStateHeader); got != "" {
		t.Fatalf("upstream turn-state leaked downstream: %q", got)
	}
	second := do(key.ID, user.ID, "turn-1", body, nil)
	if second.Code != http.StatusOK {
		t.Fatalf("second turn status=%d body=%s", second.Code, second.Body.String())
	}
	// Cross-tenant same session/turn must not inherit.
	third := do(otherKey.ID, otherUser.ID, "turn-1", body, nil)
	if third.Code != http.StatusOK {
		t.Fatalf("foreign turn status=%d body=%s", third.Code, third.Body.String())
	}
	// Same tenant, different turn must not inherit.
	fourth := do(key.ID, user.ID, "turn-2", body, nil)
	if fourth.Code != http.StatusOK {
		t.Fatalf("next turn status=%d body=%s", fourth.Code, fourth.Body.String())
	}
	// Client-supplied turn-state must be stripped and not forwarded.
	fifth := do(key.ID, user.ID, "turn-3", body, map[string]string{"x-codex-turn-state": "client-forged"})
	if fifth.Code != http.StatusOK {
		t.Fatalf("forged header turn status=%d body=%s", fifth.Code, fifth.Body.String())
	}
	mu.Lock()
	got := append([]string(nil), seenHeaders...)
	mu.Unlock()
	if len(got) < 5 {
		t.Fatalf("upstream calls=%d want >=5", len(got))
	}
	if got[0] != "" {
		t.Fatalf("first turn must not send turn-state, got %q", got[0])
	}
	if got[1] != "opaque-A" {
		t.Fatalf("same tenant/session/turn must reuse committed state, got %q", got[1])
	}
	if got[2] != "" {
		t.Fatalf("cross-tenant must not inherit turn-state, got %q", got[2])
	}
	if got[3] != "" {
		t.Fatalf("new turn must not inherit turn-state, got %q", got[3])
	}
	if got[4] != "" {
		t.Fatalf("client-forged turn-state must be stripped/not forwarded, got %q", got[4])
	}

	// Rotation (credential generation change) retires the stored state.
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || len(reloaded.Keys) == 0 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	_, _ = rotateChannelKey(t, ctx, *reloaded, reloaded.Keys[0].ID, "wave3-rotated-key")
	afterRotate := do(key.ID, user.ID, "turn-1", body, nil)
	if afterRotate.Code != http.StatusOK {
		t.Fatalf("after rotation status=%d body=%s", afterRotate.Code, afterRotate.Body.String())
	}
	mu.Lock()
	got = append([]string(nil), seenHeaders...)
	mu.Unlock()
	if got[len(got)-1] != "" {
		t.Fatalf("rotated credential generation must not inherit old turn-state, got %q", got[len(got)-1])
	}

	// TTL + capacity limits.
	oldTTL, oldMax := codexTurnStateTTL, codexTurnStateMaxEntries
	t.Cleanup(func() { codexTurnStateTTL, codexTurnStateMaxEntries = oldTTL, oldMax })
	codexTurnStateTTL = time.Minute
	codexTurnStateMaxEntries = 2
	resetCodexTurnStateStoreForTest()
	scope := codexTurnStateScope{userID: 1, apiKeyID: 2, sessionKey: "s", turnID: "t", channelID: 3, channelKeyID: 4, credentialGeneration: 5, origin: "https://upstream.example", protocol: codexTurnStateProtocolResponses}
	scope2 := scope
	scope2.sessionKey = "s2"
	scope3 := scope
	scope3.sessionKey = "s3"
	codexTurnStatePut(scope, "a")
	codexTurnStatePut(scope2, "b")
	codexTurnStatePut(scope3, "c")
	codexTurnStateStore.Lock()
	entries := len(codexTurnStateStore.items)
	codexTurnStateStore.Unlock()
	if entries > 2 {
		t.Fatalf("turn-state capacity exceeded: %d", entries)
	}
	codexTurnStateTTL = time.Millisecond
	codexTurnStatePut(scope, "a")
	time.Sleep(5 * time.Millisecond)
	if _, ok := codexTurnStateLookup(scope); ok {
		t.Fatal("expired turn-state must not be inherited")
	}
}

func TestWave3TurnStateWinnerOnlyAndRevocation(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	channel := dbmodel.Channel{
		Name: "turn-state-winner", Type: outbound.OutboundTypeOpenAIResponse, Enabled: true, Model: "gpt-5.6-sol",
		BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example"}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "winner-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	scope := codexTurnStateScope{
		userID: user.ID, apiKeyID: key.ID, sessionKey: "winner-session", turnID: "turn-1",
		channelID: reloaded.ID, channelKeyID: reloaded.Keys[0].ID, credentialGeneration: reloaded.Keys[0].CredentialGeneration,
		origin: "https://upstream.example", protocol: codexTurnStateProtocolResponses,
	}
	if !scope.valid() {
		t.Fatal("fixture scope invalid")
	}
	resetCodexTurnStateStoreForTest()
	t.Cleanup(resetCodexTurnStateStoreForTest)
	makeAttempt := func(staged string) *relayAttempt {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		c.Request.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"turn-1"}`)
		return &relayAttempt{
			relayRequest: &relayRequest{
				c: c, apiKeyID: key.ID, userID: user.ID,
				clientSessionKey: "winner-session", clientSessionSource: "header:Session-Id",
				internalRequest: &model.InternalLLMRequest{},
			},
			channel:              reloaded,
			usedKey:              reloaded.Keys[0],
			codexTurnStateStaged: staged,
		}
	}
	// Loser stages but never commits; winner commits.
	loser := &relayAttempt{codexTurnStateStaged: "loser-value"}
	loser.stageCodexTurnStateFromResponse(&http.Response{Header: http.Header{codexTurnStateHeader: {"loser-value"}}})
	if value, ok := codexTurnStateLookup(scope); ok {
		t.Fatalf("staged loser state was committed: %q", value)
	}
	winner := makeAttempt("winner-value")
	winner.commitCodexTurnState()
	if value, ok := codexTurnStateLookup(scope); !ok || value != "winner-value" {
		t.Fatalf("winner commit not stored: %q ok=%v", value, ok)
	}
	otherGeneration := scope
	otherGeneration.credentialGeneration++
	if value, ok := codexTurnStateLookup(otherGeneration); ok {
		t.Fatalf("new credential generation inherited turn-state: %q", value)
	}
	// Revoked API key must not commit/overwrite.
	key.Enabled = false
	if err := op.APIKeyUpdate(&key, dbmodel.User{ID: user.ID, Role: dbmodel.UserRoleAdmin, Status: dbmodel.UserStatusActive}, context.Background()); err != nil {
		t.Fatalf("disable key: %v", err)
	}
	revoked := makeAttempt("revoked-value")
	revoked.commitCodexTurnState()
	if value, ok := codexTurnStateLookup(scope); ok && value == "revoked-value" {
		t.Fatalf("revoked key committed turn-state: %q", value)
	}
}

func TestWave3FirstResponseHeadersRealHTTPCommit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	setIdleSetting(t, dbmodel.SettingKeyFirstByteKeepaliveDelaySeconds, "1")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
	key, user := seedRelayTestPrincipal(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		var reqBody struct {
			Stream bool `json:"stream"`
		}
		_ = json.Unmarshal(bodyBytes, &reqBody)
		if !reqBody.Stream {
			// Non-stream client: send upstream headers immediately, then stall the
			// body so the downstream blank-line keepalive fires and commits JSON heads.
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(1800 * time.Millisecond)
		} else {
			time.Sleep(1800 * time.Millisecond)
		}
		writeCodexShapeResponsesSSEWithText(w, "resp_header_commit", "wave3-header-model", "ok")
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-header-commit", outbound.OutboundTypeOpenAIResponse, upstream.URL, "wave3-header-model", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	router := wave3P2Router(key.ID, user.ID)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	do := func(body string) (*http.Response, string, time.Duration) {
		req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/responses", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		start := time.Now()
		resp, err := (&http.Client{Timeout: 6 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("real HTTP request: %v", err)
		}
		headerAt := time.Since(start)
		defer resp.Body.Close()
		bodyBytes, _ := io.ReadAll(resp.Body)
		return resp, string(bodyBytes), headerAt
	}

	// Streaming client: the first heartbeat commits real SSE headers early while
	// the upstream is still sleeping, and the final stream still arrives.
	resp, streamBody, headerAt := do(`{"model":"wave3-header-model","stream":true,"input":"hi"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status=%d body=%s", resp.StatusCode, streamBody)
	}
	if headerAt >= 1600*time.Millisecond {
		t.Fatalf("stream headers were not committed by the first heartbeat: %s", headerAt)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("stream content-type=%q", ct)
	}
	if resp.Header.Get("X-Accel-Buffering") != "no" || resp.Header.Get(requestIDHeaderOpenAI) == "" {
		t.Fatalf("stream headers missing anti-buffer/request-id: %#v", resp.Header)
	}
	if !strings.Contains(streamBody, ":\n\n") || !strings.Contains(streamBody, "resp_header_commit") {
		t.Fatalf("stream heartbeat or final body missing: %q", streamBody)
	}

	// Non-stream client: the blank-line JSON heartbeat commits application/json
	// headers early and the final body remains valid JSON.
	resp2, jsonBody, headerAt2 := do(`{"model":"wave3-header-model","stream":false,"input":"hi"}`)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("nonstream status=%d body=%s", resp2.StatusCode, jsonBody)
	}
	if headerAt2 >= 1600*time.Millisecond {
		t.Fatalf("nonstream headers were not committed by the blank-line heartbeat: %s", headerAt2)
	}
	if ct := resp2.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("nonstream content-type=%q", ct)
	}
	if resp2.Header.Get(requestIDHeaderOpenAI) == "" {
		t.Fatalf("nonstream request-id missing: %#v", resp2.Header)
	}
	if !strings.HasPrefix(jsonBody, "\n") || !json.Valid([]byte(jsonBody)) {
		t.Fatalf("nonstream body must be valid JSON after blank-line keepalive: %q", jsonBody)
	}
}

func boolPtr(v bool) *bool { return &v }
