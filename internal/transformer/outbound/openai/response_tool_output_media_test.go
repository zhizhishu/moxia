package openai

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// decodeFunctionCallOutput marshals one converted tool item and returns the raw
// `output` member so a test can tell a plain string apart from a content array —
// the exact shape distinction the Responses API (and C-P0-2) cares about.
func decodeFunctionCallOutput(t *testing.T, item ResponsesItem) (string, string, json.RawMessage) {
	t.Helper()
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal function_call_output: %v", err)
	}
	var decoded struct {
		Type   string          `json:"type"`
		CallID string          `json:"call_id"`
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode function_call_output %s: %v", string(body), err)
	}
	return decoded.Type, decoded.CallID, decoded.Output
}

// C-P0-2: a tool result that carries an image must reach the upstream as
// function_call_output.output[] holding input_text + input_image. The previous
// text-only loop silently dropped the image, so the upstream never saw what the
// tool returned.
func TestConvertToolMessageToResponsesPreservesImageOutput(t *testing.T) {
	callID := "call_img"
	text := "screenshot of the failing page"
	detail := "high"
	imageURL := "data:image/png;base64,iVBORw0KGgo="

	item := convertToolMessageToResponses(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "text", Text: &text},
			{Type: "image_url", ImageURL: &model.ImageURL{URL: imageURL, Detail: &detail}},
		}},
	})

	if item.Type != "function_call_output" {
		t.Fatalf("item type = %q, want function_call_output", item.Type)
	}
	if item.CallID != callID {
		t.Fatalf("call_id = %q, want %q", item.CallID, callID)
	}
	if item.Output == nil {
		t.Fatal("output must be set")
	}
	if item.Output.Text != nil {
		t.Fatalf("a media tool result must use the output array, got text output %q", *item.Output.Text)
	}
	if len(item.Output.Items) != 2 {
		t.Fatalf("output items = %d, want 2 (text + image)", len(item.Output.Items))
	}
	textPart := item.Output.Items[0]
	if textPart.Type != "input_text" || textPart.Text == nil || *textPart.Text != text {
		t.Fatalf("first output part = %#v, want input_text %q", textPart, text)
	}
	imagePart := item.Output.Items[1]
	if imagePart.Type != "input_image" {
		t.Fatalf("second output part type = %q, want input_image", imagePart.Type)
	}
	if imagePart.ImageURL == nil || *imagePart.ImageURL != imageURL {
		t.Fatalf("input_image.image_url = %#v, want %q", imagePart.ImageURL, imageURL)
	}
	if imagePart.Detail == nil || *imagePart.Detail != detail {
		t.Fatalf("input_image.detail = %#v, want %q", imagePart.Detail, detail)
	}

	wireType, wireCallID, wireOutput := decodeFunctionCallOutput(t, item)
	if wireType != "function_call_output" || wireCallID != callID {
		t.Fatalf("wire item = %q/%q, want function_call_output/%q", wireType, wireCallID, callID)
	}
	if len(wireOutput) == 0 || wireOutput[0] != '[' {
		t.Fatalf("output must serialize as an array, got %s", string(wireOutput))
	}
	var wireParts []map[string]any
	if err := json.Unmarshal(wireOutput, &wireParts); err != nil {
		t.Fatalf("decode output array %s: %v", string(wireOutput), err)
	}
	if len(wireParts) != 2 {
		t.Fatalf("wire output parts = %d, want 2", len(wireParts))
	}
	if wireParts[0]["type"] != "input_text" || wireParts[0]["text"] != text {
		t.Fatalf("wire text part = %#v", wireParts[0])
	}
	if wireParts[1]["type"] != "input_image" || wireParts[1]["image_url"] != imageURL || wireParts[1]["detail"] != detail {
		t.Fatalf("wire image part = %#v", wireParts[1])
	}
}

