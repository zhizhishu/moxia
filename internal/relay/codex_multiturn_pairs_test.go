package relay

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func mtpWireInputItems(t *testing.T, wire map[string]any) []map[string]any {
	t.Helper()
	rawItems, ok := wire["input"].([]any)
	if !ok {
		t.Fatalf("wire input is not a JSON array: %#v", wire["input"])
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

func mtpAssertExactKeys(t *testing.T, item map[string]any, want ...string) {
	t.Helper()
	if len(item) != len(want) {
		t.Fatalf("item keys drifted: got %#v want %v", item, want)
	}
	for _, key := range want {
		if _, ok := item[key]; !ok {
			t.Fatalf("item missing key %q: %#v", key, item)
		}
	}
}

func mtpItemsByTypeCallID(items []map[string]any, itemType, callID string) []map[string]any {
	var matched []map[string]any
	for _, item := range items {
		if item["type"] == itemType && item["call_id"] == callID {
			matched = append(matched, item)
		}
	}
	return matched
}

func mtpItemsByType(items []map[string]any, itemType string) []map[string]any {
	var matched []map[string]any
	for _, item := range items {
		if item["type"] == itemType {
			matched = append(matched, item)
		}
	}
	return matched
}

func mtpRequireSingle(t *testing.T, items []map[string]any, itemType, callID string) map[string]any {
	t.Helper()
	matched := mtpItemsByTypeCallID(items, itemType, callID)
	if len(matched) != 1 {
		t.Fatalf("expected exactly one %s for call_id %q, got %d in %#v", itemType, callID, len(matched), items)
	}
	return matched[0]
}

// Strict wire regression for a bridged custom tool turn: the actual serialized outbound
// body must carry custom_tool_call + custom_tool_call_output for the same call_id with the
// exact freeform input and output text, preserve assistant phase/output_text, and never
// dual-write an ordinary function_call/function_call_output for the custom call.
func TestCodexMultiturnCustomToolOutputWirePairing(t *testing.T) {
	clearResponsesSessionCacheForTest()
	const (
		prev         = "resp_mt_wire_custom_1"
		callID       = "call_wire_custom"
		freeform     = "const r = await tools.exec({\"cmd\":\"echo hi\"});\ntext(r);\n"
		customOutput = "custom-wire-ok"
	)
	phase := "commentary"
	assistantText := "running custom tool"
	recordResponsesSessionTranscriptOwned(prev, []model.Message{
		{Role: "user", Content: model.MessageContent{Content: mtStrPtr("run custom wire")}},
		{
			Role:           "assistant",
			Content:        model.MessageContent{Content: &assistantText},
			ResponsesPhase: &phase,
			ToolCalls: []model.ToolCall{{
				ID: callID, Type: model.ToolCallTypeCustom,
				Function: model.FunctionCall{Name: "exec", Arguments: freeform},
			}},
		},
	}, []model.Tool{{Type: "function", Function: model.Function{Name: "exec"}}}, 1, 1)

	req := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_mt_wire_custom_1",
		"input":[
			{"type":"custom_tool_call_output","call_id":"call_wire_custom","output":"custom-wire-ok"}
		]
	}`)
	ra := mtNewAttempt(t, req, false)
	ra.prepareCodexRequestShape()
	wire := mtWireBody(t, req)
	items := mtpWireInputItems(t, wire)
	if len(items) != 4 {
		t.Fatalf("expected user + assistant + custom_tool_call + custom_tool_call_output, got %d: %#v", len(items), items)
	}

	sawUser, sawAssistant := false, false
	for _, item := range items {
		switch item["type"] {
		case "message":
			role, _ := item["role"].(string)
			switch role {
			case "user":
				sawUser = true
				if got := mtFirstTextPart(item["content"]); got != "run custom wire" {
					t.Fatalf("wire user text drifted: %q item=%#v", got, item)
				}
			case "assistant":
				sawAssistant = true
				if item["phase"] != "commentary" {
					t.Fatalf("wire assistant phase lost: %#v", item)
				}
				if got := mtFirstTextPart(item["content"]); got != assistantText {
					t.Fatalf("wire assistant text drifted: %q item=%#v", got, item)
				}
			default:
				t.Fatalf("unexpected wire message role %q: %#v", role, item)
			}
		case "custom_tool_call":
			mtpAssertExactKeys(t, item, "type", "call_id", "name", "input")
			if item["call_id"] != callID || item["name"] != "exec" || item["input"] != freeform {
				t.Fatalf("wire custom_tool_call drifted: %#v", item)
			}
			if _, hasArgs := item["arguments"]; hasArgs {
				t.Fatalf("wire custom_tool_call must not carry arguments: %#v", item)
			}
		case "custom_tool_call_output":
			mtpAssertExactKeys(t, item, "type", "call_id", "output")
			if item["call_id"] != callID || item["output"] != customOutput {
				t.Fatalf("wire custom_tool_call_output drifted: %#v", item)
			}
		default:
			t.Fatalf("unexpected wire item type %#v (dual-write or wrong pairing): %#v", item["type"], items)
		}
	}
	if !sawUser || !sawAssistant {
		t.Fatalf("wire context lost user=%v assistant=%v items=%#v", sawUser, sawAssistant, items)
	}
	if len(mtpItemsByType(items, "function_call")) != 0 || len(mtpItemsByType(items, "function_call_output")) != 0 {
		t.Fatalf("custom call must not dual-write function_call/function_call_output: %#v", items)
	}
	if len(mtpItemsByType(items, "custom_tool_call")) != 1 || len(mtpItemsByType(items, "custom_tool_call_output")) != 1 {
		t.Fatalf("custom call/output counts drifted: %#v", items)
	}
}

// Strict wire regression for mixed function + custom calls answered in reverse order:
// each output must pair by its own call_id with the matching wire type, values stay
// exact, freeform and phase survive, and nothing is dual-written.
func TestCodexMultiturnMixedToolOutputsWirePairByCallID(t *testing.T) {
	clearResponsesSessionCacheForTest()
	const (
		prev       = "resp_mt_wire_mixed_1"
		callFn     = "call_wire_fn"
		callCustom = "call_wire_custom"
		fnArgs     = `{"path":"a.go"}`
		freeform   = "const r = await tools.exec({\"cmd\":\"pwd\"});\ntext(r);\n"
	)
	phase := "commentary"
	assistantText := "mixed calls"
	recordResponsesSessionTranscriptOwned(prev, []model.Message{
		{Role: "user", Content: model.MessageContent{Content: mtStrPtr("mixed tools")}},
		{
			Role:           "assistant",
			Content:        model.MessageContent{Content: &assistantText},
			ResponsesPhase: &phase,
			ToolCalls: []model.ToolCall{
				{ID: callFn, Type: "function", Function: model.FunctionCall{Name: "read_file", Arguments: fnArgs}},
				{ID: callCustom, Type: model.ToolCallTypeCustom, Function: model.FunctionCall{Name: "exec", Arguments: freeform}},
			},
		},
	}, []model.Tool{{Type: "function", Function: model.Function{Name: "exec"}}}, 1, 1)

	req := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_mt_wire_mixed_1",
		"input":[
			{"type":"custom_tool_call_output","call_id":"call_wire_custom","output":"CUSTOM-MIX"},
			{"type":"function_call_output","call_id":"call_wire_fn","output":"FUNC-MIX"}
		]
	}`)
	ra := mtNewAttempt(t, req, false)
	ra.prepareCodexRequestShape()
	wire := mtWireBody(t, req)
	items := mtpWireInputItems(t, wire)
	if len(items) != 6 {
		t.Fatalf("expected user + assistant + two calls + two outputs, got %d: %#v", len(items), items)
	}

	fnCall := mtpRequireSingle(t, items, "function_call", callFn)
	mtpAssertExactKeys(t, fnCall, "type", "call_id", "name", "arguments")
	if fnCall["name"] != "read_file" || fnCall["arguments"] != fnArgs {
		t.Fatalf("wire function_call drifted: %#v", fnCall)
	}
	customCall := mtpRequireSingle(t, items, "custom_tool_call", callCustom)
	mtpAssertExactKeys(t, customCall, "type", "call_id", "name", "input")
	if customCall["name"] != "exec" || customCall["input"] != freeform {
		t.Fatalf("wire custom_tool_call drifted: %#v", customCall)
	}
	customOut := mtpRequireSingle(t, items, "custom_tool_call_output", callCustom)
	mtpAssertExactKeys(t, customOut, "type", "call_id", "output")
	if customOut["output"] != "CUSTOM-MIX" {
		t.Fatalf("wire custom_tool_call_output value drifted: %#v", customOut)
	}
	fnOut := mtpRequireSingle(t, items, "function_call_output", callFn)
	mtpAssertExactKeys(t, fnOut, "type", "call_id", "output")
	if fnOut["output"] != "FUNC-MIX" {
		t.Fatalf("wire function_call_output value drifted: %#v", fnOut)
	}

	if len(mtpItemsByType(items, "custom_tool_call")) != 1 || len(mtpItemsByType(items, "function_call")) != 1 ||
		len(mtpItemsByType(items, "custom_tool_call_output")) != 1 || len(mtpItemsByType(items, "function_call_output")) != 1 {
		t.Fatalf("wire call/output type counts drifted (dual-write?): %#v", items)
	}
	if got := mtpItemsByTypeCallID(items, "function_call_output", callCustom); len(got) != 0 {
		t.Fatalf("custom call_id must not be answered by function_call_output: %#v", got)
	}
	if got := mtpItemsByTypeCallID(items, "custom_tool_call_output", callFn); len(got) != 0 {
		t.Fatalf("function call_id must not be answered by custom_tool_call_output: %#v", got)
	}

	var outputTypes []string
	var assistantPhase any
	var assistantMsg string
	for _, item := range items {
		switch item["type"] {
		case "custom_tool_call_output", "function_call_output":
			outputTypes = append(outputTypes, item["type"].(string))
		case "message":
			if item["role"] == "assistant" {
				assistantPhase = item["phase"]
				assistantMsg = mtFirstTextPart(item["content"])
			}
		}
	}
	if len(outputTypes) != 2 || outputTypes[0] != "custom_tool_call_output" || outputTypes[1] != "function_call_output" {
		t.Fatalf("reverse-order outputs must keep input order with paired types, got %#v items=%#v", outputTypes, items)
	}
	if assistantPhase != "commentary" || assistantMsg != assistantText {
		t.Fatalf("wire assistant phase/text drifted: phase=%#v text=%q items=%#v", assistantPhase, assistantMsg, items)
	}
}

