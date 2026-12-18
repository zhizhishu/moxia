package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func outputBudgets(single, total, wire int) imageBudgets {
	return imageBudgets{
		inboundPerImage: 1 << 20,
		inboundTotal:    1 << 20,
		outputSingle:    single,
		outputTotal:     total,
		responseWire:    wire,
	}
}

func TestOutputImageBudgets(t *testing.T) {
	pngSize, err := decodedBase64Size(unitPNG)
	if err != nil {
		t.Fatal(err)
	}
	oneImage := fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, unitPNG)
	twoImages := fmt.Sprintf(`{"data":[{"b64_json":%q},{"b64_json":%q}]}`, unitPNG, unitPNG)
	for _, tc := range []struct {
		name    string
		body    string
		budgets imageBudgets
		want    []string
	}{
		{
			name:    "single-image-limit",
			body:    oneImage,
			budgets: outputBudgets(pngSize-1, 1<<20, 1<<20),
			want:    []string{"[status=502 code=bad_gateway]", "data[0]", "per-image output limit"},
		},
		{
			name:    "total-limit",
			body:    twoImages,
			budgets: outputBudgets(1<<20, pngSize+10, 1<<20),
			want:    []string{"data[1]", "output budget", "output_format=webp/jpeg"},
		},
		{
			name:    "wire-limit",
			body:    oneImage,
			budgets: outputBudgets(1<<20, 1<<20, 16),
			want:    []string{"[status=502 code=bad_gateway]", "wire capture limit", "output_format=webp/jpeg"},
		},
		{
			name:    "exact-output-budget",
			body:    oneImage,
			budgets: outputBudgets(pngSize, pngSize, 1<<20),
			want:    nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			})
			result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), []byte(`{"model":"fake","prompt":"a"}`), false, tc.budgets)
			if tc.want == nil {
				if result == nil || result.IsError {
					t.Fatalf("result = %+v", result)
				}
				return
			}
			partial := tc.name == "total-limit"
			if result == nil || result.IsError == partial || len(result.Content) != map[bool]int{true: 2, false: 1}[partial] {
				t.Fatalf("result = %+v", result)
			}
			text := result.Content[len(result.Content)-1].(*mcp.TextContent).Text
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("text = %q, want contains %q", text, want)
				}
			}
			lower := strings.ToLower(text)
			if !strings.Contains(lower, "reduce n/size") {
				t.Fatalf("budget error lacks reduce n/size guidance: %q", text)
			}
		})
	}
}

func TestOversizedSingleWriteIsBounded(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// One huge Write must be rejected by the bounded writer instead of being
		// buffered and length-checked afterwards.
		_, _ = w.Write([]byte(strings.Repeat("x", 4096)))
	})
	result := callImageWithBudgets(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), []byte(`{"model":"fake","prompt":"a"}`), false, outputBudgets(1<<20, 1<<20, 128))
	if result == nil || !result.IsError {
		t.Fatalf("result = %+v", result)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "wire capture limit") {
		t.Fatalf("text = %q", text)
	}
}
