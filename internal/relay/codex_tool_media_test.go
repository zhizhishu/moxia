package relay

import (
	"context"
	"encoding/json"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	geminiInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/gemini"
	openaiInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// C-P0-2: function_call_output.output keeps the old bare-string shape for a pure text
// tool result (single string content and an all-text block array alike), so a
// non-media tool result cannot drift on the wire.
func TestCodexToolOutputTextStaysPlainString(t *testing.T) {
	callID := "call_1"

	text := "tool result text"
	single := codexToolOutputWireForTest(t, codexToolOutputItem(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content:    model.MessageContent{Content: &text},
	}))
	if single["type"] != "function_call_output" || single["call_id"] != callID {
		t.Fatalf("unexpected function_call_output item: %#v", single)
	}
	if output, ok := single["output"].(string); !ok || output != text {
		t.Fatalf("pure text tool result must keep a bare string output, got %#v", single["output"])
	}

	first, second := "line one", "line two"
	blocks := codexToolOutputWireForTest(t, codexToolOutputItem(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "text", Text: &first},
			{Type: "text", Text: &second},
		}},
	}))
	if output, ok := blocks["output"].(string); !ok || output != "line one\nline two" {
		t.Fatalf("an all-text block array must stay a flattened string, got %#v", blocks["output"])
	}
}

// C-P0-2: an image a tool returned (Anthropic tool_result image block, MCP result part,
// replayed input_image) is delivered as an input_image part inside the output array
// instead of being flattened away.
func TestCodexToolOutputCarriesImagePart(t *testing.T) {
	callID := "call_img"
	text := "here is the chart"
	imageURL := "data:image/png;base64,iVBORw0KGgo="
	detail := "high"
	item := codexToolOutputWireForTest(t, codexToolOutputItem(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "text", Text: &text},
			{Type: "image_url", ImageURL: &model.ImageURL{URL: imageURL, Detail: &detail}},
		}},
	}))

	parts := codexOutputPartsForTest(t, item["output"])
	if len(parts) != 2 {
		t.Fatalf("expected input_text + input_image, got %#v", parts)
	}
	if parts[0]["type"] != "input_text" || parts[0]["text"] != text {
		t.Fatalf("unexpected text part: %#v", parts[0])
	}
	if parts[1]["type"] != "input_image" || parts[1]["image_url"] != imageURL || parts[1]["detail"] != detail {
		t.Fatalf("unexpected image part: %#v", parts[1])
	}
}

// C-P0-2: a document a tool returned becomes an input_file part, keeping the base64
// data URL (whose media type is the original document MIME) and the filename.
func TestCodexToolOutputCarriesFilePart(t *testing.T) {
	callID := "call_file"
	fileData := "data:application/pdf;base64,JVBERi0xLjQK"
	item := codexToolOutputWireForTest(t, codexToolOutputItem(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "file", File: &model.File{Filename: "report.pdf", FileData: fileData, MediaType: "application/pdf"}},
		}},
	}))

	parts := codexOutputPartsForTest(t, item["output"])
	if len(parts) != 1 {
		t.Fatalf("expected exactly one input_file part, got %#v", parts)
	}
	part := parts[0]
	if part["type"] != "input_file" || part["file_data"] != fileData || part["filename"] != "report.pdf" {
		t.Fatalf("unexpected input_file part: %#v", part)
	}
	if len(part) != 3 {
		t.Fatalf("input_file part must carry only type/file_data/filename, got %#v", part)
	}

	// A remote document reference and a provider file id each survive independently.
	reference := codexToolOutputWireForTest(t, codexToolOutputItem(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "file", File: &model.File{
				FileURL: "https://files.example.com/report.pdf",
				FileID:  "file_abc123",
			}},
		}},
	}))
	referenceParts := codexOutputPartsForTest(t, reference["output"])
	if len(referenceParts) != 1 {
		t.Fatalf("expected one input_file part, got %#v", referenceParts)
	}
	if referenceParts[0]["file_url"] != "https://files.example.com/report.pdf" || referenceParts[0]["file_id"] != "file_abc123" {
		t.Fatalf("unexpected input_file reference part: %#v", referenceParts[0])
	}
}

