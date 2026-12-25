package relay

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Synthetic Responses tool declarations with two namespaces that both contain a
// function named "lookup", nested tool arrays, unknown fields at every level, a
// web_search tool, and a standalone function. Nothing here mirrors a specific
// client version's tool counts; it exercises the real inbound -> shape -> outbound
// conversion chain.
const ctnNamespaceToolsJSON = `[` +
	`{"type":"namespace","name":"ns_alpha","description":"alpha namespace","tools":[` +
	`{"type":"function","name":"lookup","description":"alpha lookup","parameters":{"type":"object","properties":{"id":{"type":"string"},"limit":{"type":"integer"}},"required":["id"],"additionalProperties":false},"strict":true,"x-tool-extra":{"rank":1}},` +
	`{"type":"function","name":"other","parameters":{"type":"object"}}` +
	`],"x-namespace-extra":["keep-alpha"]},` +
	`{"type":"namespace","name":"ns_beta","tools":[` +
	`{"type":"function","name":"lookup","description":"beta lookup","parameters":{"type":"object","properties":{"key":{"type":"string"}},"required":["key"],"additionalProperties":false},"strict":false,"x-nested-extra":{"rank":2}},` +
	`{"type":"custom","name":"freeform","description":"freeform tool","format":{"type":"grammar","syntax":"lark","definition":"start: /[a-z]+/"}}` +
	`],"x-namespace-extra":"keep-beta"},` +
	`{"type":"web_search","external_web_access":true,"search_context_size":"high","x-search-extra":"keep-search"},` +
	`{"type":"function","name":"standalone_fn","description":"standalone function","parameters":{"type":"object","properties":{"query":{"type":"string"}}},"strict":true,"x-fn-extra":17}` +
	`]`

const ctnNamespaceToolChoiceJSON = `{"type":"function","name":"lookup","namespace":"ns_alpha","x-choice-extra":{"keep":true}}`

func ctnDecodeJSON(t *testing.T, raw string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatalf("decode synthetic JSON: %v raw=%s", err, raw)
	}
	return value
}

func ctnWireInputItems(t *testing.T, wire map[string]any) []map[string]any {
	t.Helper()
	rawItems, ok := wire["input"].([]any)
	if !ok {
		t.Fatalf("wire input is not an array: %#v", wire["input"])
	}
	items := make([]map[string]any, 0, len(rawItems))
	for _, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("wire input item is not an object: %#v", raw)
		}
		items = append(items, item)
	}
	return items
}

