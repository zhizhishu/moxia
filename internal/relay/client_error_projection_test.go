package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

func TestClientErrorProjectionModes(t *testing.T) {
	setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorCustom, "please contact support")
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorStatusPass, "false")
	bad := newUpstreamError(400, []byte(`{"error":{"type":"invalid_request_error","message":"bad parameter"}}`))
	policy := newUpstreamError(403, []byte(`{"error":{"code":"cyber_policy","message":"request declined"}}`))
	long := newUpstreamError(400, []byte(`{"error":{"code":"context_length_exceeded","message":"secret limit"}}`))
	stream := &upstreamStreamFrameError{payload: `{"error":{"code":"invalid_value","message":"bad field"}}`}
	local := &localRelayError{status: 503, code: "moxia_no_available_channel", message: "local cyber_policy", cause: policy}
	for _, mode := range []string{"moxia_standard", "custom_message", "redacted_upstream"} {
		setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, mode)
		for _, tc := range []struct {
			err      error
			status   int
			template string
			detail   string
		}{
			{local, 503, publicFailureMessage, ""},
			{policy, 403, "request rejected by content policy", "request declined"},
			{bad, 400, "upstream rejected this request as invalid", "bad parameter"},
			{long, 400, "prompt is too long", ""},
			{newUpstreamError(503, []byte("secret server detail")), 503, publicFailureMessage, ""},
			{stream, 400, "upstream rejected this request as invalid", "bad field"},
			{errors.New("upstream stream ended without internal response"), 503, publicFailureMessage, ""},
		} {
			status, _, code, msg := relayErrorResponseFor(tc.err, clientErrorScope{RequestModel: "public"})
			want := tc.template
			if mode == "custom_message" && upstreamErrorOf(tc.err) != nil && tc.err != local && tc.status == 503 {
				want = "please contact support"
			} else if tc.detail != "" {
				want = tc.detail
			}
			if status != tc.status || code == "" || !strings.Contains(msg, want) || strings.Contains(msg, "secret") {
				t.Errorf("%s %v: got %d %s %q, want %d %q", mode, tc.err, status, code, msg, tc.status, want)
			}
		}
	}
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorStatusPass, "true")
	if _, _, msg := relayErrorResponse(long); !strings.Contains(msg, "prompt is too long") || strings.Contains(msg, "secret limit") {
		t.Fatalf("context detail must remain private: %q", msg)
	}
	if status, code, _ := relayErrorResponse(context.Canceled); status != 499 || code != "moxia_client_canceled" {
		t.Fatalf("client abort: %d %s", status, code)
	}
	if status, code, _ := relayErrorResponse(errors.New("private route")); status != 503 || code != publicFailureCode {
		t.Fatalf("no channel: %d %s", status, code)
	}
}

