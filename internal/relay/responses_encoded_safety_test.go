package relay

import (
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func encodedLargeDeltaText(n int) string {
	b := make([]byte, n)
	var x uint32 = 2463534242
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte('a' + x%26)
	}
	return string(b)
}

func TestResponsesEncodedSSEUpstreamErrorUsesUnifiedProjection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	for _, encoding := range []string{"gzip", "deflate", "br", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			upstreamBody := sseDataLines(
				`{"type":"response.created","sequence_number":0,"response":{"id":"resp_enc_err","object":"response","created_at":123,"model":"enc-model","status":"in_progress","output":[]}}`,
				`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_enc_err","output_index":0,"content_index":0,"delta":"partial"}`,
				`{"type":"response.failed","response":{"id":"resp_enc_err","status":"failed","error":{"code":"server_error","message":"SECRET-UPSTREAM-DETAIL"}}}`,
			)
			rec, _, _ := runEncodedResponsesSSE(t, ctx, encoding, upstreamBody)
			decoded := decodeResponsesTestBody(t, encoding, rec.Body.Bytes())
			if strings.Contains(decoded, "SECRET-UPSTREAM-DETAIL") {
				t.Fatalf("encoded stream leaked raw upstream error: %s", decoded)
			}
			if strings.Count(decoded, `"type":"response.failed"`) != 1 || !strings.Contains(decoded, "upstream_error") {
				t.Fatalf("expected one unified failure frame: %s", decoded)
			}
			if strings.Contains(decoded, `"type":"response.completed"`) || strings.Contains(decoded, `"status":"completed"`) {
				t.Fatalf("failed stream must not look completed: %s", decoded)
			}
		})
	}
}

func TestResponsesEncodedSSEProjectionFallsBackToProjectedDecodedEvents(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_enc_proj","object":"response","created_at":123,"model":"enc-model","status":"in_progress","output":[],"service_tier":"priority","system_fingerprint":"fp_up"}}`,
		`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_enc_proj","output_index":0,"content_index":0,"delta":"Hello"}`,
		`{"type":"response.completed","sequence_number":2,"response":{"id":"resp_enc_proj","object":"response","created_at":123,"model":"enc-model","status":"completed","output":[{"id":"msg_enc_proj","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3},"service_tier":"priority","system_fingerprint":"fp_up"}}`,
	)
	rec, _, _ := runEncodedResponsesSSE(t, ctx, "gzip", upstreamBody)
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("projected fallback must drop Content-Encoding, got %q", got)
	}
	body := rec.Body.String()
	if strings.Contains(body, "service_tier") || strings.Contains(body, "system_fingerprint") {
		t.Fatalf("projected fallback kept cleared identity fields: %s", body)
	}
	if !strings.Contains(body, `"type":"response.completed"`) || !strings.Contains(body, `"text":"Hello"`) {
		t.Fatalf("projected fallback lost events: %s", body)
	}
}

func TestResponsesEncodedSSELargeMidStreamErrorAbortsWithoutLeak(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	large := encodedLargeDeltaText(64 * 1024)
	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_enc_big_err","object":"response","created_at":123,"model":"enc-model","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_enc_big","output_index":0,"content_index":0,"delta":"`+large+`"}`,
		`{"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_enc_big","output_index":0,"content_index":0,"delta":"`+large+`"}`,
		`{"type":"response.failed","response":{"id":"resp_enc_big_err","status":"failed","error":{"code":"server_error","message":"SECRET-UPSTREAM-DETAIL"}}}`,
	)
	rec, _, _ := runEncodedResponsesSSE(t, ctx, "gzip", upstreamBody)
	raw := rec.Body.Bytes()
	if len(raw) == 0 {
		t.Fatal("expected safe raw prefix to have been flushed before the mid-stream error")
	}
	if bytes.Contains(raw, []byte("SECRET-UPSTREAM-DETAIL")) {
		t.Fatal("raw upstream error detail leaked into downstream bytes")
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err == nil {
		decoded, readErr := io.ReadAll(zr)
		_ = zr.Close()
		if readErr == nil {
			if strings.Contains(string(decoded), "SECRET-UPSTREAM-DETAIL") || strings.Contains(string(decoded), `"type":"response.completed"`) {
				t.Fatalf("mid-stream abort must not look complete or leak: %s", decoded)
			}
		} else if strings.Contains(string(decoded), "SECRET-UPSTREAM-DETAIL") {
			t.Fatalf("mid-stream abort leaked partial error: %s", decoded)
		}
	}
}

func TestResponsesEncodedSSEBrDeflateMidStreamTruncationAbortsSafely(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	large := encodedLargeDeltaText(64 * 1024)
	for _, encoding := range []string{"deflate", "br"} {
		t.Run(encoding, func(t *testing.T) {
			upstreamBody := sseDataLines(
				`{"type":"response.created","sequence_number":0,"response":{"id":"resp_enc_trunc","object":"response","created_at":123,"model":"enc-model","status":"in_progress","output":[]}}`,
				`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_enc_trunc","output_index":0,"content_index":0,"delta":"`+large+`"}`,
				`{"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_enc_trunc","output_index":0,"content_index":0,"delta":"`+large+`"}`,
			)
			rec, _, _ := runEncodedResponsesSSE(t, ctx, encoding, upstreamBody)
			raw := rec.Body.Bytes()
			if len(raw) == 0 {
				t.Fatal("expected raw prefix to have been flushed before truncation")
			}
			r, err := newEncodedResponseDecoder(bytes.NewReader(raw), encoding)
			if err == nil {
				decoded, readErr := io.ReadAll(r)
				_ = r.Close()
				if readErr == nil {
					if strings.Contains(string(decoded), `"type":"response.completed"`) || strings.Contains(string(decoded), `"type":"response.failed"`) {
						t.Fatalf("truncated br/deflate stream must not fake a terminal: %s", decoded)
					}
				}
			}
		})
	}
}
