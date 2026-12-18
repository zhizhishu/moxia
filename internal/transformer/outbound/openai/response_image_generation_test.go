package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	in "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestNativeImageToolRoundTrip(t *testing.T) {
	ctx := context.Background()
	const tool = `{"type":"image_generation","model":"gpt-image-2.6-flare","action":"auto","quality":"max","size":"3840x2160","output_format":"gif","output_compression":0,"background":"opaque","partial_images":2,"frame_count":4,"frame_duration_ms":40}`
	i, o := new(in.ResponseInbound), new(ResponseOutbound)
	req, err := i.TransformRequest(ctx, []byte(`{"model":"gpt-6.3-astra","input":"decide whether to draw","tools":[`+tool+`]}`))
	if err != nil {
		t.Fatal(err)
	}
	if req.IsDirectImageModelRequest() || !req.HasImageGenerationTool() {
		t.Fatal("misclassified optional tool")
	}
	up, err := o.TransformRequest(ctx, req, "https://upstream.example/v1", "dummy")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Body.Close()
	var sent struct{ Tools []json.RawMessage }
	if err := json.NewDecoder(up.Body).Decode(&sent); err != nil {
		t.Fatal(err)
	}
	if up.URL.Path != "/v1/responses" || len(sent.Tools) != 1 || string(sent.Tools[0]) != tool {
		t.Fatalf("wrong tool or endpoint: %s, %s", up.URL.Path, sent.Tools)
	}
	const item = `{"type":"image_generation_call","id":"ig_original","status":"completed","output_format":"svg","result":"YWJj","revised_prompt":"a revised prompt"}`
	resp, err := o.TransformResponse(ctx, &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":"resp_x","output":[` + item + `]}`))})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := i.TransformResponse(ctx, resp)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Output []json.RawMessage }
	if err := json.Unmarshal(wire, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Output) != 1 || string(got.Output[0]) != item {
		t.Fatalf("lost image item: %s", wire)
	}
}

func TestImageStreamPreviewThenSingleCompletedItem(t *testing.T) {
	ctx := context.Background()
	i, o := new(in.ResponseInbound), new(ResponseOutbound)
	const item = `{"type":"image_generation_call","id":"ig_a","status":"completed","result":"YWJj","revised_prompt":"final"}`
	events := []string{
		`{"type":"response.output_item.added","output_index":2,"item":{"type":"image_generation_call","id":"ig_a","status":"in_progress"}}`,
		`{"type":"response.image_generation_call.partial_image","output_index":2,"item_id":"ig_a","partial_image_index":0,"partial_image_b64":"cHJldmlldw=="}`,
		`{"type":"response.output_item.done","output_index":2,"item":` + item + `}`,
		`{"type":"response.completed","response":{"status":"completed","output":[` + item + `],"usage":{"input_tokens":14,"output_tokens":7,"input_tokens_details":{"image_tokens":9,"text_tokens":5},"output_tokens_details":{"image_tokens":7}}}}`,
	}
	var wire strings.Builder
	for _, event := range events {
		chunk, err := o.TransformStream(ctx, []byte(event))
		if err != nil {
			t.Fatal(err)
		}
		if chunk == nil {
			continue
		}
		if strings.Contains(event, "partial_image_b64") && (chunk.Usage != nil || chunk.Choices[0].Delta.Content.MultipleContent[0].ImageURL != nil) {
			t.Fatal("preview became a finished image")
		}
		if chunk.Usage != nil && (len(chunk.Usage.PromptModalityTokenDetails) != 2 || len(chunk.Usage.CompletionModalityTokenDetails) != 1) {
			t.Fatal("missing image usage")
		}
		buf, err := i.TransformStream(ctx, chunk)
		if err != nil {
			t.Fatal(err)
		}
		wire.Write(buf)
	}
	last, err := i.TransformStream(ctx, &model.InternalLLMResponse{Object: "[DONE]"})
	if err != nil {
		t.Fatal(err)
	}
	wire.Write(last)
	result := wire.String()
	if strings.Count(result, `"type":"response.output_item.done"`) != 1 || strings.Count(result, "cHJldmlldw==") != 1 || !strings.Contains(result, `"output_index":2`) || !strings.Contains(result, `"revised_prompt":"final"`) {
		t.Fatalf("bad image stream: %s", result)
	}
}
