package relay

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	openaiInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func runForcedResponsesJSONFallback(t *testing.T, status int, body string) (*relayAttempt, *httptest.ResponseRecorder, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	out := &openaiOutbound.ResponseOutbound{}
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:            c,
			inboundType:  inbound.InboundTypeOpenAIResponse,
			inAdapter:    &openaiInbound.ResponseInbound{},
			requestModel: "gpt-5.5",
		},
		outAdapter: out,
	}
	response := &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	err := ra.handleStreamResponseAsNonStream(c.Request.Context(), response, out, 0)
	return ra, rec, err
}

// TestForcedResponsesJSONFallbackBranches keeps the normal non-stream JSON
// fallback working while rejecting a 2xx body that carries an internal error
// and preserving an explicit incomplete terminal instead of fabricating
// completed.
func TestForcedResponsesJSONFallbackBranches(t *testing.T) {
	const completedBody = `{"id":"resp_json_ok","object":"response","created_at":123,"model":"gpt-5.5","status":"completed","output":[{"id":"msg_ok","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`
	const incompleteBody = `{"id":"resp_json_inc","object":"response","created_at":123,"model":"gpt-5.5","status":"incomplete","output":[{"id":"msg_inc","type":"message","role":"assistant","status":"incomplete","content":[{"type":"output_text","text":"partial"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`

	t.Run("normal completed fallback", func(t *testing.T) {
		_, rec, err := runForcedResponsesJSONFallback(t, http.StatusOK, completedBody)
		if err != nil {
			t.Fatalf("normal JSON fallback failed: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		var decoded map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("decode downstream JSON: %v; body=%s", err, rec.Body.String())
		}
		if decoded["status"] != "completed" || !strings.Contains(rec.Body.String(), `"OK"`) {
			t.Fatalf("normal fallback lost completed content: %s", rec.Body.String())
		}
	})

	t.Run("2xx internal error", func(t *testing.T) {
		_, rec, err := runForcedResponsesJSONFallback(t, http.StatusOK, `{"error":{"type":"server_error","code":"upstream_error","message":"upstream boom"}}`)
		if err == nil || !strings.Contains(err.Error(), "upstream boom") {
			t.Fatalf("2xx internal error must fail with upstream detail, got %v", err)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("2xx internal error must not emit completed body: %s", rec.Body.String())
		}
	})

	t.Run("2xx failed status", func(t *testing.T) {
		_, rec, err := runForcedResponsesJSONFallback(t, http.StatusOK, `{"id":"resp_failed","object":"response","status":"failed","error":{"type":"server_error","code":"upstream_error","message":"generation failed"}}`)
		if err == nil || !strings.Contains(err.Error(), "generation failed") {
			t.Fatalf("2xx failed status must fail with upstream detail, got %v", err)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("2xx failed status must not emit completed body: %s", rec.Body.String())
		}
	})

	t.Run("incomplete status stays incomplete", func(t *testing.T) {
		_, rec, err := runForcedResponsesJSONFallback(t, http.StatusOK, incompleteBody)
		if err != nil {
			t.Fatalf("explicit incomplete terminal should not become an internal error: %v", err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("decode incomplete JSON: %v; body=%s", err, rec.Body.String())
		}
		if decoded["status"] != "incomplete" || !strings.Contains(rec.Body.String(), "partial") {
			t.Fatalf("incomplete terminal was misreported as completed: %s", rec.Body.String())
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{"nonterminal in_progress", `{"id":"resp_progress","object":"response","status":"in_progress","output":[]}`},
		{"missing status and output", `{"id":"resp_missing","object":"response"}`},
		{"truncated JSON", `{"id":"resp_trunc","object":"response","status":"completed","output":[`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, rec, err := runForcedResponsesJSONFallback(t, http.StatusOK, tc.body)
			if err == nil {
				t.Fatalf("incomplete JSON fallback %q must fail", tc.name)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("incomplete JSON fallback %q must not emit completed body: %s", tc.name, rec.Body.String())
			}
		})
	}
}