// Boundary: media parts the upstream could not resolve must not flip the output to an
// array — a filename-only document and whitespace-only references are not addressable
// (the shared converter drops them), and audio has no Responses output part type.
func TestCodexToolOutputUnusableMediaKeepsStringShape(t *testing.T) {
	callID := "call_boundary"
	cases := []struct {
		name  string
		parts []model.MessageContentPart
	}{
		{"whitespace-only image url", []model.MessageContentPart{
			{Type: "image_url", ImageURL: &model.ImageURL{URL: "   "}},
		}},
		{"filename-only file", []model.MessageContentPart{
			{Type: "file", File: &model.File{Filename: "report.pdf", MediaType: "application/pdf"}},
		}},
		{"whitespace-only file references", []model.MessageContentPart{
			{Type: "file", File: &model.File{FileData: " ", FileURL: "\t", FileID: "  "}},
		}},
		{"audio only", []model.MessageContentPart{
			{Type: "input_audio", Audio: &model.Audio{Format: "wav", Data: "UklGRg=="}},
		}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			item := codexToolOutputWireForTest(t, codexToolOutputItem(model.Message{
				Role:       "tool",
				ToolCallID: &callID,
				Content:    model.MessageContent{MultipleContent: testCase.parts},
			}))
			if output, ok := item["output"].(string); !ok || output != "" {
				t.Fatalf("unusable media parts must keep the legacy string output, got %#v", item["output"])
			}
		})
	}

	if codexToolOutputItem(model.Message{Role: "tool", ToolCallID: nil}) != nil {
		t.Fatalf("a tool message without a call_id can never be paired and must stay dropped")
	}
}

// C-P0-2 end to end on a GENUINE Anthropic tool_result: the media blocks the claude-cli
// sends back (text + image + PDF document) must survive the codex shape synthesis as a
// function_call_output array, not as text only.
func TestCodexToolResultMediaFromAnthropicToolResultSurvivesCodexShape(t *testing.T) {
	const (
		callID   = "toolu_1"
		imageURL = "data:image/png;base64,iVBORw0KGgo="
		pdfURL   = "data:application/pdf;base64,JVBERi0xLjQK"
	)
	internal, err := (&anthropic.MessagesInbound{}).TransformRequest(context.Background(), []byte(`{
		"model":"claude-sonnet-4-5",
		"max_tokens":256,
		"messages":[
			{"role":"user","content":"summarize the attached report"},
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"read_file","input":{"path":"report.pdf"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[
				{"type":"text","text":"here is the chart"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}},
				{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0xLjQK"}}
			]}]}
		]
	}`))
	if err != nil {
		t.Fatalf("anthropic TransformRequest returned error: %v", err)
	}

	ra := &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:     inbound.InboundTypeAnthropic,
			internalRequest: internal,
		},
		channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse},
	}
	ra.prepareCodexRequestShape()

	output := codexFunctionCallOutputForTest(t, internal.ResponsesInputRaw, callID)["output"]
	parts := codexOutputPartsForTest(t, output)
	if len(parts) != 3 {
		t.Fatalf("expected input_text + input_image + input_file for the tool result, got %#v", parts)
	}
	if parts[0]["type"] != "input_text" || parts[0]["text"] != "here is the chart" {
		t.Fatalf("unexpected text part: %#v", parts[0])
	}
	if parts[1]["type"] != "input_image" || parts[1]["image_url"] != imageURL {
		t.Fatalf("unexpected image part: %#v", parts[1])
	}
	if parts[2]["type"] != "input_file" || parts[2]["file_data"] != pdfURL {
		t.Fatalf("unexpected document part: %#v", parts[2])
	}
	// The assistant's tool_use must still be paired with its output on the same call_id.
	var pairedCall bool
	for _, item := range codexInputItemsForTest(t, internal.ResponsesInputRaw) {
		if item["type"] == "function_call" && item["call_id"] == callID && item["name"] == "read_file" {
			pairedCall = true
		}
	}
	if !pairedCall {
		t.Fatalf("expected the paired function_call for %s, got %s", callID, string(internal.ResponsesInputRaw))
	}
}

