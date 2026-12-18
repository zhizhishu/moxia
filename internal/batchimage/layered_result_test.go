package batchimage

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestBatchUpscaleEmitsOnlyReferenceAnd8K(t *testing.T) {
	req := BuildRequest{Task: "UPSCALE", ImageSize: "8K", Items: []SubmitItem{{CustomID: "row", ReferenceImages: []ReferenceImage{{MimeType: "image/png", Data: []byte("fixture")}}}}}
	raw, err := BuildJSONL(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"text":`) || !strings.Contains(string(raw), `"imageSize":"8K"`) || !strings.Contains(string(raw), `"task":"UPSCALE"`) {
		t.Fatal(string(raw))
	}
	req.Items[0].ReferenceImages = nil
	if _, err = BuildJSONL(req); err == nil {
		t.Fatal("upscale without source")
	}
}

func TestBatchLayerIndexAccessAndBillableUnits(t *testing.T) {
	line := `{"key":"row","response":{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":1124,"thoughtsTokenCount":2,"candidatesTokensDetails":[{"modality":"TEXT","tokenCount":4},{"modality":"IMAGE","tokenCount":1120}]},"candidates":[{"content":{"parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":"QQ=="}},{"imageMetadata":{"role":"PREVIEW"},"inlineData":{"mimeType":"image/png","data":"Qg=="}},{"inlineData":{"mimeType":"image/svg+xml","data":"PHN2Zy8+"}},{"inlineData":{"mimeType":"image/gif","data":"R0lGODlh"}}]}}]}}`
	result := parseResultLine([]byte(line))
	if result.Error != nil || len(result.Images) != 3 || result.Images[0].Role != "preview" || ImageExtension(result.Images[1].MimeType) != "svg" {
		t.Fatalf("bad result: %+v", result)
	}
	item := model.BatchImageItem{CustomID: "row", SourceLineNumber: 1, Status: model.BatchImageItemStatusSuccess}
	job := testJob()
	rd, mime, err := OpenItemArtifact(context.Background(), fakeResolver(line), job, &item, 2)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rd)
	rd.Close()
	if err != nil || string(b) != "GIF89a" || ImageExtension(mime) != "gif" {
		t.Fatalf("wrong artifact %q %q %v", b, mime, err)
	}
	var names []string
	if err = StreamAllImages(context.Background(), fakeResolver(line), job, []model.BatchImageItem{item}, func(img ItemImage) error {
		if img.ItemID != "row" || img.ArtifactIndex != len(names) {
			t.Fatal(img)
		}
		names = append(names, img.CustomID)
		return nil
	}); err != nil || len(names) != 3 || names[1] == names[2] {
		t.Fatalf("ZIP: %v %v", names, err)
	}
	totals := newIndexTotals(`{"items":[{"custom_id":"row","output_count":3}]}`)
	totals.add("row", "gemini-nano-banana-3", "SVG_LAYERING", result)
	frozen, err := totals.snapshot("{}")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]float64
	if json.Unmarshal([]byte(frozen), &fields) != nil || fields["indexed_billable_images"] != 2 || math.Abs(fields["batch_provider_usage_usd"]-(100*.75+6*3.75+1120*15)/1e6) > 1e-12 {
		t.Fatal(frozen)
	}
}
