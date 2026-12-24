package openai

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The same-protocol Responses conversion chain must forward raw tool declarations
// and an explicit tool_choice untouched: namespaced tools with nested tool arrays,
// duplicate function names in different namespaces, unknown fields, parameters,
// web_search, and a standalone function. Non-target request fields must survive too.
func TestResponsesConversionPreservesNamespacedRawToolsAndExplicitChoice(t *testing.T) {
	toolsRaw := `[` +
		`{"type":"namespace","name":"ns_alpha","tools":[` +
		`{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]},"strict":true,"x-tool-extra":{"rank":1}},` +
		`{"type":"function","name":"other","parameters":{"type":"object"}}` +
		`],"x-namespace-extra":"keep-alpha"},` +
		`{"type":"namespace","name":"ns_beta","tools":[` +
		`{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]},"strict":false,"x-nested-extra":{"rank":2}},` +
		`{"type":"custom","name":"freeform","format":{"type":"grammar","syntax":"lark","definition":"start: /[a-z]+/"}}` +
		`],"x-namespace-extra":["keep-beta"]},` +
		`{"type":"web_search","external_web_access":true,"x-search-extra":"keep-search"},` +
		`{"type":"function","name":"standalone_fn","parameters":{"type":"object","properties":{"query":{"type":"string"}}},"strict":true,"x-fn-extra":17}` +
		`]`
	choiceRaw := `{"type":"function","name":"lookup","namespace":"ns_alpha","x-choice-extra":{"keep":true}}`
	inputRaw := `[{"type":"message","role":"developer","content":[{"type":"input_text","text":"Synthetic developer instructions."}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"Use the declared tools."}]}]`
	body := `{` +
		`"model":"gpt-5.5",` +
		`"instructions":"Synthetic top-level instructions.",` +
		`"input":` + inputRaw + `,` +
		`"tools":` + toolsRaw + `,` +
		`"tool_choice":` + choiceRaw + `,` +
		`"parallel_tool_calls":true,` +
		`"reasoning":{"effort":"high","summary":"detailed","context":"all_turns"},` +
		`"text":{"verbosity":"medium"},` +
		`"metadata":{"trace":"resp-namespace-tools"},` +
		`"temperature":0.2,` +
		`"store":false` +
		`}`

	wire := relayResponsesBody(t, body)
	var got map[string]any
	if err := json.Unmarshal([]byte(wire), &got); err != nil {
		t.Fatalf("decode relayed body: %v raw=%s", err, wire)
	}
	decode := func(raw string) any {
		t.Helper()
		var value any
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			t.Fatalf("decode expected JSON: %v raw=%s", err, raw)
		}
		return value
	}
	if gotTools, wantTools := got["tools"], decode(toolsRaw); !reflect.DeepEqual(gotTools, wantTools) {
		t.Fatalf("relayed tools drifted:\n got: %#v\nwant: %#v", gotTools, wantTools)
	}
	if gotChoice, wantChoice := got["tool_choice"], decode(choiceRaw); !reflect.DeepEqual(gotChoice, wantChoice) {
		t.Fatalf("relayed tool_choice drifted:\n got: %#v\nwant: %#v", gotChoice, wantChoice)
	}
	if gotInput, wantInput := got["input"], decode(inputRaw); !reflect.DeepEqual(gotInput, wantInput) {
		t.Fatalf("relayed input drifted:\n got: %#v\nwant: %#v", gotInput, wantInput)
	}
	if got["instructions"] != "Synthetic top-level instructions." {
		t.Fatalf("relayed instructions drifted: %#v", got["instructions"])
	}
	if got["parallel_tool_calls"] != true {
		t.Fatalf("relayed parallel_tool_calls drifted: %#v", got["parallel_tool_calls"])
	}
	if got["temperature"] != 0.2 {
		t.Fatalf("relayed temperature drifted: %#v", got["temperature"])
	}
	reasoning, _ := got["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" || reasoning["summary"] != "detailed" || reasoning["context"] != "all_turns" {
		t.Fatalf("relayed reasoning drifted: %#v", got["reasoning"])
	}
	text, _ := got["text"].(map[string]any)
	if text["verbosity"] != "medium" {
		t.Fatalf("relayed text drifted: %#v", got["text"])
	}
	metadata, _ := got["metadata"].(map[string]any)
	if metadata["trace"] != "resp-namespace-tools" {
		t.Fatalf("relayed metadata drifted: %#v", got["metadata"])
	}
	if got["store"] != false {
		t.Fatalf("relayed store drifted: %#v", got["store"])
	}
}
