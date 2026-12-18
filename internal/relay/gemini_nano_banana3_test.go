package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	m "github.com/zhizhishu/moxia/internal/transformer/model"
)

const nano3TestModel = "gemini-nano-banana-3"

func TestNano3ImageTaskWireAndValidation(t *testing.T) {
	part := &m.GeminiPart{InlineData: &m.GeminiBlob{MimeType: "image/png", Data: "eA=="}}
	makeReq := func(p map[string]any, prompt string, parts ...*m.GeminiPart) (*m.GeminiGenerateContentRequest, error) {
		b, _, err := geminiImageRequestBodyAndURLWithInput("https://upstream.example", nano3TestModel, "unused", p, prompt, parts)
		if err != nil {
			return nil, err
		}
		var v m.GeminiGenerateContentRequest
		err = json.Unmarshal(b, &v)
		return &v, err
	}
	req, err := makeReq(map[string]any{"task": "UPSCALE", "image_size": "8K", "thinking_level": "HIGH"}, "", part)
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Contents[0].Parts) != 1 || req.GenerationConfig.ThinkingConfig != nil || req.GenerationConfig.ImageConfig.ImageSize != "8K" {
		t.Fatalf("bad upscale: %+v", req)
	}
	req, err = makeReq(map[string]any{"task": "SVG_LAYERING", "background": "transparent", "output_format": "png", "output_compression": 0, "include_thoughts": false, "thinking_level": "MEDIUM", "google_search": true, "image_size": "576x832"}, "split", part)
	if err != nil {
		t.Fatal(err)
	}
	cfg := req.GenerationConfig
	if cfg.ImageConfig.ImageSize != "576x832" || cfg.ImageConfig.ImageOutputOptions.CompressionQuality == nil || *cfg.ImageConfig.ImageOutputOptions.CompressionQuality != 0 || cfg.ThinkingConfig.ThinkingLevel != "MEDIUM" || !cfg.ThinkingConfig.IncludeThoughtsPresent || cfg.ThinkingConfig.IncludeThoughts || len(req.Tools) != 1 {
		t.Fatalf("lost options: %+v", req)
	}
	for _, p := range []map[string]any{{"background": "transparent", "output_format": "jpeg"}, {"image_size": "576x832", "aspect_ratio": "2:3"}, {"image_size": "400x900"}, {"task": "UPSCALE"}} {
		if _, err := makeReq(p, "make"); err == nil {
			t.Fatalf("accepted %#v", p)
		}
	}
}

func TestNano3MaskedEditAndLimits(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 2, 1))
	img.SetGray(1, 0, color.Gray{255})
	uri := func() string {
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
	}
	base := uri()
	p := map[string]any{"image": base, "mask": base}
	_, parts, err := geminiImageEditInputs(false, nil, "", p, nano3TestModel)
	if err != nil || len(parts) != 2 || parts[0].ImageMetadata.ReferenceType != "BASE_IMAGE" || parts[1].ImageMetadata.ReferenceType != "MASK" {
		t.Fatalf("mask roles: %v %+v", err, parts)
	}
	p["image_size"] = "4K"
	if _, _, err := geminiImageRequestBodyAndURLWithInput("https://upstream.example", nano3TestModel, "unused", p, "edit", parts); err == nil {
		t.Fatal("4K mask accepted")
	}
	img.SetGray(1, 0, color.Gray{127})
	p["mask"] = uri()
	if _, _, err := geminiImageEditInputs(false, nil, "", p, nano3TestModel); err == nil {
		t.Fatal("soft mask accepted")
	}
	refs := make([]any, 15)
	for i := range refs {
		refs[i] = base
	}
	if _, _, err := geminiImageEditInputs(false, nil, "", map[string]any{"images": refs}, nano3TestModel); err == nil {
		t.Fatal("15 references accepted")
	}
}

func TestNano3ArtifactsAndRealUsage(t *testing.T) {
	const b = `{"candidates":[{"content":{"parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":"ZA=="}},{"imageMetadata":{"role":"PREVIEW"},"inlineData":{"mimeType":"image/png","data":"cA=="}},{"inlineData":{"mimeType":"image/svg+xml","data":"cw=="}}]}}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":10,"thoughtsTokenCount":3,"totalTokenCount":25,"promptTokensDetails":[{"modality":"TEXT","tokenCount":2},{"modality":"IMAGE","tokenCount":10}],"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":9},{"modality":"TEXT","tokenCount":1}]}}`
	r, u, err := openAIImagesResponseFromGemini(strings.NewReader(b), nano3TestModel, nil)
	if err != nil || len(r.Data) != 2 || r.Data[0].Role != "PREVIEW" || r.Data[1].MimeType != "image/svg+xml" || r.Data[1].B64JSON != "cw==" {
		t.Fatal(r, err)
	}
	if u.InputImageTokens != 10 || u.InputTextTokens != 2 || u.OutputImageTokens != 9 || u.OutputTextTokens != 1 || u.ThinkingTokens != 3 || u.OutputTokenCount() != 13 || u.OutputTokens != 13 || u.InputTokens != 12 {
		t.Fatal(u)
	}
}
func TestNano3FinalOverrideFilterIsModelScoped(t *testing.T) {
	const raw = `{"contents":[],"generationConfig":{"seed":0,"temperature":0.3,"topP":0.9,"topK":2,"logprobs":3,"responseLogprobs":true,"imageConfig":{"imageSize":"2K"}}}`
	for _, name := range []string{nano3TestModel, "gemini-2.5-flash"} {
		req := httptest.NewRequest("POST", "https://upstream.example/v1beta/models/"+name+":streamGenerateContent", strings.NewReader(raw))
		if err := sanitizeNanoBananaRequest(req); err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(req.Body)
		if name != nano3TestModel {
			if string(b) != raw {
				t.Fatal("changed legacy model")
			}
			continue
		}
		if strings.Contains(string(b), "seed") || !strings.Contains(string(b), "2K") {
			t.Fatal(string(b))
		}
		dup, err := req.GetBody()
		if err != nil {
			t.Fatal(err)
		}
		d, _ := io.ReadAll(dup)
		dup.Close()
		if !bytes.Equal(d, b) || req.ContentLength != int64(len(b)) {
			t.Fatal("inconsistent replay body")
		}
	}
}