// C-P0-2: a tool result carrying a document must keep it as an input_file part
// (base64 data, filename and provider file id all survive).
func TestConvertToolMessageToResponsesPreservesFileOutput(t *testing.T) {
	callID := "call_file"
	text := "parsed document"
	file := &model.File{
		Filename: "report.pdf",
		FileData: "data:application/pdf;base64,JVBERi0xLjQK",
		FileURL:  "https://files.example.com/report.pdf",
		FileID:   "file_abc123",
	}

	item := convertToolMessageToResponses(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "text", Text: &text},
			{Type: "file", File: file},
		}},
	})

	if item.Output == nil || item.Output.Text != nil {
		t.Fatalf("file tool result must use the output array, got %#v", item.Output)
	}
	if len(item.Output.Items) != 2 {
		t.Fatalf("output items = %d, want 2 (text + file)", len(item.Output.Items))
	}
	filePart := item.Output.Items[1]
	if filePart.Type != "input_file" {
		t.Fatalf("second output part type = %q, want input_file", filePart.Type)
	}
	if filePart.Filename == nil || *filePart.Filename != file.Filename {
		t.Fatalf("input_file.filename = %#v, want %q", filePart.Filename, file.Filename)
	}
	if filePart.FileData == nil || *filePart.FileData != file.FileData {
		t.Fatalf("input_file.file_data = %#v, want %q", filePart.FileData, file.FileData)
	}
	if filePart.FileURL == nil || *filePart.FileURL != file.FileURL {
		t.Fatalf("input_file.file_url = %#v, want %q", filePart.FileURL, file.FileURL)
	}
	if filePart.FileID == nil || *filePart.FileID != file.FileID {
		t.Fatalf("input_file.file_id = %#v, want %q", filePart.FileID, file.FileID)
	}
}

// A file part with no usable reference must degrade exactly like before: no
// bogus empty input_file part, and the text sibling still goes through.
func TestConvertToolMessageToResponsesSkipsEmptyFilePart(t *testing.T) {
	callID := "call_empty_file"
	text := "no file attached"
	item := convertToolMessageToResponses(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "text", Text: &text},
			{Type: "file", File: &model.File{}},
		}},
	})

	if len(item.Output.Items) != 1 || item.Output.Items[0].Type != "input_text" {
		t.Fatalf("expected only the text part, got %#v", item.Output.Items)
	}
}

// A filename-only (or whitespace-only) tool file part is not addressable by a
// Responses upstream, so it must be rejected instead of becoming an empty
// input_file. A part with a real reference still goes through.
func TestConvertToolMessageToResponsesRejectsUnusableFilePart(t *testing.T) {
	unusable := []struct {
		name string
		file *model.File
	}{
		{name: "filename only", file: &model.File{Filename: "report.pdf"}},
		{
			name: "whitespace references only",
			file: &model.File{Filename: "report.pdf", FileID: "  ", FileData: "\t\n", FileURL: " "},
		},
		{name: "nil file", file: nil},
	}

	for _, testCase := range unusable {
		t.Run(testCase.name, func(t *testing.T) {
			items := ConvertToolOutputContentItems([]model.MessageContentPart{
				{Type: "file", File: testCase.file},
			})
			if len(items) != 0 {
				t.Fatalf("unusable file part must be dropped, got %#v", items)
			}
		})
	}

	// Control: the same shape with a usable reference is still emitted.
	usable := ConvertToolOutputContentItems([]model.MessageContentPart{
		{Type: "file", File: &model.File{Filename: "report.pdf", FileID: "file_abc"}},
	})
	if len(usable) != 1 || usable[0].Type != "input_file" || usable[0].FileID == nil || *usable[0].FileID != "file_abc" {
		t.Fatalf("usable file part must survive, got %#v", usable)
	}
}

// Pure text through the shared helper: no placeholder parts are invented, every
// text part keeps its own item, and a text part without content is still skipped.
func TestConvertToolOutputContentItemsKeepsPureTextContract(t *testing.T) {
	first := "line one"
	second := ""
	testCases := []struct {
		name  string
		parts []model.MessageContentPart
		want  []string
	}{
		{
			name:  "two text parts",
			parts: []model.MessageContentPart{{Type: "text", Text: &first}, {Type: "text", Text: &second}},
			want:  []string{first, ""},
		},
		{
			name:  "text part without content is skipped",
			parts: []model.MessageContentPart{{Type: "text"}},
		},
		{name: "no parts", parts: nil},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			items := ConvertToolOutputContentItems(testCase.parts)
			if len(items) != len(testCase.want) {
				t.Fatalf("items = %d, want %d (%#v)", len(items), len(testCase.want), items)
			}
			for index, want := range testCase.want {
				if items[index].Type != "input_text" || items[index].Text == nil || *items[index].Text != want {
					t.Fatalf("item %d = %#v, want input_text %q", index, items[index], want)
				}
			}
		})
	}
}

// The exported helper is the single shared mapping the Responses writers call: an
// image url whose bytes are non-blank survives byte-for-byte, a blank one is dropped.
func TestConvertToolOutputContentItemsImageURLEnvelope(t *testing.T) {
	padded := "  https://files.example.com/chart.png  "
	items := ConvertToolOutputContentItems([]model.MessageContentPart{
		{Type: "image_url", ImageURL: &model.ImageURL{URL: padded}},
		{Type: "image_url", ImageURL: &model.ImageURL{URL: "   "}},
		{Type: "image_url"},
	})
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1: %#v", len(items), items)
	}
	if items[0].Type != "input_image" || items[0].ImageURL == nil || *items[0].ImageURL != padded {
		t.Fatalf("image item = %#v, want input_image with the original bytes %q", items[0], padded)
	}
}

