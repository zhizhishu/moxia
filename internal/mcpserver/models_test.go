package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func decodeTestImageModels(t *testing.T, result *mcp.CallToolResult) imageModelsResult {
	t.Helper()
	if result == nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("image models result = %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("image models content = %T", result.Content[0])
	}
	var decoded imageModelsResult
	if err := json.Unmarshal([]byte(text.Text), &decoded); err != nil {
		t.Fatalf("image models JSON: %v (%s)", err, text.Text)
	}
	return decoded
}

func parseTestToolFailure(t *testing.T, result *mcp.CallToolResult) (int, string, string) {
	t.Helper()
	if result == nil || !result.IsError || len(result.Content) != 1 {
		t.Fatalf("tool failure = %+v", result)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	matches := regexp.MustCompile(`^\[status=([0-9]+) code=([^ \]]+)(?: upstream_code=([^ \]]+))?\] (.*)$`).FindStringSubmatch(text)
	if matches == nil {
		t.Fatalf("unexpected tool error format: %q", text)
	}
	status, err := strconv.Atoi(matches[1])
	if err != nil {
		t.Fatalf("status %q: %v", matches[1], err)
	}
	return status, matches[2], matches[4]
}

func TestDecodeImageModelsArguments(t *testing.T) {
	for _, raw := range []string{"", "null", "{}"} {
		if err := decodeImageModelsArguments(json.RawMessage(raw)); err != nil {
			t.Fatalf("decode %q: %v", raw, err)
		}
	}
	for _, raw := range []string{`{"include_hidden":true}`, `{"name":"x"}`, `[]`, `"text"`} {
		if err := decodeImageModelsArguments(json.RawMessage(raw)); err == nil {
			t.Fatalf("decode %q succeeded; arguments must be an empty object", raw)
		}
	}
}

func TestImageGenerationModelRecognition(t *testing.T) {
	cases := map[string]bool{
		"gpt-image-2":                    true,
		"gpt-image-1.5":                  true,
		"gemini-3.1-flash-image":         true,
		"google/gemini-2.5-flash-image":  true,
		"imagen-4.0-generate-001":        true,
		"flux.1-kontext-pro":             true,
		"grok-imagine-image-pro":         true,
		"doubao-seedream-5-0-pro-260628": true,
		"plain-chat-model":               false,
		"gpt-5.5":                        false,
		"gemini-2.5-pro":                 false,
	}
	for name, want := range cases {
		if got := imageGenerationModel(name); got != want {
			t.Fatalf("imageGenerationModel(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestBuildImageModelsResultStaysHonest(t *testing.T) {
	result := buildImageModelsResult([]string{"plain-text", "gpt-image-2", "gpt-image-2", ""}, true, false)
	if len(result.Models) != 2 {
		t.Fatalf("models = %+v, want only the two distinct visible ids", result.Models)
	}
	if result.Models[0].ID != "gpt-image-2" || result.Models[1].ID != "plain-text" {
		t.Fatalf("models are not sorted/deduplicated: %+v", result.Models)
	}
	if len(result.ImageModels) != 1 || result.ImageModels[0] != "gpt-image-2" {
		t.Fatalf("image models = %v", result.ImageModels)
	}
	image := result.Models[0]
	if !image.ImageGeneration || image.Capabilities.Generation != "known" || image.Capabilities.Edit != "unknown" {
		t.Fatalf("known image model capabilities = %+v", image)
	}
	if !image.Priced || image.Price == nil {
		t.Fatalf("catalog-priced image model = %+v", image)
	}
	plain := result.Models[1]
	if plain.ImageGeneration || plain.Capabilities.Generation != "unknown" || plain.Capabilities.Edit != "unknown" {
		t.Fatalf("plain model must stay unknown, not be guessed: %+v", plain)
	}
	if plain.Priced || plain.Price != nil {
		t.Fatalf("plain model gained a fabricated price: %+v", plain)
	}
	if !result.GenerateToolEnabled || result.EditToolEnabled {
		t.Fatalf("tool flags = %+v", result)
	}
	if len(result.Notes) == 0 || !strings.Contains(result.Summary, "1 image-generation candidate(s) among 2 visible model(s)") {
		t.Fatalf("summary/notes = %q %v", result.Summary, result.Notes)
	}

	empty := buildImageModelsResult(nil, false, true)
	if len(empty.Models) != 0 || len(empty.ImageModels) != 0 {
		t.Fatalf("empty result invented models: %+v", empty)
	}
	if empty.Models == nil || empty.ImageModels == nil {
		t.Fatalf("empty lists must encode as [], not null: %+v", empty)
	}
	if !strings.Contains(empty.Summary, "No models are visible") {
		t.Fatalf("empty summary = %q", empty.Summary)
	}
}

func TestListImageModelsForwardsCallerHeaders(t *testing.T) {
	loopback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("loopback request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer caller-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("X-Moxia-Plan"); got != "plan-a" {
			t.Errorf("X-Moxia-Plan = %q", got)
		}
		if got := r.Header.Get("X-Moxia-Group"); got != "group-b" {
			t.Errorf("X-Moxia-Group = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"object":"list","data":[{"id":"gpt-image-2"},{"id":"plain-text"}]}`))
	})
	caller := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	caller.Header.Set("Authorization", "Bearer caller-token")
	caller.Header.Set("X-Moxia-Plan", "plan-a")
	caller.Header.Set("X-Moxia-Group", "group-b")
	caller.RemoteAddr = "203.0.113.9:4242"

	result := listImageModels(context.Background(), loopback, caller, true, true)
	decoded := decodeTestImageModels(t, result)
	if len(decoded.Models) != 2 || len(decoded.ImageModels) != 1 || decoded.ImageModels[0] != "gpt-image-2" {
		t.Fatalf("discovery = %+v", decoded)
	}
}

func TestListImageModelsEmptyAndUpstreamErrors(t *testing.T) {
	empty := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"object":"list","data":null}`))
	})
	caller := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	caller.Header.Set("Authorization", "Bearer caller-token")
	decoded := decodeTestImageModels(t, listImageModels(context.Background(), empty, caller, true, false))
	if len(decoded.Models) != 0 || len(decoded.ImageModels) != 0 {
		t.Fatalf("empty discovery = %+v", decoded)
	}

	denied := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"plan denied"}}`))
	})
	status, code, message := parseTestToolFailure(t, listImageModels(context.Background(), denied, caller, true, false))
	if status != http.StatusForbidden || code == "" || !strings.Contains(message, "plan denied") {
		t.Fatalf("denied discovery = status %d code %q message %q", status, code, message)
	}

	broken := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	})
	status, _, _ = parseTestToolFailure(t, listImageModels(context.Background(), broken, caller, true, false))
	if status != http.StatusBadGateway {
		t.Fatalf("broken discovery status = %d, want 502", status)
	}
}