func ctnAssertRawToolFields(t *testing.T, wire map[string]any, wantInputRaw string) {
	t.Helper()
	if got, want := wire["tools"], ctnDecodeJSON(t, ctnNamespaceToolsJSON); !reflect.DeepEqual(got, want) {
		t.Fatalf("wire tools drifted:\n got: %#v\nwant: %#v", got, want)
	}
	if got, want := wire["tool_choice"], ctnDecodeJSON(t, ctnNamespaceToolChoiceJSON); !reflect.DeepEqual(got, want) {
		t.Fatalf("wire tool_choice drifted:\n got: %#v\nwant: %#v", got, want)
	}
	if got, want := wire["input"], ctnDecodeJSON(t, wantInputRaw); !reflect.DeepEqual(got, want) {
		t.Fatalf("wire input drifted:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestCodexResponsesNamespacedToolsAndChoicePreservedThroughWire(t *testing.T) {
	clearResponsesSessionCacheForTest()
	inputRaw := `[{"type":"message","role":"developer","content":[{"type":"input_text","text":"Synthetic developer instructions."}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"Use the declared tools."}]}]`
	body := `{` +
		`"model":"gpt-5.5",` +
		`"instructions":"Synthetic top-level instructions.",` +
		`"input":` + inputRaw + `,` +
		`"tools":` + ctnNamespaceToolsJSON + `,` +
		`"tool_choice":` + ctnNamespaceToolChoiceJSON + `,` +
		`"parallel_tool_calls":true,` +
		`"reasoning":{"effort":"high","summary":"detailed","context":"all_turns"},` +
		`"text":{"verbosity":"medium"},` +
		`"metadata":{"trace":"ctn-namespace-tools"},` +
		`"temperature":0.2,` +
		`"store":false` +
		`}`
	for _, tc := range []struct {
		name        string
		codexClient bool
	}{
		{name: "neutral_plain_responses", codexClient: false},
		{name: "codex_shaped_client", codexClient: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := mtTransformResponses(t, body)
			ra := mtNewAttempt(t, req, tc.codexClient)
			ra.prepareCodexRequestShape()
			wire := mtWireBody(t, req)

			ctnAssertRawToolFields(t, wire, inputRaw)
			if wire["instructions"] != "Synthetic top-level instructions." {
				t.Fatalf("wire instructions drifted: %#v", wire["instructions"])
			}
			if wire["parallel_tool_calls"] != true {
				t.Fatalf("explicit parallel_tool_calls drifted: %#v", wire["parallel_tool_calls"])
			}
			reasoning, _ := wire["reasoning"].(map[string]any)
			if reasoning["effort"] != "high" || reasoning["summary"] != "detailed" || reasoning["context"] != "all_turns" {
				t.Fatalf("wire reasoning drifted: %#v", wire["reasoning"])
			}
			text, _ := wire["text"].(map[string]any)
			if text["verbosity"] != "medium" {
				t.Fatalf("wire text drifted: %#v", wire["text"])
			}
			metadata, _ := wire["metadata"].(map[string]any)
			if metadata["trace"] != "ctn-namespace-tools" {
				t.Fatalf("wire metadata drifted: %#v", wire["metadata"])
			}
			if wire["temperature"] != 0.2 {
				t.Fatalf("wire temperature drifted: %#v", wire["temperature"])
			}
			if wire["store"] != false {
				t.Fatalf("explicit store=false must survive, got %#v", wire["store"])
			}
		})
	}
}

func TestCodexResponsesSyntheticToolContinuationRebuildsOnlyOwnedHistory(t *testing.T) {
	t.Run("same_owner_rebuilds_and_clears_cursor", func(t *testing.T) {
		clearResponsesSessionCacheForTest()
		const prev = "resp_ctn_owned_history"
		recordResponsesSessionTranscriptOwned(prev, []model.Message{
			{Role: "user", Content: model.MessageContent{Content: mtStrPtr("Inspect both namespace tools.")}},
			{Role: "assistant", ToolCalls: []model.ToolCall{
				{ID: "call_ns_alpha", Type: "function", Function: model.FunctionCall{Name: "lookup", Arguments: `{"id":"alpha-1"}`}},
				{ID: "call_ns_beta", Type: "function", Function: model.FunctionCall{Name: "lookup", Arguments: `{"key":"beta-1"}`}},
			}},
		}, nil, 42, 7)

		inputRaw := `[{"type":"function_call_output","call_id":"call_ns_beta","output":"BETA-RESULT"},` +
			`{"type":"function_call_output","call_id":"call_ns_alpha","output":"ALPHA-RESULT"}]`
		body := `{` +
			`"model":"gpt-5.5",` +
			`"previous_response_id":"` + prev + `",` +
			`"input":` + inputRaw + `,` +
			`"tools":` + ctnNamespaceToolsJSON + `,` +
			`"tool_choice":` + ctnNamespaceToolChoiceJSON + `,` +
			`"metadata":{"trace":"ctn-owned-continuation"},` +
			`"temperature":0.3,` +
			`"text":{"verbosity":"medium"}` +
			`}`
		req := mtTransformResponses(t, body)
		ra := mtNewAttempt(t, req, false)
		ra.apiKeyID = 42
		ra.userID = 7
		ra.prepareCodexRequestShape()

		if req.PreviousResponseID != nil {
			t.Fatalf("same-owner rebuilt history must clear previous_response_id, got %#v", req.PreviousResponseID)
		}
		wire := mtWireBody(t, req)
		if _, ok := wire["previous_response_id"]; ok {
			t.Fatalf("wire must not forward previous_response_id after rebuild: %#v", wire["previous_response_id"])
		}
		if got, want := wire["tools"], ctnDecodeJSON(t, ctnNamespaceToolsJSON); !reflect.DeepEqual(got, want) {
			t.Fatalf("wire tools drifted after rebuild:\n got: %#v\nwant: %#v", got, want)
		}
		if got, want := wire["tool_choice"], ctnDecodeJSON(t, ctnNamespaceToolChoiceJSON); !reflect.DeepEqual(got, want) {
			t.Fatalf("wire tool_choice drifted after rebuild:\n got: %#v\nwant: %#v", got, want)
		}
		metadata, _ := wire["metadata"].(map[string]any)
		if metadata["trace"] != "ctn-owned-continuation" {
			t.Fatalf("wire metadata drifted: %#v", wire["metadata"])
		}
		if wire["temperature"] != 0.3 {
			t.Fatalf("wire temperature drifted: %#v", wire["temperature"])
		}
		text, _ := wire["text"].(map[string]any)
		if text["verbosity"] != "medium" {
			t.Fatalf("wire text drifted: %#v", wire["text"])
		}

		items := ctnWireInputItems(t, wire)
		callArgs := map[string]string{}
		callNames := map[string]string{}
		callCounts := map[string]int{}
		outputText := map[string]string{}
		outputCounts := map[string]int{}
		var userText string
		for _, item := range items {
			switch item["type"] {
			case "message":
				if item["role"] == "user" {
					userText = mtFirstTextPart(item["content"])
				}
			case "function_call":
				id, _ := item["call_id"].(string)
				callCounts[id]++
				callNames[id], _ = item["name"].(string)
				callArgs[id], _ = item["arguments"].(string)
			case "function_call_output":
				id, _ := item["call_id"].(string)
				outputCounts[id]++
				outputText[id], _ = item["output"].(string)
			}
		}
		if userText != "Inspect both namespace tools." {
			t.Fatalf("prior user context lost: %q items=%#v", userText, items)
		}
		for _, id := range []string{"call_ns_alpha", "call_ns_beta"} {
			if callCounts[id] != 1 || outputCounts[id] != 1 {
				t.Fatalf("call_id %s must have exactly one call and one output, calls=%#v outputs=%#v items=%#v",
					id, callCounts, outputCounts, items)
			}
		}
		if callNames["call_ns_alpha"] != "lookup" || callNames["call_ns_beta"] != "lookup" {
			t.Fatalf("same-name namespace calls drifted: %#v", callNames)
		}
		if callArgs["call_ns_alpha"] != `{"id":"alpha-1"}` || callArgs["call_ns_beta"] != `{"key":"beta-1"}` {
			t.Fatalf("call arguments crossed or drifted: %#v", callArgs)
		}
		if outputText["call_ns_alpha"] != "ALPHA-RESULT" || outputText["call_ns_beta"] != "BETA-RESULT" {
			t.Fatalf("outputs crossed or drifted: %#v", outputText)
		}
	})

	t.Run("foreign_owner_preserves_native_cursor", func(t *testing.T) {
		clearResponsesSessionCacheForTest()
		const prev = "resp_ctn_foreign_history"
		recordResponsesSessionTranscriptOwned(prev, []model.Message{
			{Role: "user", Content: model.MessageContent{Content: mtStrPtr("Foreign-owned history.")}},
			{Role: "assistant", ToolCalls: []model.ToolCall{
				{ID: "call_foreign", Type: "function", Function: model.FunctionCall{Name: "lookup", Arguments: `{"id":"foreign"}`}},
			}},
		}, nil, 42, 7)

		inputRaw := `[{"type":"function_call_output","call_id":"call_foreign","output":"FOREIGN-RESULT"}]`
		body := `{` +
			`"model":"gpt-5.5",` +
			`"previous_response_id":"` + prev + `",` +
			`"input":` + inputRaw + `,` +
			`"tools":` + ctnNamespaceToolsJSON + `,` +
			`"tool_choice":` + ctnNamespaceToolChoiceJSON + `,` +
			`"metadata":{"trace":"ctn-foreign-continuation"}` +
			`}`
		req := mtTransformResponses(t, body)
		ra := mtNewAttempt(t, req, false)
		ra.apiKeyID = 99
		ra.userID = 8
		ra.prepareCodexRequestShape()

		if req.PreviousResponseID == nil || *req.PreviousResponseID != prev {
			t.Fatalf("foreign-owner cursor must stay untouched, got %#v", req.PreviousResponseID)
		}
		wire := mtWireBody(t, req)
		if wire["previous_response_id"] != prev {
			t.Fatalf("wire previous_response_id drifted: %#v", wire["previous_response_id"])
		}
		ctnAssertRawToolFields(t, wire, inputRaw)
		metadata, _ := wire["metadata"].(map[string]any)
		if metadata["trace"] != "ctn-foreign-continuation" {
			t.Fatalf("wire metadata drifted: %#v", wire["metadata"])
		}
	})
}

func TestCodexResponsesNativeOpaquePreviousResponseIDPreservedWithNamespacedTools(t *testing.T) {
	clearResponsesSessionCacheForTest()
	const prev = "resp_ctn_opaque_unknown"
	inputRaw := `[{"type":"message","role":"developer","content":[{"type":"input_text","text":"Synthetic developer instructions."}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"Continue the opaque thread."}]}]`
	body := `{` +
		`"model":"gpt-5.5",` +
		`"previous_response_id":"` + prev + `",` +
		`"input":` + inputRaw + `,` +
		`"tools":` + ctnNamespaceToolsJSON + `,` +
		`"tool_choice":` + ctnNamespaceToolChoiceJSON + `,` +
		`"metadata":{"trace":"ctn-native-opaque"}` +
		`}`
	req := mtTransformResponses(t, body)
	ra := mtNewAttempt(t, req, true)
	ra.prepareCodexRequestShape()

	if req.PreviousResponseID == nil || *req.PreviousResponseID != prev {
		t.Fatalf("native opaque previous_response_id must be preserved, got %#v", req.PreviousResponseID)
	}
	wire := mtWireBody(t, req)
	if wire["previous_response_id"] != prev {
		t.Fatalf("wire previous_response_id drifted: %#v", wire["previous_response_id"])
	}
	ctnAssertRawToolFields(t, wire, inputRaw)
	metadata, _ := wire["metadata"].(map[string]any)
	if metadata["trace"] != "ctn-native-opaque" {
		t.Fatalf("wire metadata drifted: %#v", wire["metadata"])
	}
}

func TestCodexResponsesSyntheticContinuationPreservesParallelCustomMediaAndNonTargets(t *testing.T) {
	clearResponsesSessionCacheForTest()
	const (
		prev         = "resp_ctn_parallel_media"
		freeform     = "const r = await tools.exec({\"cmd\":\"pwd\"});\ntext(r);\n"
		phase        = "commentary"
		assistantTxt = "running mixed namespace tools"
	)
	recordResponsesSessionTranscriptOwned(prev, []model.Message{
		{Role: "user", Content: model.MessageContent{Content: mtStrPtr("Run parallel and custom tools.")}},
		{
			Role:           "assistant",
			Content:        model.MessageContent{Content: mtStrPtr(assistantTxt)},
			ResponsesPhase: mtStrPtr(phase),
			ToolCalls: []model.ToolCall{
				{ID: "call_par_1", Type: "function", Function: model.FunctionCall{Name: "lookup", Arguments: `{"id":"one"}`}},
				{ID: "call_par_2", Type: "function", Function: model.FunctionCall{Name: "lookup", Arguments: `{"id":"two"}`}},
				{ID: "call_custom_1", Type: model.ToolCallTypeCustom, Function: model.FunctionCall{Name: "exec", Arguments: freeform}},
			},
		},
	}, nil, 42, 7)

	inputRaw := `[` +
		`{"type":"custom_tool_call_output","call_id":"call_custom_1","output":[` +
		`{"type":"input_text","text":"media text"},` +
		`{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo=","detail":"high"},` +
		`{"type":"input_file","filename":"report.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}` +
		`]},` +
		`{"type":"function_call_output","call_id":"call_par_2","output":"PAR-2"},` +
		`{"type":"function_call_output","call_id":"call_par_1","output":"PAR-1"}` +
		`]`
	body := `{` +
		`"model":"gpt-5.5",` +
		`"previous_response_id":"` + prev + `",` +
		`"input":` + inputRaw + `,` +
		`"tools":` + ctnNamespaceToolsJSON + `,` +
		`"tool_choice":` + ctnNamespaceToolChoiceJSON + `,` +
		`"parallel_tool_calls":true,` +
		`"reasoning":{"effort":"high","summary":"detailed"},` +
		`"text":{"verbosity":"medium"},` +
		`"metadata":{"trace":"ctn-parallel-media"},` +
		`"temperature":0.4` +
		`}`
	req := mtTransformResponses(t, body)
	ra := mtNewAttempt(t, req, false)
	ra.apiKeyID = 42
	ra.userID = 7
	ra.prepareCodexRequestShape()

	if req.PreviousResponseID != nil {
		t.Fatalf("same-owner rebuilt history must clear previous_response_id, got %#v", req.PreviousResponseID)
	}
	wire := mtWireBody(t, req)
	if _, ok := wire["previous_response_id"]; ok {
		t.Fatalf("wire must not forward previous_response_id after rebuild: %#v", wire["previous_response_id"])
	}
	if got, want := wire["tools"], ctnDecodeJSON(t, ctnNamespaceToolsJSON); !reflect.DeepEqual(got, want) {
		t.Fatalf("wire tools drifted after rebuild:\n got: %#v\nwant: %#v", got, want)
	}
	if got, want := wire["tool_choice"], ctnDecodeJSON(t, ctnNamespaceToolChoiceJSON); !reflect.DeepEqual(got, want) {
		t.Fatalf("wire tool_choice drifted after rebuild:\n got: %#v\nwant: %#v", got, want)
	}
	if wire["parallel_tool_calls"] != true {
		t.Fatalf("explicit parallel_tool_calls drifted: %#v", wire["parallel_tool_calls"])
	}
	reasoning, _ := wire["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" || reasoning["summary"] != "detailed" {
		t.Fatalf("wire reasoning drifted: %#v", wire["reasoning"])
	}
	text, _ := wire["text"].(map[string]any)
	if text["verbosity"] != "medium" {
		t.Fatalf("wire text drifted: %#v", wire["text"])
	}
	metadata, _ := wire["metadata"].(map[string]any)
	if metadata["trace"] != "ctn-parallel-media" {
		t.Fatalf("wire metadata drifted: %#v", wire["metadata"])
	}
	if wire["temperature"] != 0.4 {
		t.Fatalf("wire temperature drifted: %#v", wire["temperature"])
	}

	items := ctnWireInputItems(t, wire)
	functionCalls := map[string]map[string]any{}
	functionOutputs := map[string]map[string]any{}
	customCalls := map[string]map[string]any{}
	customOutputs := map[string]map[string]any{}
	var assistantMsg string
	var assistantPhase any
	for _, item := range items {
		switch item["type"] {
		case "message":
			if item["role"] == "assistant" {
				assistantMsg = mtFirstTextPart(item["content"])
				assistantPhase = item["phase"]
			}
		case "function_call":
			id, _ := item["call_id"].(string)
			if _, exists := functionCalls[id]; exists {
				t.Fatalf("duplicate function_call for %s: %#v", id, items)
			}
			functionCalls[id] = item
		case "function_call_output":
			id, _ := item["call_id"].(string)
			if _, exists := functionOutputs[id]; exists {
				t.Fatalf("duplicate function_call_output for %s: %#v", id, items)
			}
			functionOutputs[id] = item
		case "custom_tool_call":
			id, _ := item["call_id"].(string)
			if _, exists := customCalls[id]; exists {
				t.Fatalf("duplicate custom_tool_call for %s: %#v", id, items)
			}
			customCalls[id] = item
		case "custom_tool_call_output":
			id, _ := item["call_id"].(string)
			if _, exists := customOutputs[id]; exists {
				t.Fatalf("duplicate custom_tool_call_output for %s: %#v", id, items)
			}
			customOutputs[id] = item
		}
	}
	if assistantPhase != phase || assistantMsg != assistantTxt {
		t.Fatalf("assistant phase/text drifted: phase=%#v text=%q items=%#v", assistantPhase, assistantMsg, items)
	}
	for id, wantArgs := range map[string]string{"call_par_1": `{"id":"one"}`, "call_par_2": `{"id":"two"}`} {
		call := functionCalls[id]
		if call == nil || call["name"] != "lookup" || call["arguments"] != wantArgs {
			t.Fatalf("function_call %s drifted: %#v", id, call)
		}
	}
	if functionCalls["call_custom_1"] != nil {
		t.Fatalf("custom call must not dual-write function_call: %#v", functionCalls["call_custom_1"])
	}
	if functionOutputs["call_par_1"] == nil || functionOutputs["call_par_1"]["output"] != "PAR-1" {
		t.Fatalf("function_call_output call_par_1 drifted: %#v", functionOutputs["call_par_1"])
	}
	if functionOutputs["call_par_2"] == nil || functionOutputs["call_par_2"]["output"] != "PAR-2" {
		t.Fatalf("function_call_output call_par_2 drifted: %#v", functionOutputs["call_par_2"])
	}
	if functionOutputs["call_custom_1"] != nil || customOutputs["call_par_1"] != nil || customOutputs["call_par_2"] != nil {
		t.Fatalf("call_id output types crossed: function=%#v custom=%#v items=%#v", functionOutputs, customOutputs, items)
	}
	customCall := customCalls["call_custom_1"]
	if customCall == nil || customCall["name"] != "exec" || customCall["input"] != freeform {
		t.Fatalf("custom_tool_call drifted: %#v", customCall)
	}
	if _, hasArgs := customCall["arguments"]; hasArgs {
		t.Fatalf("custom_tool_call must not carry arguments: %#v", customCall)
	}
	customOutput := customOutputs["call_custom_1"]
	if customOutput == nil {
		t.Fatalf("missing custom_tool_call_output for call_custom_1: %#v", items)
	}
	wantMedia := ctnDecodeJSON(t, `[`+
		`{"type":"input_text","text":"media text"},`+
		`{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo=","detail":"high"},`+
		`{"type":"input_file","filename":"report.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}`+
		`]`)
	if !reflect.DeepEqual(customOutput["output"], wantMedia) {
		t.Fatalf("custom media output drifted:\n got: %#v\nwant: %#v", customOutput["output"], wantMedia)
	}
}
