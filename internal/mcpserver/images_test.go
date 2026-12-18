package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zhizhishu/moxia/internal/requestsource"
)

const unitPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aOq0AAAAASUVORK5CYII="

func TestImageLoopback(t *testing.T) {
	for _, edit := range []bool{false, true} {
		t.Run(map[bool]string{false: "generate", true: "edit"}[edit], func(t *testing.T) {
			caller := httptest.NewRequest("POST", "/mcp", nil)
			caller.RemoteAddr = "192.0.2.5:7890"
			caller.Header.Set("Authorization", "Bearer generated-fake-test-token")
			caller.Header.Set("CF-Connecting-IP", "198.51.100.7")
			caller.Header.Add("X-Forwarded-For", "198.51.100.7")
			caller.Header.Add("X-Forwarded-For", "203.0.113.9")
			caller.Header.Set("X-Real-IP", "198.51.100.8")
			caller.Header.Set("X-Access-Plan", "legacy-plan")
			caller.Header.Set("X-Session-ID", "session-1")
			caller.Header.Set("X-Conversation-ID", "conversation-1")
			caller.Header.Set("X-Moxia-Plan", "Team Alpha/Blue ")
			caller.Header.Set("X-Moxia-Group", " group-7 ")
			caller.Header.Set("X-Octopus-Plan", "must-not-forward")
			caller.Header.Set("Cookie", "must-not-forward=1")
			caller.Header.Set("User-Agent", "fake-client")
			input := map[string]any{"prompt": "test", "model": "fake-model", "size": "2048x1152", "quality": "high", "n": 2}
			if edit {
				input["images"] = []string{unitPNG, "data:image/png;base64," + unitPNG}
				input["mask"] = unitPNG
				input["background"] = "transparent"
				input["output_format"] = "png"
				input["aspect_ratio"] = "3:2"
				input["response_format"] = "url"
			} else {
				input["background"] = "transparent"
				input["output_format"] = "webp"
				input["aspect_ratio"] = "16:9"
				input["response_format"] = "b64_json"
				input["style"] = "vivid"
			}
			raw, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			called := false
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				if r.Method != "POST" || r.RemoteAddr != caller.RemoteAddr || r.Header.Get("Authorization") != caller.Header.Get("Authorization") || r.Header.Get("CF-Connecting-IP") != "198.51.100.7" || r.UserAgent() != "moxia-mcp/1.0 fake-client" {
					t.Fatalf("metadata not preserved: %+v", r)
				}
				if values := r.Header.Values("X-Forwarded-For"); len(values) != 2 || values[0] != "198.51.100.7" || values[1] != "203.0.113.9" {
					t.Fatalf("X-Forwarded-For = %#v", values)
				}
				if values := r.Header.Values("X-Moxia-Plan"); len(values) != 1 || values[0] != "Team Alpha/Blue " {
					t.Fatalf("X-Moxia-Plan = %#v", values)
				}
				if values := r.Header.Values("X-Moxia-Group"); len(values) != 1 || values[0] != " group-7 " {
					t.Fatalf("X-Moxia-Group = %#v", values)
				}
				if r.Header.Get("X-Access-Plan") != "legacy-plan" || r.Header.Get("X-Session-ID") != "session-1" || r.Header.Get("X-Conversation-ID") != "conversation-1" || r.Header.Get("X-Real-IP") != "198.51.100.8" {
					t.Fatalf("previous whitelist lost: %+v", r.Header)
				}
				if r.Header.Get("X-Octopus-Plan") != "" || r.Header.Get("Cookie") != "" {
					t.Fatalf("non-whitelisted header forwarded: %+v", r.Header)
				}
				if source := requestsource.FromContext(r.Context()); source == nil || *source != "mcp" {
					t.Fatal("source missing")
				}
				if edit {
					if r.URL.Path != "/v1/images/edits" {
						t.Fatal(r.URL.Path)
					}
					if err := r.ParseMultipartForm(1 << 20); err != nil {
						t.Fatal(err)
					}
					defer r.MultipartForm.RemoveAll()
					if len(r.MultipartForm.File["image"]) != 2 || len(r.MultipartForm.File["mask"]) != 1 || len(r.MultipartForm.File["model"]) != 0 {
						t.Fatalf("multipart files = %+v", r.MultipartForm.File)
					}
					if got := r.MultipartForm.File["image"][0].Header.Get("Content-Type"); got != "image/png" {
						t.Fatalf("image content type = %q", got)
					}
					for name, want := range map[string]string{"model": "fake-model", "size": "2048x1152", "quality": "high", "n": "2", "background": "transparent", "output_format": "png", "aspect_ratio": "3:2", "response_format": "url"} {
						if got := r.FormValue(name); got != want {
							t.Fatalf("multipart %s = %q, want %q", name, got, want)
						}
					}
					if got := r.FormValue("style"); got != "" {
						t.Fatalf("edit_image forwarded style = %q", got)
					}
				} else {
					if r.URL.Path != "/v1/images/generations" {
						t.Fatal(r.URL.Path)
					}
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					want := map[string]any{"prompt": "test", "model": "fake-model", "size": "2048x1152", "quality": "high", "n": float64(2), "background": "transparent", "output_format": "webp", "aspect_ratio": "16:9", "response_format": "b64_json", "style": "vivid"}
					for name, value := range want {
						if body[name] != value {
							t.Fatalf("body[%s] = %#v, want %#v (body=%#v)", name, body[name], value, body)
						}
					}
					for _, absent := range []string{"images", "mask"} {
						if _, ok := body[absent]; ok {
							t.Fatalf("generate_image forwarded %s: %#v", absent, body)
						}
					}
				}
				_, _ = io.WriteString(w, `{"data":[{"b64_json":"`+unitPNG+`"},{"url":"https://images.example/fake.png"}]}`)
			})
			result := callImage(context.Background(), handler, caller, raw, edit)
			if result.IsError || !called || len(result.Content) != 3 {
				t.Fatalf("result = %+v called=%v", result, called)
			}
			if _, ok := result.Content[0].(*mcp.ImageContent); !ok {
				t.Fatal("missing image content")
			}
			if got := result.Content[1].(*mcp.TextContent).Text; got != "https://images.example/fake.png" {
				t.Fatal(got)
			}
		})
	}
}

