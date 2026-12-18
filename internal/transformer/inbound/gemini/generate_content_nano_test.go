package gemini_test

import (
	"context"
	"encoding/json"
	inbound "github.com/zhizhishu/moxia/internal/transformer/inbound/gemini"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	outbound "github.com/zhizhishu/moxia/internal/transformer/outbound/gemini"
	"io"
	"testing"
)

func TestNativeNano3ImageRoundTrip(t *testing.T) {
	const raw = `{"contents":[{"role":"user","parts":[{"text":"before"},{"imageMetadata":{"referenceType":"BASE_IMAGE"},"inlineData":{"mimeType":"image/png","data":"Yg=="}},{"imageMetadata":{"referenceType":"MASK"},"inlineData":{"mimeType":"image/png","data":"bQ=="}}]}],"generationConfig":{"temperature":0.8,"topP":1,"topK":9,"thinkingConfig":{"thinkingLevel":"MEDIUM","includeThoughts":false},"imageConfig":{"aspectRatio":"1:8","imageSize":"2K","background":"TRANSPARENT","personGeneration":"ALLOW_ALL","imageOutputOptions":{"mimeType":"image/png","compressionQuality":0}}},"tools":[{"googleSearch":{"searchTypes":{"webSearch":{}}}}]}`
	ctx := inbound.WithRequestOptions(context.Background(), "gemini-nano-banana-3", false)
	req, err := (&inbound.GenerateContentInbound{}).TransformRequest(ctx, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	// A shaped text field must win over the raw request.
	after := "after"
	req.Messages[0].Content.MultipleContent[0].Text = &after
	out, err := (&outbound.MessagesOutbound{}).TransformRequest(ctx, req, "https://upstream.example", "unused")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(out.Body)
	var v model.GeminiGenerateContentRequest
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	g := v.GenerationConfig
	p := v.Contents[0].Parts
	if p[0].Text != after || p[1].ImageMetadata.ReferenceType != "BASE_IMAGE" || p[2].ImageMetadata.ReferenceType != "MASK" || len(v.Tools) != 1 || string(v.Tools[0].GoogleSearch) != `{"searchTypes":{"webSearch":{}}}` {
		t.Fatalf("native data lost: %s", b)
	}
	if g.Temperature != nil || g.TopP != nil || g.TopK != nil || g.ThinkingConfig.ThinkingLevel != "MEDIUM" || !g.ThinkingConfig.IncludeThoughtsPresent || g.ThinkingConfig.IncludeThoughts || g.ImageConfig.ImageSize != "2K" || g.ImageConfig.AspectRatio != "1:8" || g.ImageConfig.ImageOutputOptions.CompressionQuality == nil {
		t.Fatalf("config: %s", b)
	}
}