// C-P0-2 end to end on a GENUINE Responses tool result: an incoming
// function_call_output whose output is already an input_* part array is parsed into
// internal media parts and, once the transcript bridge drops the client's raw input,
// resynthesized back into an output array instead of being flattened to text.
func TestCodexToolResultMediaFromResponsesToolOutputArraySurvivesResynthesis(t *testing.T) {
	const (
		callID   = "call_2"
		imageURL = "data:image/png;base64,iVBORw0KGgo="
		fileData = "data:application/pdf;base64,JVBERi0xLjQK"
	)
	internal, err := (&openaiInbound.ResponseInbound{}).TransformRequest(context.Background(), []byte(`{
		"model":"gpt-5.5",
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"inspect the attachment"}]},
			{"type":"function_call","call_id":"call_2","name":"read_attachment","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_2","output":[
				{"type":"input_text","text":"attachment metadata"},
				{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="},
				{"type":"input_file","filename":"report.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}
			]}
		]
	}`))
	if err != nil {
		t.Fatalf("responses TransformRequest returned error: %v", err)
	}
	// A bridged/rebuilt turn discards the client's raw input and re-synthesizes it from
	// Messages (applyPlainResponsesCodexHistoryForPreviousResponseID does exactly this).
	internal.ResponsesInputRaw = nil

	ra := &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: internal,
		},
		channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse},
	}
	ra.prepareCodexRequestShape()

	output := codexFunctionCallOutputForTest(t, internal.ResponsesInputRaw, callID)["output"]
	parts := codexOutputPartsForTest(t, output)
	if len(parts) != 3 {
		t.Fatalf("expected the three result parts to survive resynthesis, got %#v", parts)
	}
	if parts[0]["type"] != "input_text" || parts[0]["text"] != "attachment metadata" {
		t.Fatalf("unexpected text part: %#v", parts[0])
	}
	if parts[1]["type"] != "input_image" || parts[1]["image_url"] != imageURL {
		t.Fatalf("unexpected image part: %#v", parts[1])
	}
	if parts[2]["type"] != "input_file" || parts[2]["file_data"] != fileData || parts[2]["filename"] != "report.pdf" {
		t.Fatalf("unexpected file part: %#v", parts[2])
	}
}

// C-P0-2 end to end on a GENUINE codex/MCP increment: mcp_tool_call_output carries the
// same media array, and its mcp_tool_call must still be re-emitted as the paired call —
// an orphaned output is rejected by a store=false upstream.
func TestCodexMcpToolCallOutputMediaSurvivesResynthesis(t *testing.T) {
	const (
		callID   = "mcp_9"
		imageURL = "data:image/webp;base64,UklGRi1XRUI="
		fileData = "data:application/pdf;base64,JVBERi0xLjQK"
	)
	internal, err := (&openaiInbound.ResponseInbound{}).TransformRequest(context.Background(), []byte(`{
		"model":"gpt-5.5",
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"read the attachment"}]},
			{"type":"mcp_tool_call","call_id":"mcp_9","name":"read_attachment","arguments":"{}"},
			{"type":"mcp_tool_call_output","call_id":"mcp_9","output":[
				{"type":"input_text","text":"mcp metadata"},
				{"type":"input_image","image_url":"data:image/webp;base64,UklGRi1XRUI="},
				{"type":"input_file","filename":"report.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}
			]}
		]
	}`))
	if err != nil {
		t.Fatalf("responses TransformRequest returned error: %v", err)
	}
	internal.ResponsesInputRaw = nil

	ra := &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: internal,
		},
		channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse},
	}
	ra.prepareCodexRequestShape()

	parts := codexOutputPartsForTest(t, codexFunctionCallOutputForTest(t, internal.ResponsesInputRaw, callID)["output"])
	if len(parts) != 3 || parts[0]["text"] != "mcp metadata" ||
		parts[1]["image_url"] != imageURL || parts[2]["file_data"] != fileData {
		t.Fatalf("expected the MCP result media array to survive resynthesis, got %#v", parts)
	}
	var pairedCall bool
	for _, item := range codexInputItemsForTest(t, internal.ResponsesInputRaw) {
		if item["call_id"] == callID && item["name"] == "read_attachment" {
			pairedCall = true
		}
	}
	if !pairedCall {
		t.Fatalf("expected the paired call for %s, got %s", callID, string(internal.ResponsesInputRaw))
	}
}

