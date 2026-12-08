package mcpserver

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func toolResultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || !result.IsError || len(result.Content) != 1 {
		t.Fatalf("result = %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content type = %T", result.Content[0])
	}
	return text.Text
}

func TestToolErrorStableCodes(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{400, "[status=400 code=invalid_request] invalid request"},
		{401, "[status=401 code=unauthorized] authentication failed"},
		{402, "[status=402 code=payment_required] payment required"},
		{403, "[status=403 code=forbidden] request forbidden"},
		{404, "[status=404 code=not_found] resource not found"},
		{405, "[status=405 code=method_not_allowed] method not allowed"},
		{408, "[status=408 code=timeout] request timed out"},
		{409, "[status=409 code=conflict] request conflict"},
		{413, "[status=413 code=payload_too_large] request payload is too large"},
		{415, "[status=415 code=unsupported_media_type] unsupported media type"},
		{422, "[status=422 code=invalid_request] invalid request"},
		{429, "[status=429 code=rate_limited] rate limited"},
		{499, "[status=499 code=canceled] request canceled by client"},
		{500, "[status=500 code=internal_error] internal error"},
		{502, "[status=502 code=bad_gateway] upstream returned an invalid response"},
		{503, "[status=503 code=unavailable] service temporarily unavailable"},
		{504, "[status=504 code=gateway_timeout] upstream request timed out"},
		{599, "[status=599 code=upstream_error] upstream request failed"},
		{0, "[status=502 code=bad_gateway] upstream returned an invalid response"},
		{302, "[status=502 code=bad_gateway] upstream returned an invalid response"},
	} {
		got := toolResultText(t, toolError(tc.status, ""))
		if got != tc.want {
			t.Fatalf("toolError(%d) = %q, want %q", tc.status, got, tc.want)
		}
	}
	got := toolResultText(t, toolError(400, "prompt is required"))
	if got != "[status=400 code=invalid_request] prompt is required" {
		t.Fatalf("message text = %q", got)
	}
}

func TestToolErrorMessageSanitization(t *testing.T) {
	message := "line1\nline2\t\x00  many   spaces \r\n" + strings.Repeat("x", 2000)
	text := toolResultText(t, toolError(400, message))
	if strings.ContainsAny(text, "\r\n\t\x00") {
		t.Fatalf("control characters survived: %q", text)
	}
	if !strings.Contains(text, "line1 line2 many spaces") {
		t.Fatalf("whitespace not collapsed: %q", text)
	}
	limit := len([]rune("[status=400 code=invalid_request] ")) + maxToolMessageRunes + 2
	if len([]rune(text)) > limit {
		t.Fatalf("text length = %d, limit = %d", len([]rune(text)), limit)
	}
	if !strings.HasSuffix(text, "…") {
		t.Fatalf("long message was not truncated with an ellipsis: %q", text)
	}
}