func TestUnifiedHTTPErrorProjectionBoundaries(t *testing.T) {
	setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, dbmodel.UpstreamErrorBodyModeUnified)
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorStatusPass, "false")
	scope := clientErrorScope{RequestModel: "public", Terms: []string{"hidden-model"}, RequestID: "9001"}
	const invalid = "invalid_request_error"
	const invalidMessage = "upstream rejected this request as invalid"
	for _, tc := range []struct {
		name, body string
		http, want int
		code, msg  string
	}{
		{"unmarked bad request", `{"error":{"message":"model not found"}}`, 400, 400, invalid, "model not found"},
		{"policy in prose only", `{"error":{"message":"mentions cyber_policy"}}`, 400, 400, invalid, "mentions cyber_policy"},
		{"unmarked validation", `{"error":{"message":"height must be even for hidden-model"}}`, 422, 422, invalid, "height must be even for public"},
		{"private diagnostic", "internal dump from backend 7", 422, 422, invalid, invalidMessage},
		{"credential in message", `{"error":{"message":"bad parameter; password=example"}}`, 400, 400, invalid, invalidMessage},
		{"context", `{"error":{"code":"context_length_exceeded"}}`, 400, 400, "context_length_exceeded", "prompt is too long: the request exceeds this model's context window; reduce the input and retry"},
		{"structured policy", `{"error":{"code":"content_policy_violation","message":"not allowed"}}`, 403, 403, "content_policy_violation", "not allowed"},
		{"structured context 413", `{"error":{"code":"context_length_exceeded","message":"private limit"}}`, 413, 413, "context_length_exceeded", "prompt is too long: the request exceeds this model's context window; reduce the input and retry"},
		{"unstructured 413 mentions context", `{"error":{"message":"context_length_exceeded"}}`, 413, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
		{"supplier 503 mentions context", `{"error":{"code":"context_length_exceeded","message":"private limit"}}`, 503, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
		{"unstructured forbidden", `{"error":{"message":"invalid_value; cyber_policy"}}`, 403, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
		{"credential unavailable", `{"error":{"type":"invalid_request_error"}}`, 402, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
		{"structured model unavailable", `{"error":{"type":"invalid_request_error","code":"model_not_found"}}`, 400, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
		{"supplier overloaded", `{"error":{"message":"temporarily overloaded"}}`, 422, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
		{"supplier not found", `{"error":{"type":"invalid_request_error"}}`, 404, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newUpstreamError(tc.http, []byte(tc.body))
			status, typ, code, msg := relayErrorResponseFor(up, scope)
			wantType := invalid
			if tc.want == http.StatusServiceUnavailable {
				wantType = "server_error"
			}
			if status != tc.want || typ != wantType || code != tc.code || msg != tc.msg {
				t.Fatalf("public = (%d, %q, %q, %q), want (%d, %q, %q, %q)", status, typ, code, msg, tc.want, wantType, tc.code, tc.msg)
			}
			if up.statusCode != tc.http || up.Body() != tc.body {
				t.Fatal("public projection modified the administrator's original HTTP evidence")
			}
		})
	}
}

func TestHTTPValidationDetailUsesCredentialShapeBeforeAuditRedaction(t *testing.T) {
	setupRelayErrorDB(t)
	const prefix = "width must be even; sample "
	const masked = prefix + "[redacted]"
	const fallback = "upstream rejected this request as invalid"
	for _, mode := range []string{dbmodel.UpstreamErrorBodyModeUnified, "redacted_upstream"} {
		setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, mode)
		for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
			for _, tc := range []struct{ name, message, want, audit string }{
				{"credential", prefix + "sk-example-not-a-key", fallback, masked},
				{"cloud access key shape", prefix + "AKIA0000000000000000", fallback, masked},
				{"temporary cloud access key shape", prefix + "ASIA0000000000000000", fallback, masked},
				{"JWT shape", prefix + "eyJmaWN0aW9uYWwifQ.c2FtcGxl.signature", fallback, masked},
				{"long hex shape", prefix + "0123456789abcdef0123456789abcdef", fallback, masked},
				{"credential query", prefix + "mode?sig=example-only&size=2", fallback, prefix + "mode?sig=***&size=2"},
				{"literal placeholder", masked, masked, masked},
				{"short hex parameter", prefix + "0123456789abcdef", prefix + "0123456789abcdef", prefix + "0123456789abcdef"},
				{"ordinary parameter with whitespace", "  width  must be even ", "width must be even", "width must be even"},
			} {
				t.Run(fmt.Sprintf("%s/%d/%s", mode, status, tc.name), func(t *testing.T) {
					body, err := json.Marshal(gin.H{"error": gin.H{"type": "invalid_request_error", "code": "invalid_value", "message": tc.message}})
					if err != nil {
						t.Fatal(err)
					}
					up := newUpstreamError(status, body)
					got, typ, code, msg := relayErrorResponseFor(up, clientErrorScope{})
					if got != status || typ != "invalid_request_error" || code != "invalid_value" || msg != tc.want {
						t.Fatalf("public = (%d, %q, %q, %q), want (%d, invalid_request_error, invalid_value, %q)", got, typ, code, msg, status, tc.want)
					}
					// The synthetic credential shapes can have identical audit
					// text to a literal placeholder, without being equivalent
					// public validation details.
					audit := auditErrorMessage(up)
					if !strings.Contains(audit, tc.audit) || (tc.want == fallback && strings.Contains(audit, tc.message)) {
						t.Fatal("audit must retain the diagnostic with the credential removed")
					}
				})
			}
		}
	}
}

func TestUnifiedGenericRequestTypeWithCapacityEvidence(t *testing.T) {
	setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, dbmodel.UpstreamErrorBodyModeUnified)
	scope := clientErrorScope{RequestModel: "public", RequestID: "9002"}
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		for _, tc := range []struct {
			name, body string
			want       int
			code, msg  string
		}{
			{"capacity code", `{"error":{"type":"invalid_request_error","code":"overloaded_error","message":"internal detail"}}`, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
			{"capacity message", `{"error":{"type":"invalid_request_error","message":"server is overloaded"}}`, 503, publicFailureCode, publicFailureMessageFor(scope.RequestID)},
			{"specific parameter code", `{"error":{"type":"invalid_request_error","code":"invalid_value","message":"server is overloaded"}}`, status, "invalid_value", "server is overloaded"},
			{"specific parameter message", `{"error":{"type":"invalid_request_error","message":"invalid parameter: capacity must be an integer"}}`, status, "invalid_request_error", "invalid parameter: capacity must be an integer"},
			{"incidental capacity field", `{"error":{"type":"invalid_request_error","message":"unknown field: capacity"}}`, status, "invalid_request_error", "unknown field: capacity"},
		} {
			t.Run(fmt.Sprintf("%d/%s", status, tc.name), func(t *testing.T) {
				up := newUpstreamError(status, []byte(tc.body))
				got, typ, code, msg := relayErrorResponseFor(up, scope)
				wantType := "invalid_request_error"
				if tc.want == http.StatusServiceUnavailable {
					wantType = "server_error"
				}
				if got != tc.want || typ != wantType || code != tc.code || msg != tc.msg {
					t.Fatalf("public = (%d, %q, %q, %q), want (%d, %q, %q, %q)", got, typ, code, msg, tc.want, wantType, tc.code, tc.msg)
				}
			})
		}
	}
}

func TestUnifiedCapacityFieldIsNotSupplierOverload(t *testing.T) {
	setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, dbmodel.UpstreamErrorBodyModeUnified)
	scope := clientErrorScope{RequestID: "9003"}
	for _, original := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		for _, withType := range []bool{false, true} {
			for _, tc := range []struct {
				message string
				want    int
			}{
				{"unknown field: capacity", original},
				{"unknown parameter: capacity", original},
				{"unknown field: capacity; server is overloaded", original},
				{"upstream is at capacity", http.StatusServiceUnavailable},
			} {
				t.Run(fmt.Sprintf("%d/type=%t/%s", original, withType, tc.message), func(t *testing.T) {
					detail := map[string]string{"message": tc.message}
					if withType {
						detail["type"] = "invalid_request_error"
					}
					body, err := json.Marshal(gin.H{"error": detail})
					if err != nil {
						t.Fatal(err)
					}
					status, typ, code, msg := relayErrorResponseFor(newUpstreamError(original, body), scope)
					wantType, wantCode, wantMsg := "invalid_request_error", "invalid_request_error", tc.message
					if tc.want == http.StatusServiceUnavailable {
						wantType, wantCode, wantMsg = "server_error", publicFailureCode, publicFailureMessageFor(scope.RequestID)
					}
					if status != tc.want || typ != wantType || code != wantCode || msg != wantMsg {
						t.Fatalf("public = (%d, %q, %q, %q), want (%d, %q, %q, %q)", status, typ, code, msg, tc.want, wantType, wantCode, wantMsg)
					}
				})
			}
		}
	}
}