func TestImageToolSchemas(t *testing.T) {
	for _, edit := range []bool{false, true} {
		name := map[bool]string{false: "generate", true: "edit"}[edit]
		t.Run(name, func(t *testing.T) {
			tool := imageTool(edit)
			schema, ok := tool.InputSchema.(map[string]any)
			if !ok {
				t.Fatalf("schema type = %T", tool.InputSchema)
			}
			if schema["type"] != "object" || schema["additionalProperties"] != false {
				t.Fatalf("schema = %#v", schema)
			}
			properties, ok := schema["properties"].(map[string]any)
			if !ok {
				t.Fatalf("properties = %#v", schema["properties"])
			}
			want := []string{"prompt", "model", "size", "quality", "n", "background", "output_format", "aspect_ratio", "response_format", "image_size", "task", "complexity", "input_fidelity", "advanced"}
			if edit {
				want = append(want, "images", "mask")
			} else {
				want = append(want, "style")
			}
			for _, field := range want {
				if _, ok := properties[field]; !ok {
					t.Fatalf("%s missing property %s: %#v", name, field, properties)
				}
			}
			if edit {
				if _, ok := properties["style"]; ok {
					t.Fatal("edit schema exposes style")
				}
			} else {
				if _, ok := properties["images"]; ok {
					t.Fatal("generate schema exposes images")
				}
				if _, ok := properties["mask"]; ok {
					t.Fatal("generate schema exposes mask")
				}
			}
			required, ok := schema["required"].([]string)
			if !ok {
				t.Fatalf("required = %#v", schema["required"])
			}
			if edit {
				if len(required) != 1 || required[0] != "images" {
					t.Fatalf("edit required = %#v", required)
				}
				images := properties["images"].(map[string]any)
				if images["minItems"] != 1 || images["maxItems"] != 16 {
					t.Fatalf("images schema = %#v", images)
				}
			} else if len(required) != 1 || required[0] != "prompt" {
				t.Fatalf("generate required = %#v", required)
			}
			n := properties["n"].(map[string]any)
			if n["minimum"] != 1 || n["maximum"] != 4 {
				t.Fatalf("n schema = %#v", n)
			}
			style := properties["style"]
			if !edit {
				styleMap, ok := style.(map[string]any)
				if !ok || !strings.Contains(strings.ToLower(fmt.Sprint(styleMap["description"])), "model") {
					t.Fatalf("style description is not model-specific: %#v", style)
				}
			}
			encoded, err := json.Marshal(tool)
			if err != nil {
				t.Fatal(err)
			}
			lower := strings.ToLower(string(encoded))
			for _, forbidden := range []string{"dall-e", "dall·e", "gemini", `"enum"`} {
				if strings.Contains(lower, forbidden) {
					t.Fatalf("schema contains %q: %s", forbidden, encoded)
				}
			}
		})
	}
}