func TestUpstreamToolErrorPreservesCodes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		payload string
		want    []string
		absent  []string
	}{
		{
			name: "octopus-numeric-code", status: 403,
			payload: `{"code":403,"message":"model not supported"}`,
			want:    []string{"[status=403 code=forbidden] model not supported"},
			absent:  []string{"upstream_code"},
		},
		{
			name: "nested-error", status: 400,
			payload: `{"error":{"message":"fake upstream error"}}`,
			want:    []string{"[status=400 code=invalid_request] fake upstream error"},
			absent:  []string{"upstream_code"},
		},
		{
			name: "error-string", status: 502,
			payload: `{"error":"bad gateway text"}`,
			want:    []string{"[status=502 code=bad_gateway] bad gateway text"},
		},
		{
			name: "detail", status: 422,
			payload: `{"detail":"detail message"}`,
			want:    []string{"[status=422 code=invalid_request] detail message"},
		},
		{
			name: "string-code", status: 401,
			payload: `{"error":{"code":"invalid_api_key","message":"bad key"}}`,
			want:    []string{"[status=401 code=unauthorized upstream_code=invalid_api_key] bad key"},
		},
		{
			name: "type-as-code", status: 429,
			payload: `{"error":{"type":"rate_limit_error","message":"slow down"}}`,
			want:    []string{"[status=429 code=rate_limited upstream_code=rate_limit_error] slow down"},
		},
		{
			name: "distinct-numeric-code", status: 400,
			payload: `{"error":{"code":422,"message":"unprocessable"}}`,
			want:    []string{"[status=400 code=invalid_request upstream_code=422] unprocessable"},
		},
		{
			name: "redundant-numeric-code", status: 429,
			payload: `{"code":429,"message":"too many"}`,
			want:    []string{"[status=429 code=rate_limited] too many"},
			absent:  []string{"upstream_code"},
		},
		{
			name: "plain-text", status: 503,
			payload: "service temporarily unavailable, please retry",
			want:    []string{"[status=503 code=unavailable] service temporarily unavailable, please retry"},
		},
		{
			name: "empty-payload", status: 500,
			payload: "",
			want:    []string{"[status=500 code=internal_error] internal error"},
		},
		{
			name: "malformed-json", status: 502,
			payload: `{"error":`,
			want:    []string{"[status=502 code=bad_gateway] upstream returned an invalid response"},
			absent:  []string{`{"error":`},
		},
		{
			name: "html-fallback", status: 502,
			payload: "<html>\n<body>oops</body>\n</html>",
			want:    []string{"[status=502 code=bad_gateway] upstream returned an invalid response"},
			absent:  []string{"<html>", "oops"},
		},
		{
			name: "stack-trace", status: 500,
			payload: "panic: runtime error: invalid memory address\n\ngoroutine 1 [running]:\nmain.handler()\n\t/app/main.go:42 +0x1d",
			want:    []string{"[status=500 code=internal_error] internal error"},
			absent:  []string{"panic:", "goroutine", "/app/main.go:42", "runtime."},
		},
		{
			name: "structured-html-message", status: 502,
			payload: `{"error":{"code":"bad_html","message":"<html><body>oops</body></html>"}}`,
			want:    []string{"[status=502 code=bad_gateway upstream_code=bad_html] upstream returned an invalid response"},
			absent:  []string{"<html>", "oops"},
		},
		{
			name: "structured-stack-message", status: 500,
			payload: `{"message":"panic: boom\nmain.go:1"}`,
			want:    []string{"[status=500 code=internal_error] internal error"},
			absent:  []string{"panic:", "main.go:1"},
		},
		{
			name: "plain-safe", status: 503,
			payload: "temporary upstream refusal: try again later",
			want:    []string{"temporary upstream refusal: try again later"},
		},
		{
			name: "whitespace-message", status: 400,
			payload: `{"message":"  spaced \n value  "}`,
			want:    []string{"] spaced value"},
		},
		{
			name: "non-integer-numeric-code", status: 400,
			payload: `{"error":{"code":4.5,"message":"x"}}`,
			want:    []string{"[status=400 code=invalid_request] x"},
			absent:  []string{"upstream_code"},
		},
		{
			name: "unsafe-code", status: 400,
			payload: `{"error":{"code":"Bad Code<script>","message":"x"}}`,
			want:    []string{"upstream_code=badcodescript"},
		},
		{
			name: "out-of-range-status", status: 0,
			payload: `{"message":"x"}`,
			want:    []string{"[status=502 code=bad_gateway] x"},
		},
		{
			name: "non-string-message", status: 400,
			payload: `{"message":123}`,
			want:    []string{"[status=400 code=invalid_request] invalid request"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := toolResultText(t, upstreamToolError(tc.status, []byte(tc.payload)))
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("text = %q, want contains %q", text, want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(text, absent) {
					t.Fatalf("text = %q, must not contain %q", text, absent)
				}
			}
			if strings.ContainsAny(text, "\r\n\t\x00") {
				t.Fatalf("control characters survived: %q", text)
			}
		})
	}
}

func TestUpstreamToolErrorBoundsHugeBody(t *testing.T) {
	text := toolResultText(t, upstreamToolError(500, []byte(strings.Repeat("a", 200000))))
	limit := len([]rune("[status=500 code=internal_error] ")) + maxToolMessageRunes + 2
	if len([]rune(text)) > limit {
		t.Fatalf("text length = %d, limit = %d", len([]rune(text)), limit)
	}
	if !strings.HasPrefix(text, "[status=500 code=internal_error] ") {
		t.Fatalf("text = %q", text)
	}
	if strings.Contains(text, "aaaa") {
		t.Fatalf("huge plaintext body was echoed: %q", text)
	}
}