// A native Responses tool turn whose media already lives in an output array must be
// forwarded byte-for-byte: resynthesis would rewrite the client's input and lose the
// prompt-cache prefix.
func TestCodexRawResponsesToolMediaArraysForwardedByteForByte(t *testing.T) {
	rawInput := `[{"type":"message","role":"user","content":[{"type":"input_text","text":"inspect"}]},` +
		`{"type":"mcp_tool_call","call_id":"mcp_1","name":"read","arguments":"{}"},` +
		`{"type":"mcp_tool_call_output","call_id":"mcp_1","output":[{"type":"input_text","text":"mcp result"},` +
		`{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="},` +
		`{"type":"input_file","filename":"report.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}]},` +
		`{"type":"function_call","call_id":"call_3","name":"shell_command","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_3","output":[{"type":"input_image","image_url":"data:image/webp;base64,UklGRi1XRUI="}]}]`
	internal, err := (&openaiInbound.ResponseInbound{}).TransformRequest(
		context.Background(), []byte(`{"model":"gpt-5.5","input":`+rawInput+`}`))
	if err != nil {
		t.Fatalf("responses TransformRequest returned error: %v", err)
	}

	ra := &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: internal,
		},
		channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse},
	}
	ra.prepareCodexRequestShape()

	if got := string(internal.ResponsesInputRaw); got != rawInput {
		t.Fatalf("native Responses media array must be forwarded unchanged:\n got: %s\nwant: %s", got, rawInput)
	}
}

// C-P0-3 x C-P0-2: a Gemini user turn with an inlineData PDF now carries an internal
// "file" part, which must reach the synthesized codex input as an input_file instead of
// being dropped by the user-message synthesizer.
func TestGeminiUserPDFSurvivesCodexUserInputSynthesis(t *testing.T) {
	const pdfURL = "data:application/pdf;base64,JVBERi0xLjQK"
	internal, err := (&geminiInbound.GenerateContentInbound{}).TransformRequest(
		geminiInbound.WithRequestOptions(context.Background(), "gemini-2.5-flash", false),
		[]byte(`{"contents":[{"role":"user","parts":[{"text":"summarize this"},`+
			`{"inlineData":{"mimeType":"application/pdf","data":"JVBERi0xLjQK"}}]}]}`))
	if err != nil {
		t.Fatalf("gemini TransformRequest returned error: %v", err)
	}

	ra := &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:     inbound.InboundTypeGemini,
			internalRequest: internal,
		},
		channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse},
	}
	ra.prepareCodexRequestShape()

	parts := codexUserMessageContentForTest(t, internal.ResponsesInputRaw)
	if len(parts) != 2 {
		t.Fatalf("expected input_text + input_file on the user turn, got %#v", parts)
	}
	if parts[0]["type"] != "input_text" || parts[0]["text"] != "summarize this" {
		t.Fatalf("unexpected text part: %#v", parts[0])
	}
	if parts[1]["type"] != "input_file" || parts[1]["file_data"] != pdfURL {
		t.Fatalf("the Gemini inlineData PDF must reach the codex input as input_file, got %#v", parts[1])
	}
}

// codexToolOutputWireForTest marshals one synthesized item and decodes it back, so every
// assertion above checks the shape that actually reaches the upstream.
func codexToolOutputWireForTest(t *testing.T, item map[string]any) map[string]any {
	t.Helper()
	if item == nil {
		t.Fatalf("expected a synthesized item, got nil")
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("synthesized item is not JSON marshallable: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("synthesized item is not valid JSON: %v (raw: %s)", err, string(raw))
	}
	return decoded
}

func codexInputItemsForTest(t *testing.T, raw json.RawMessage) []map[string]any {
	t.Helper()
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("responses input is not a JSON item array: %v (raw: %s)", err, string(raw))
	}
	return items
}

func codexFunctionCallOutputForTest(t *testing.T, raw json.RawMessage, callID string) map[string]any {
	t.Helper()
	for _, item := range codexInputItemsForTest(t, raw) {
		if item["type"] == "function_call_output" && item["call_id"] == callID {
			return item
		}
	}
	t.Fatalf("no function_call_output for call_id %q in %s", callID, string(raw))
	return nil
}

func codexUserMessageContentForTest(t *testing.T, raw json.RawMessage) []map[string]any {
	t.Helper()
	for _, item := range codexInputItemsForTest(t, raw) {
		if item["type"] != "message" || item["role"] != "user" {
			continue
		}
		return codexOutputPartsForTest(t, item["content"])
	}
	t.Fatalf("no user message item in %s", string(raw))
	return nil
}

func codexOutputPartsForTest(t *testing.T, content any) []map[string]any {
	t.Helper()
	rawParts, ok := content.([]any)
	if !ok {
		t.Fatalf("expected a Responses content part array, got %#v", content)
	}
	parts := make([]map[string]any, 0, len(rawParts))
	for _, rawPart := range rawParts {
		part, ok := rawPart.(map[string]any)
		if !ok {
			t.Fatalf("expected an object part, got %#v", rawPart)
		}
		parts = append(parts, part)
	}
	return parts
}
