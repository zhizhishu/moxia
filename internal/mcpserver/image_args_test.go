package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testImageBudgets(perImage, total int) imageBudgets {
	return imageBudgets{
		inboundPerImage: perImage,
		inboundTotal:    total,
		outputTotal:     1 << 20,
		outputSingle:    1 << 20,
		responseWire:    1 << 20,
	}
}

func editArgs(t *testing.T, images []string, mask string) json.RawMessage {
	t.Helper()
	input := map[string]any{"model": "fake-model", "prompt": "test", "images": images}
	if mask != "" {
		input["mask"] = mask
	}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestInboundImageBudgets(t *testing.T) {
	pngSize, err := decodedBase64Size(unitPNG)
	if err != nil {
		t.Fatal(err)
	}
	bigMask := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x89}, pngSize+50))
	for _, tc := range []struct {
		name     string
		raw      json.RawMessage
		perImage int
		total    int
		want     []string
	}{
		{
			name:     "per-image-limit",
			raw:      editArgs(t, []string{unitPNG}, ""),
			perImage: pngSize - 1,
			total:    1 << 20,
			want:     []string{"[status=413 code=payload_too_large]", "images[0]", "per-image limit"},
		},
		{
			name:     "aggregate-including-mask",
			raw:      editArgs(t, []string{unitPNG, unitPNG}, unitPNG),
			perImage: pngSize + 10,
			total:    2*pngSize + 10,
			want:     []string{"[status=413 code=payload_too_large]", "images and mask total", "combined inbound limit"},
		},
		{
			name:     "mask-per-image-limit",
			raw:      editArgs(t, []string{unitPNG}, bigMask),
			perImage: pngSize + 10,
			total:    1 << 20,
			want:     []string{"[status=413 code=payload_too_large]", "mask is", "per-image limit"},
		},
		{
			name:     "preflight-before-decode",
			raw:      editArgs(t, []string{strings.Repeat("A", 400)}, ""),
			perImage: 16,
			total:    1 << 20,
			want:     []string{"[status=413 code=payload_too_large]", "images[0] is 300 bytes", "per-image limit"},
		},
		{
			name:     "data-url-accepted",
			raw:      editArgs(t, []string{"data:image/png;base64," + unitPNG}, ""),
			perImage: pngSize,
			total:    pngSize,
			want:     nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Fatal(err)
				}
				if len(r.MultipartForm.File["image"]) != len(mustImages(t, tc.raw)) {
					t.Fatalf("image file count = %d", len(r.MultipartForm.File["image"]))
				}
				_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, unitPNG)
			})
			result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), tc.raw, true, testImageBudgets(tc.perImage, tc.total))
			if tc.want == nil {
				if result == nil || result.IsError || !called {
					t.Fatalf("result = %+v called=%v", result, called)
				}
				return
			}
			if called {
				t.Fatal("oversized inbound image reached the relay")
			}
			if result == nil || !result.IsError || len(result.Content) != 1 {
				t.Fatalf("result = %+v", result)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("text = %q, want contains %q", text, want)
				}
			}
		})
	}
}

func mustImages(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var input struct {
		Images []string `json:"images"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	return input.Images
}

func TestInboundBudgetsFitUnderOuterBodyLimit(t *testing.T) {
	const outerBodyLimit = 192 << 20
	if maxInboundImageBytes > maxInboundImageTotalBytes {
		t.Fatalf("per-image limit %d exceeds total %d", maxInboundImageBytes, maxInboundImageTotalBytes)
	}
	base64Wire := int64(maxInboundImageTotalBytes) * 4 / 3
	if base64Wire >= int64(outerBodyLimit) {
		t.Fatalf("base64 wire size %d exceeds outer body limit %d", base64Wire, outerBodyLimit)
	}
	if base64Wire+(16<<20) >= int64(outerBodyLimit) {
		t.Fatalf("no comfortable headroom: wire %d + 16 MiB >= %d", base64Wire, outerBodyLimit)
	}
	if maxImageResponseWireBytes*3/4 < maxOutputImageBytes {
		t.Fatalf("response wire cap %d cannot carry %d raw bytes", maxImageResponseWireBytes, maxOutputImageBytes)
	}
}

func TestImageStrictArgumentEdges(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
		edit            bool
	}{
		{"trailing-json", `{"model":"fake","prompt":"a"} {"x":1}`, "single JSON object", false},
		{"null-arguments", `null`, "prompt is required", false},
		{"style-type", `{"model":"fake","prompt":"a","style":12}`, `argument "style" must be a string`, false},
		{"images-element-type", `{"model":"fake","prompt":"a","images":[1]}`, `argument "images" must be an array of strings`, true},
		{"mask-url", `{"model":"fake","prompt":"a","images":["` + unitPNG + `"],"mask":"https://example.com/mask.png"}`, "mask must be valid base64", true},
		{"empty-image-item", `{"model":"fake","prompt":"a","images":[""]}`, "images[0] must be a non-empty", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reached := false
			handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })
			result := callImage(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), json.RawMessage(tc.raw), tc.edit)
			if result == nil || !result.IsError || reached {
				t.Fatalf("result = %+v reached=%v", result, reached)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.want) {
				t.Fatalf("text = %q, want contains %q", text, tc.want)
			}
		})
	}
}
