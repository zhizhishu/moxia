package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestImageOptionsWireAndDeadline(t *testing.T) {
	for _, edit := range []bool{false, true} {
		input := map[string]any{"model": "fixture", "prompt": "draw", "image_size": "8K", "advanced": map[string]any{"output_compression": 0, "include_thoughts": false}}
		if edit {
			delete(input, "prompt")
			input["task"] = "UPSCALE"
			input["images"] = []string{unitPNG}
		}
		raw, _ := json.Marshal(input)
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			d, ok := r.Context().Deadline()
			if !ok || time.Until(d) < 5*time.Minute {
				t.Fatal("missing generation deadline")
			}
			if edit {
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Fatal(err)
				}
				defer r.MultipartForm.RemoveAll()
				if r.FormValue("prompt") != "" || r.FormValue("task") != "UPSCALE" || r.FormValue("output_compression") != "0" || r.FormValue("include_thoughts") != "false" {
					t.Fatal("edit fields lost")
				}
			} else {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body["output_compression"] != float64(0) || body["include_thoughts"] != false || body["advanced"] != nil || body["image_size"] != "8K" {
					t.Fatalf("wire: %#v", body)
				}
			}
			fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, unitPNG)
		})
		result := callImage(context.Background(), h, httptest.NewRequest("POST", "/mcp", nil), raw, edit)
		if result.IsError {
			t.Fatal(result.Content)
		}
	}
	bad := []byte(`{"model":"fixture","prompt":"x","advanced":{"unlisted":true}}`)
	if _, _, failure := parseImageInputWithBudgets(bad, false, defaultImageBudgets()); failure == nil {
		t.Fatal("unknown nested field accepted")
	}
}

func TestPartialImageArtifacts(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	svg := b64(`<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0h2v2z" fill="#abc"/></svg>`)
	payload := fmt.Sprintf(`{"data":[null,{"url":"data:image/png;base64,%s","role":"PREVIEW"},{"b64_json":%q},{"b64_json":"bad"},{"b64_json":%q}]}`, unitPNG, svg, b64("GIF89a"))
	got := formatImageResponse([]byte(payload), "visible", defaultImageBudgets())
	if got.IsError || len(got.Content) != 4 {
		t.Fatalf("artifacts: %+v", got)
	}
	if c, ok := got.Content[0].(*mcp.ImageContent); !ok || c.MIMEType != "image/png" || c.Meta["role"] != "PREVIEW" {
		t.Fatal("preview lost")
	}
	if c, ok := got.Content[1].(*mcp.EmbeddedResource); !ok || c.Resource.MIMEType != "image/svg+xml" || base64.StdEncoding.EncodeToString(c.Resource.Blob) != svg {
		t.Fatal("vector not embedded")
	}
	if c, ok := got.Content[2].(*mcp.ImageContent); !ok || c.MIMEType != "image/gif" {
		t.Fatal("gif lost")
	}
	note := got.Content[3].(*mcp.TextContent).Text
	if !strings.Contains(note, "data[0]") || !strings.Contains(note, "data[3]") {
		t.Fatal(note)
	}
}