func TestClientErrorScopePreservesAliasAndTermOrder(t *testing.T) {
	route := &dbmodel.Channel{
		Name: "private lane", BaseUrls: []dbmodel.BaseUrl{{URL: "https://pool.example.invalid/v1"}},
		ModelMapping: map[string]string{"openai/public": "hidden", "other": "hidden pro"},
	}
	terms := appendAttemptTerms(nil, route, "openai/public", "other")
	s := clientErrorScope{RequestModel: "openai/public", Terms: terms}
	before := slices.Clone(terms)
	got, ok := sanitizeClientErrorText("private lane hidden pro hidden other openai/public pool.example.invalid", s)
	if !ok || got != "openai/public openai/public openai/public openai/public" || !slices.Equal(before, terms) {
		t.Fatalf("alias projection %q, terms %#v", got, terms)
	}
	for _, good := range []string{"metadata", "amusement", "hidden-2", "metadata.amusement", "openai/public."} {
		if got, ok := sanitizeClientErrorText(good, s); !ok || got != good {
			t.Errorf("false positive: %q -> %q", good, got)
		}
	}
	for _, bad := range []string{"META", "muse", "gpt-4", "vendor/claude-3", "upstream_vertex_error", "grok2"} {
		if got, ok := sanitizeClientErrorText(bad, s); ok || got != "" {
			t.Errorf("unmatched vendor: %q", got)
		}
	}
	if got, _ := sanitizeClientErrorText(strings.Repeat("字", 600), s); len([]rune(got)) != 512 {
		t.Fatal("rune cap")
	}
}