func TestImageValidation(t *testing.T) {
	tooManyImages, err := json.Marshal(map[string]any{"model": "fake", "prompt": "a", "images": make([]string, 17)})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, raw string
		edit      bool
		want      string
	}{
		{"empty", `{}`, false, "prompt is required"},
		{"blank", `{"model":"fake","prompt":" "}`, false, "prompt is required"},
		{"bad-json", `bad`, false, "arguments must be valid JSON"},
		{"top-level-array", `[]`, false, "arguments must be a JSON object"},
		{"unknown", `{"model":"fake","prompt":"a","bogus":true}`, false, `unknown argument "bogus"`},
		{"prompt-type", `{"model":"fake","prompt":12}`, false, `argument "prompt" must be a string`},
		{"n-type", `{"model":"fake","prompt":"a","n":"two"}`, false, `argument "n" must be an integer`},
		{"zero-n", `{"model":"fake","prompt":"a","n":0}`, false, "n must be between 1 and 4"},
		{"too-many-n", `{"model":"fake","prompt":"a","n":5}`, false, "n must be between 1 and 4"},
		{"generate-images", `{"model":"fake","prompt":"a","images":[]}`, false, "images is not supported by generate_image"},
		{"generate-mask", `{"model":"fake","prompt":"a","mask":""}`, false, "mask is not supported by generate_image"},
		{"edit-style", `{"model":"fake","prompt":"a","images":["` + unitPNG + `"],"style":"vivid"}`, true, "style is not supported by edit_image"},
		{"edit-empty-images", `{"model":"fake","prompt":"a","images":[]}`, true, "images must contain 1–16"},
		{"edit-too-many-images", string(tooManyImages), true, "images must contain 1–16"},
		{"edit-images-type", `{"model":"fake","prompt":"a","images":"abc"}`, true, `argument "images" must be an array of strings`},
		{"edit-mask-empty", `{"model":"fake","prompt":"a","images":["` + unitPNG + `"],"mask":""}`, true, "mask must be a non-empty"},
		{"local-path", `{"model":"fake","prompt":"a","images":["/etc/passwd"]}`, true, "URLs and local paths are not supported"},
		{"URL", `{"model":"fake","prompt":"a","images":["https://example.com/a.png"]}`, true, "URLs and local paths are not supported"},
		{"bad-base64", `{"model":"fake","prompt":"a","images":["!!!"]}`, true, "must be valid base64"},
		{"bad-data-url", `{"model":"fake","prompt":"a","images":["data:image/png,hello"]}`, true, "must be a base64 data URL"},
		{"empty-data-url", `{"model":"fake","prompt":"a","images":["data:image/png;base64,"]}`, true, "must be a base64 data URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reached := false
			handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				reached = true
				t.Errorf("invalid input reached relay")
			})
			result := callImage(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), json.RawMessage(tc.raw), tc.edit)
			if result == nil || !result.IsError || len(result.Content) != 1 {
				t.Fatalf("result=%+v", result)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if !strings.HasPrefix(text, "[status=400 code=invalid_request]") || !strings.Contains(text, tc.want) {
				t.Fatalf("text = %q, want prefix+%q", text, tc.want)
			}
			if reached {
				t.Fatal("validation failure called the loopback")
			}
			for _, secret := range []string{"/etc/passwd", "https://example.com/a.png"} {
				if strings.Contains(text, secret) {
					t.Fatalf("error echoed caller value %q: %q", secret, text)
				}
			}
		})
	}
}

func TestImageResponseErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"octopus", `{"code":403,"message":"model not supported"}`, 403, "[status=403 code=forbidden] model not supported"},
		{"upstream", `{"error":{"message":"fake upstream error"}}`, 400, "[status=400 code=invalid_request] fake upstream error"},
		{"plain", "fake unavailable", 503, "[status=503 code=unavailable] fake unavailable"},
		{"empty", `{"data":[]}`, 200, "[status=502 code=bad_gateway] image response contained no images"},
		{"malformed", "bad-json", 200, "image response contained no images"},
		{"bad-image", `{"data":[{"b64_json":"!!!"}]}`, 200, "b64_json is not valid base64"},
		{"bad-url", `{"data":[{"url":"file:///etc/passwd"}]}`, 200, "not a valid http(s) image URL"},
		{"no-payload", `{"data":[{}]}`, 200, "neither b64_json nor url"},
		{"upstream-code", `{"error":{"code":"content_policy_violation","message":"blocked by policy"}}`, 400, "upstream_code=content_policy_violation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			result := callImage(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), json.RawMessage(`{"model":"fake","prompt":"a"}`), false)
			if result == nil || !result.IsError || len(result.Content) != 1 {
				t.Fatalf("result = %+v", result)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.want) {
				t.Fatalf("text = %q, want contains %q", text, tc.want)
			}
		})
	}
}

func TestImageCancellation(t *testing.T) {
	for _, cancelCaller := range []bool{false, true} {
		t.Run(map[bool]string{false: "sdk-context", true: "caller-context"}[cancelCaller], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			caller := httptest.NewRequest("POST", "/mcp", nil)
			callCtx := ctx
			if cancelCaller {
				caller = caller.WithContext(ctx)
				callCtx = context.Background()
			}
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cancel()
				<-r.Context().Done()
				w.WriteHeader(499)
			})
			result := callImage(callCtx, handler, caller, json.RawMessage(`{"model":"fake","prompt":"a"}`), false)
			if result == nil || !result.IsError || len(result.Content) != 1 {
				t.Fatalf("result = %+v", result)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, "code=canceled") {
				t.Fatalf("text = %q", text)
			}
		})
	}
}

func TestImageResponseURLIsNotFetched(t *testing.T) {
	var hits atomic.Int32
	fetched := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "must not be fetched", http.StatusInternalServerError)
	}))
	defer fetched.Close()
	imageURL := fetched.URL + "/image.png"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"data":[{"url":%q}]}`, imageURL)
	})
	result := callImage(context.Background(), handler, httptest.NewRequest("POST", "/mcp", nil), json.RawMessage(`{"model":"fake","prompt":"a","response_format":"url"}`), false)
	if result == nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("result = %+v", result)
	}
	if got := result.Content[0].(*mcp.TextContent).Text; got != imageURL {
		t.Fatalf("url text = %q, want %q", got, imageURL)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("image URL was fetched %d time(s)", got)
	}
}