// Pure text keeps the prior wire shape: a string tool result stays a plain
// string output (not an array), so no existing channel sees a rewritten body.
func TestConvertToolMessageToResponsesKeepsStringOutputForPlainText(t *testing.T) {
	callID := "call_text"
	text := "sunny 25C"
	item := convertToolMessageToResponses(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content:    model.MessageContent{Content: &text},
	})

	if item.Output == nil || item.Output.Text == nil || *item.Output.Text != text {
		t.Fatalf("string tool result = %#v, want text %q", item.Output, text)
	}
	if len(item.Output.Items) != 0 {
		t.Fatalf("string tool result must not be expanded into parts, got %#v", item.Output.Items)
	}
	_, _, wireOutput := decodeFunctionCallOutput(t, item)
	if string(wireOutput) != `"sunny 25C"` {
		t.Fatalf("plain text output must stay a JSON string, got %s", string(wireOutput))
	}
}

// A text-only content array keeps the pre-existing array shape (one input_text
// item per text part). This pins that C-P0-2 only widened the accepted part
// types instead of reshaping text-only tool results.
func TestConvertToolMessageToResponsesKeepsTextOnlyArrayShape(t *testing.T) {
	callID := "call_text_array"
	first := "line one"
	second := "line two"
	item := convertToolMessageToResponses(model.Message{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "text", Text: &first},
			{Type: "text", Text: &second},
		}},
	})

	if item.Output.Text != nil {
		t.Fatalf("text-only array must stay an array, got string output %q", *item.Output.Text)
	}
	if len(item.Output.Items) != 2 {
		t.Fatalf("output items = %d, want 2", len(item.Output.Items))
	}
	for index, want := range []string{first, second} {
		part := item.Output.Items[index]
		if part.Type != "input_text" || part.Text == nil || *part.Text != want {
			t.Fatalf("output item %d = %#v, want input_text %q", index, part, want)
		}
	}
}

// An empty (or unsupported-only) tool result still serializes as output: "" —
// the pre-existing fallback the upstream requires instead of an omitted field.
func TestConvertToolMessageToResponsesFallsBackToEmptyStringOutput(t *testing.T) {
	testCases := []struct {
		name    string
		content model.MessageContent
	}{
		{
			name:    "no content at all",
			content: model.MessageContent{},
		},
		{
			name: "only unsupported part types",
			content: model.MessageContent{MultipleContent: []model.MessageContentPart{
				{Type: "input_audio", Audio: &model.Audio{Data: "AAAA", Format: "wav"}},
			}},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			callID := "call_empty"
			item := convertToolMessageToResponses(model.Message{
				Role:       "tool",
				ToolCallID: &callID,
				Content:    testCase.content,
			})
			if item.Output == nil || item.Output.Text == nil || *item.Output.Text != "" {
				t.Fatalf("empty tool result = %#v, want empty string output", item.Output)
			}
			_, _, wireOutput := decodeFunctionCallOutput(t, item)
			if string(wireOutput) != `""` {
				t.Fatalf("empty tool result must serialize as \"\", got %s", string(wireOutput))
			}
		})
	}
}

// The tool role reaches the media-aware converter through the real input builder,
// so a rebuilt conversation keeps an image tool result end to end.
func TestConvertInputFromMessagesRoutesToolImageResult(t *testing.T) {
	callID := "call_route"
	text := "chart"
	imageURL := "https://files.example.com/chart.png"

	input := convertInputFromMessages([]model.Message{{
		Role:       "tool",
		ToolCallID: &callID,
		Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
			{Type: "text", Text: &text},
			{Type: "image_url", ImageURL: &model.ImageURL{URL: imageURL}},
		}},
	}})

	if len(input.Items) != 1 {
		t.Fatalf("input items = %d, want 1", len(input.Items))
	}
	item := input.Items[0]
	if item.Type != "function_call_output" || item.CallID != callID {
		t.Fatalf("input item = %#v, want function_call_output/%q", item, callID)
	}
	if item.Output == nil || len(item.Output.Items) != 2 {
		t.Fatalf("output = %#v, want 2 parts", item.Output)
	}
	if item.Output.Items[1].Type != "input_image" || item.Output.Items[1].ImageURL == nil ||
		*item.Output.Items[1].ImageURL != imageURL {
		t.Fatalf("image part = %#v, want input_image %q", item.Output.Items[1], imageURL)
	}
}