// A completed custom call_id must not pollute later outputs: a later call reusing the id
// gets its own type, and a later output with no new call falls back to ordinary
// function_call_output rather than inheriting the consumed custom type.
func TestCodexMultiturnCompletedCallIDDoesNotPolluteLaterOutput(t *testing.T) {
	t.Run("reused_id_new_call_type", func(t *testing.T) {
		clearResponsesSessionCacheForTest()
		const (
			prev     = "resp_mt_wire_reuse_1"
			callID   = "call_reuse"
			freeform = "first freeform\n"
			fnArgs   = `{"path":"later.go"}`
		)
		recordResponsesSessionTranscriptOwned(prev, []model.Message{
			{Role: "user", Content: model.MessageContent{Content: mtStrPtr("reuse id")}},
			{Role: "assistant", ToolCalls: []model.ToolCall{{
				ID: callID, Type: model.ToolCallTypeCustom,
				Function: model.FunctionCall{Name: "exec", Arguments: freeform},
			}}},
			{Role: "tool", ToolCallID: mtStrPtr(callID), Content: model.MessageContent{Content: mtStrPtr("first-custom-out")}},
			{Role: "assistant", ToolCalls: []model.ToolCall{{
				ID: callID, Type: "function",
				Function: model.FunctionCall{Name: "read_file", Arguments: fnArgs},
			}}},
		}, []model.Tool{{Type: "function", Function: model.Function{Name: "read_file"}}}, 1, 1)

		req := mtTransformResponses(t, `{
			"model":"gpt-5.6-sol",
			"previous_response_id":"resp_mt_wire_reuse_1",
			"input":[
				{"type":"function_call_output","call_id":"call_reuse","output":"second-func-out"}
			]
		}`)
		ra := mtNewAttempt(t, req, false)
		ra.prepareCodexRequestShape()
		items := mtpWireInputItems(t, mtWireBody(t, req))
		if len(items) != 5 {
			t.Fatalf("expected user + custom call/output + function call/output, got %d: %#v", len(items), items)
		}
		customCall := mtpRequireSingle(t, items, "custom_tool_call", callID)
		if customCall["input"] != freeform {
			t.Fatalf("custom call freeform drifted: %#v", customCall)
		}
		customOut := mtpRequireSingle(t, items, "custom_tool_call_output", callID)
		if customOut["output"] != "first-custom-out" {
			t.Fatalf("first custom output drifted: %#v", customOut)
		}
		fnCall := mtpRequireSingle(t, items, "function_call", callID)
		if fnCall["arguments"] != fnArgs {
			t.Fatalf("later function call drifted: %#v", fnCall)
		}
		fnOut := mtpRequireSingle(t, items, "function_call_output", callID)
		if fnOut["output"] != "second-func-out" {
			t.Fatalf("later function output drifted: %#v", fnOut)
		}
		if len(mtpItemsByType(items, "custom_tool_call_output")) != 1 || len(mtpItemsByType(items, "function_call_output")) != 1 {
			t.Fatalf("completed/reused call_id outputs cross-contaminated: %#v", items)
		}
	})

	t.Run("completed_id_later_output_defaults_to_function", func(t *testing.T) {
		clearResponsesSessionCacheForTest()
		const (
			prev     = "resp_mt_wire_stale_1"
			callID   = "call_stale"
			freeform = "stale freeform\n"
		)
		recordResponsesSessionTranscriptOwned(prev, []model.Message{
			{Role: "user", Content: model.MessageContent{Content: mtStrPtr("stale id")}},
			{Role: "assistant", ToolCalls: []model.ToolCall{{
				ID: callID, Type: model.ToolCallTypeCustom,
				Function: model.FunctionCall{Name: "exec", Arguments: freeform},
			}}},
			{Role: "tool", ToolCallID: mtStrPtr(callID), Content: model.MessageContent{Content: mtStrPtr("first-custom-out")}},
		}, []model.Tool{{Type: "function", Function: model.Function{Name: "exec"}}}, 1, 1)

		req := mtTransformResponses(t, `{
			"model":"gpt-5.6-sol",
			"previous_response_id":"resp_mt_wire_stale_1",
			"input":[
				{"type":"function_call_output","call_id":"call_stale","output":"later-output-no-new-call"}
			]
		}`)
		ra := mtNewAttempt(t, req, false)
		ra.prepareCodexRequestShape()
		items := mtpWireInputItems(t, mtWireBody(t, req))
		if len(items) != 4 {
			t.Fatalf("expected user + custom call/output + later output, got %d: %#v", len(items), items)
		}
		customOut := mtpRequireSingle(t, items, "custom_tool_call_output", callID)
		if customOut["output"] != "first-custom-out" {
			t.Fatalf("completed custom output drifted: %#v", customOut)
		}
		fnOut := mtpRequireSingle(t, items, "function_call_output", callID)
		if fnOut["output"] != "later-output-no-new-call" {
			t.Fatalf("later output drifted: %#v", fnOut)
		}
		if len(mtpItemsByType(items, "custom_tool_call_output")) != 1 || len(mtpItemsByType(items, "function_call_output")) != 1 {
			t.Fatalf("completed custom call_id polluted a later output: %#v", items)
		}
	})
}