func TestClientErrorLeakCorpus(t *testing.T) {
	setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, "redacted_upstream")
	const key = "sk-AUDIT-EXAMPLE-0000"
	s := clientErrorScope{
		RequestModel: "public", Secrets: []string{key},
		Terms: []string{"internal-model", privateRouteTerm + "private-route"},
	}
	cases := []string{
		"failed to transform stream event: invalid field",
		"anthropic stream error: invalid text",
		"upstream stream failed: missing field",
		"responses stream failed: invalid parameter",
		"invalid parameter for internal-model",
		"private-route error: quota", "dial tcp 192.0.2.1:443: timeout",
		"read tcp [2001:db8::1]:23: connection refused",
		"bad endpoint https://example.invalid/v1", "lookup pool.example.invalid",
		// B01：带凭据形状的上游原文在管理员证据里会被遮蔽，所以这里用不含密钥的形状
		// （带 key 的审计断言在 admin_redaction_b01_test.go 里单独钉）。
		"unauthorized upstream key", "bad key sk-X", "Bearer abcd",
		"OpenAI request failed", "Anthropic over limit", "Claude not available",
		"GPT-5 unavailable", "Gemini error", "Google request", "Vertex backend",
		"Bedrock transport", "Azure deployment", "DeepSeek quota", "Qwen pool",
		"Kimi not found", "Moonshot model", "Zhipu invalid input", "GLM-5 failed",
		"xAI field", "Grok model", "Meta quota", "Llama 3", "Muse api",
		"Mistral error", "OpenRouter invalid text", "Baidu failure", "volc issue",
	}
	for i, reason := range cases {
		payload, _ := json.Marshal(gin.H{"error": gin.H{"type": "invalid_request_error", "code": "vertex_error", "message": reason}})
		err := newUpstreamError(http.StatusBadRequest, payload)
		status, typ, code, msg := relayErrorResponseFor(err, s)
		if status != 400 || typ != "invalid_request_error" || code != typ || msg == "" {
			t.Fatalf("case %d: %d %s %s %q", i, status, typ, code, msg)
		}
		if err.Body() != string(payload) || !strings.Contains(auditErrorMessage(err), reason) || failureEvidenceFromError(err, 0, false, false).Message != reason {
			t.Fatalf("case %d: admin evidence changed", i)
		}
		for _, proto := range []inbound.InboundType{inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse, inbound.InboundTypeAnthropic, inbound.InboundTypeGemini} {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			writeRelayErrorPreStream(c, proto, status, typ, code, msg)
			wire := rec.Body.String()
			if rec.Code != status || !json.Valid(rec.Body.Bytes()) || clientVendor.MatchString(wire) {
				t.Fatalf("case %d, protocol %v: %s", i, proto, wire)
			}
			for _, leak := range []string{"internal-model", "private-route", "example.invalid", "192.0.2.", "2001:db8", "sk-", "Bearer abcd", "failed to transform", "stream failed:", "stream error:"} {
				if strings.Contains(wire, leak) {
					t.Fatalf("case %d, protocol %v: leaked %q in %s", i, proto, leak, wire)
				}
			}
		}
	}
}

func TestPublicStreamAndRealtimeErrorFrames(t *testing.T) {
	s := clientErrorScope{RequestModel: "public", Terms: []string{"hidden-model"}}
	detail := `{"type":"vertex_error","code":"claude_error","message":"invalid field for hidden-model","detail":"private-route"}`
	terminal := fmt.Sprintf(`{"type":"response.failed","response":{"id":"resp_original","model":"hidden-model","error":%s}}`, detail)
	frame := string(bytes.Join(sanitizeResponsesFailedFrameLines([]byte(terminal), s), nil))
	if !strings.Contains(frame, `"id":"resp_original"`) || !strings.Contains(frame, `"model":"public"`) {
		t.Fatal(frame)
	}
	ws := string(safeRealtimeErrorEvent([]byte(`{"type":"error","event_id":"evt_1","error":`+detail+`}`), s))
	for _, got := range []string{frame, ws} {
		if !strings.Contains(got, "invalid field for public") || strings.Contains(got, "hidden-model") || strings.Contains(got, "private-route") || clientVendor.MatchString(got) {
			t.Fatal(got)
		}
	}
	broken := string(bytes.Join(sanitizeResponsesFailedFrameLines([]byte(`{"broken":"private-route"`), s), nil))
	if !strings.Contains(broken, `"type":"response.failed"`) || strings.Contains(broken, "private-route") {
		t.Fatal(broken)
	}
}

func TestSafeDownstreamContentType(t *testing.T) {
	for raw, want := range map[string]string{
		"application/json": "application/json",
		"Application/JSON; charset=utf-8; vendor=test": "application/json; charset=utf-8",
		"text/event-stream; x-source=edge":             "text/event-stream",
		"text/plain":                                   "text/plain",
		"application/x-ndjson":                         "application/x-ndjson",
		"application/octet-stream":                     "application/octet-stream",
		"image/png; name=a":                            "image/png",
		"audio/ogg":                                    "audio/ogg",
		"video/mp4":                                    "video/mp4",
		"application/problem+json":                     "application/json",
		"application/vnd.example":                      "application/json",
		"application/x-amz-json-1.1":                   "application/json",
		"text/html":                                    "text/plain",
		"application/xml":                              "application/octet-stream",
		"bad media":                                    "application/octet-stream",
		"":                                             "application/octet-stream",
	} {
		if got := safeDownstreamContentType(raw); got != want {
			t.Errorf("%q => %q, want %q", raw, got, want)
		}
	}
}