// Strict wire regression for a custom tool result carrying text + image + file media:
// the paired custom_tool_call_output must keep its type and every media value on the
// real serialized body, with no dual-written function_call_output.
func TestCodexMultiturnCustomToolMediaWirePairing(t *testing.T) {
	clearResponsesSessionCacheForTest()
	const (
		prev        = "resp_mt_wire_media_1"
		callID      = "call_wire_media"
		freeform    = "capture();\n"
		imageURL    = "data:image/png;base64,iVBORw0KGgo="
		fileData    = "data:application/pdf;base64,JVBERi0xLjQK"
		mediaText   = "custom media text"
		mediaName   = "report.pdf"
		mediaDetail = "high"
	)
	recordResponsesSessionTranscriptOwned(prev, []model.Message{
		{Role: "user", Content: model.MessageContent{Content: mtStrPtr("inspect custom media")}},
		{Role: "assistant", ToolCalls: []model.ToolCall{{
			ID: callID, Type: model.ToolCallTypeCustom,
			Function: model.FunctionCall{Name: "capture", Arguments: freeform},
		}}},
	}, []model.Tool{{Type: "function", Function: model.Function{Name: "capture"}}}, 1, 1)

	req := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_mt_wire_media_1",
		"input":[
			{"type":"custom_tool_call_output","call_id":"call_wire_media","output":[
				{"type":"input_text","text":"custom media text"},
				{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo=","detail":"high"},
				{"type":"input_file","filename":"report.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}
			]}
		]
	}`)
	ra := mtNewAttempt(t, req, false)
	ra.prepareCodexRequestShape()
	items := mtpWireInputItems(t, mtWireBody(t, req))
	if len(items) != 3 {
		t.Fatalf("expected user + custom_tool_call + custom_tool_call_output, got %d: %#v", len(items), items)
	}
	customCall := mtpRequireSingle(t, items, "custom_tool_call", callID)
	if customCall["input"] != freeform || customCall["name"] != "capture" {
		t.Fatalf("custom call freeform drifted: %#v", customCall)
	}
	outItem := mtpRequireSingle(t, items, "custom_tool_call_output", callID)
	mtpAssertExactKeys(t, outItem, "type", "call_id", "output")
	parts, ok := outItem["output"].([]any)
	if !ok || len(parts) != 3 {
		t.Fatalf("custom media output must be a 3-part array, got %#v", outItem["output"])
	}
	textPart, _ := parts[0].(map[string]any)
	mtpAssertExactKeys(t, textPart, "type", "text")
	if textPart["type"] != "input_text" || textPart["text"] != mediaText {
		t.Fatalf("custom media text part drifted: %#v", textPart)
	}
	imagePart, _ := parts[1].(map[string]any)
	mtpAssertExactKeys(t, imagePart, "type", "image_url", "detail")
	if imagePart["type"] != "input_image" || imagePart["image_url"] != imageURL || imagePart["detail"] != mediaDetail {
		t.Fatalf("custom media image part drifted: %#v", imagePart)
	}
	filePart, _ := parts[2].(map[string]any)
	mtpAssertExactKeys(t, filePart, "type", "filename", "file_data")
	if filePart["type"] != "input_file" || filePart["filename"] != mediaName || filePart["file_data"] != fileData {
		t.Fatalf("custom media file part drifted: %#v", filePart)
	}
	if len(mtpItemsByType(items, "function_call_output")) != 0 || len(mtpItemsByType(items, "custom_tool_call_output")) != 1 {
		t.Fatalf("custom media output dual-written or missing: %#v", items)
	}
}

// Native codex-shaped raw input must still be forwarded byte-for-byte: custom call/output
// types, call_id, freeform input, media values, phase and ordinary pairs stay untouched.
func TestCodexMultiturnNativeCustomToolWirePassthrough(t *testing.T) {
	clearResponsesSessionCacheForTest()
	rawInput := `[{"type":"message","role":"developer","content":[{"type":"input_text","text":"You are a coding agent."}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"native turn"}]},` +
		`{"type":"message","role":"assistant","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"checking native"}]},` +
		`{"type":"custom_tool_call","call_id":"call_native_c","name":"exec","input":"print(1)\n"},` +
		`{"type":"custom_tool_call_output","call_id":"call_native_c","output":[{"type":"input_text","text":"native custom text"},{"type":"input_image","image_url":"data:image/webp;base64,UklGRi1XRUI="}]},` +
		`{"type":"function_call","call_id":"call_native_f","name":"read_file","arguments":"{\"path\":\"x.go\"}"},` +
		`{"type":"function_call_output","call_id":"call_native_f","output":"native func text"}]`
	req := mtTransformResponses(t, `{
		"model":"gpt-5.6-sol",
		"previous_response_id":"resp_mt_native_wire_prev",
		"input":`+rawInput+`
	}`)
	ra := mtNewAttempt(t, req, true)
	ra.prepareCodexRequestShape()
	if string(req.ResponsesInputRaw) != rawInput {
		t.Fatalf("native raw input must be forwarded byte-for-byte:\n got: %s\nwant: %s", string(req.ResponsesInputRaw), rawInput)
	}
	items := mtpWireInputItems(t, mtWireBody(t, req))
	if len(items) != 7 {
		t.Fatalf("native wire input item count drifted: %#v", items)
	}
	customCall := mtpRequireSingle(t, items, "custom_tool_call", "call_native_c")
	if customCall["name"] != "exec" || customCall["input"] != "print(1)\n" {
		t.Fatalf("native custom_tool_call drifted: %#v", customCall)
	}
	customOut := mtpRequireSingle(t, items, "custom_tool_call_output", "call_native_c")
	parts, ok := customOut["output"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("native custom media output drifted: %#v", customOut)
	}
	textPart, _ := parts[0].(map[string]any)
	if textPart["type"] != "input_text" || textPart["text"] != "native custom text" {
		t.Fatalf("native custom text drifted: %#v", textPart)
	}
	imagePart, _ := parts[1].(map[string]any)
	if imagePart["type"] != "input_image" || imagePart["image_url"] != "data:image/webp;base64,UklGRi1XRUI=" {
		t.Fatalf("native custom image drifted: %#v", imagePart)
	}
	fnOut := mtpRequireSingle(t, items, "function_call_output", "call_native_f")
	if fnOut["output"] != "native func text" {
		t.Fatalf("native function output drifted: %#v", fnOut)
	}
	sawPhase := false
	for _, item := range items {
		if item["type"] == "message" && item["role"] == "assistant" {
			if item["phase"] != "commentary" || mtFirstTextPart(item["content"]) != "checking native" {
				t.Fatalf("native assistant phase/text drifted: %#v", item)
			}
			sawPhase = true
		}
	}
	if !sawPhase {
		t.Fatalf("native assistant phase item lost: %#v", items)
	}
	if len(mtpItemsByType(items, "custom_tool_call")) != 1 || len(mtpItemsByType(items, "custom_tool_call_output")) != 1 ||
		len(mtpItemsByType(items, "function_call")) != 1 || len(mtpItemsByType(items, "function_call_output")) != 1 {
		t.Fatalf("native wire item types drifted or dual-written: %#v", items)
	}
}
