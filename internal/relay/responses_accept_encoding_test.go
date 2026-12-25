package relay

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const encodedResponsesClientAE = "gzip, deflate, br, zstd"

func encodeResponsesTestBody(t *testing.T, encoding string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser
	var err error
	switch encoding {
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "deflate":
		w, err = flate.NewWriter(&buf, flate.DefaultCompression)
	case "br":
		w = brotli.NewWriter(&buf)
	case "zstd":
		w, err = zstd.NewWriter(&buf)
	default:
		t.Fatalf("unsupported test encoding %q", encoding)
	}
	if err != nil {
		t.Fatalf("new %s writer: %v", encoding, err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatalf("write %s body: %v", encoding, err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close %s body: %v", encoding, err)
	}
	return buf.Bytes()
}

func nativeResponsesCompletedSSE(text string) string {
	return sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_enc","object":"response","created_at":123,"model":"enc-model","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_enc","type":"message","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":2,"item_id":"msg_enc","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_enc","output_index":0,"content_index":0,"delta":"`+text+`"}`,
		`{"type":"response.output_text.done","sequence_number":4,"item_id":"msg_enc","output_index":0,"content_index":0,"text":"`+text+`"}`,
		`{"type":"response.content_part.done","sequence_number":5,"item_id":"msg_enc","output_index":0,"content_index":0,"part":{"type":"output_text","text":"`+text+`","annotations":[]}}`,
		`{"type":"response.output_item.done","sequence_number":6,"output_index":0,"item":{"id":"msg_enc","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"`+text+`","annotations":[]}]}}`,
		`{"type":"response.completed","sequence_number":7,"response":{"id":"resp_enc","object":"response","created_at":123,"model":"enc-model","status":"completed","output":[{"id":"msg_enc","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"`+text+`","annotations":[]}]}],"usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`,
	) + sseDataLines("[DONE]")
}

func runEncodedResponsesSSE(t *testing.T, ctx context.Context, encoding, upstreamBody string) (*httptest.ResponseRecorder, string, []byte) {
	t.Helper()
	compressed := encodeResponsesTestBody(t, encoding, []byte(upstreamBody))
	var upstreamAE string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamAE = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", encoding)
		w.Header().Set("Content-Length", strconv.Itoa(len(compressed)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(compressed)
	}))
	t.Cleanup(upstream.Close)
	balancer.ResetRuntimeTelemetry()
	channel := dbmodel.Channel{
		Name:     "encoded-sse-" + encoding + "-" + strings.ReplaceAll(t.Name(), "/", "-"),
		Type:     outbound.OutboundTypeOpenAIResponse,
		Enabled:  true,
		Model:    "enc-model",
		Priority: 1,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "encoded-sse-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	balancer.ResetChannel(channel.ID)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"enc-model","stream":true,"input":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", encodedResponsesClientAE)
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeOpenAIResponse, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	return rec, upstreamAE, compressed
}

func TestResponsesPassthroughForwardsClientAcceptEncoding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", transparentProbeUA)
	c.Request.Header.Set("Originator", transparentProbeOrg)
	c.Request.Header.Set("Accept-Encoding", encodedResponsesClientAE)
	channel := &dbmodel.Channel{
		Type:  outbound.OutboundTypeOpenAIResponse,
		Cloak: dbmodel.ChannelCloak{Mode: "auto"},
		CustomHeader: []dbmodel.CustomHeader{
			{HeaderKey: "Accept-Encoding", HeaderValue: "identity"},
		},
	}
	upstreamReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
	ra := &relayAttempt{
		relayRequest: &relayRequest{
			c:               c,
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
		},
		channel: channel,
	}
	ra.copyHeaders(upstreamReq)
	if got := upstreamReq.Header.Values("Accept-Encoding"); len(got) != 1 || got[0] != encodedResponsesClientAE {
		t.Fatalf("Responses passthrough Accept-Encoding = %v, want client original %q", got, encodedResponsesClientAE)
	}

	chatCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	chatCtx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	chatCtx.Request.Header.Set("User-Agent", transparentProbeUA)
	chatCtx.Request.Header.Set("Originator", transparentProbeOrg)
	chatCtx.Request.Header.Set("Accept-Encoding", encodedResponsesClientAE)
	chatReq := httptest.NewRequest(http.MethodPost, "https://upstream.example/v1/responses", nil)
	chatRA := &relayAttempt{
		relayRequest: &relayRequest{
			c:               chatCtx,
			inboundType:     inbound.InboundTypeOpenAIChat,
			internalRequest: &transformermodel.InternalLLMRequest{Model: "gpt-5.6-sol"},
		},
		channel: channel,
	}
	chatRA.copyHeaders(chatReq)
	if got := chatReq.Header.Get("Accept-Encoding"); got != "" {
		t.Fatalf("non-passthrough Accept-Encoding must stay stripped, got %q", got)
	}
}

func TestResponsesCompressedSSEDecodesEventsUsageAndHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, encoding := range []string{"gzip", "deflate", "br", "zstd"} {
		t.Run(encoding, func(t *testing.T) {
			ctx := setupRelayErrorDB(t)
			upstreamBody := nativeResponsesCompletedSSE("Hello")
			rec, upstreamAE, compressed := runEncodedResponsesSSE(t, ctx, encoding, upstreamBody)
			if upstreamAE != encodedResponsesClientAE {
				t.Fatalf("upstream Accept-Encoding = %q, want %q", upstreamAE, encodedResponsesClientAE)
			}
			if got := rec.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("downstream Content-Encoding = %q, want absent", got)
			}
			if got := rec.Header().Get("Content-Length"); got != "" && got != strconv.Itoa(rec.Body.Len()) {
				t.Fatalf("downstream Content-Length = %q, body len=%d", got, rec.Body.Len())
			}
			body := rec.Body.String()
			if bytes.Equal(rec.Body.Bytes(), compressed) {
				t.Fatal("downstream body must be decoded, not raw upstream compressed bytes")
			}
			events := parseNativeSSE(t, body)
			var deltas []string
			completed := 0
			doneCount := 0
			for _, ev := range events {
				if strings.TrimSpace(ev.data) == "[DONE]" {
					doneCount++
					continue
				}
				payload := decodeNativeEvent(t, ev.data)
				switch payload["type"] {
				case "response.output_text.delta":
					deltas = append(deltas, payload["delta"].(string))
				case "response.completed":
					completed++
					usage := payload["response"].(map[string]any)["usage"].(map[string]any)
					if usage["total_tokens"] != float64(3) {
						t.Fatalf("completed usage lost: %#v", usage)
					}
				}
			}
			if doneCount != 1 {
				t.Fatalf("upstream [DONE] sentinel must pass through once, got %d body=%s", doneCount, body)
			}
			if strings.Join(deltas, "") != "Hello" {
				t.Fatalf("decoded deltas = %v, want Hello; body=%s", deltas, body)
			}
			if completed != 1 {
				t.Fatalf("completed event count=%d want 1; body=%s", completed, body)
			}
			logs, err := op.RelayLogList(context.Background(), nil, nil, 1, 10, nil)
			if err != nil {
				t.Fatalf("list relay logs: %v", err)
			}
			if len(logs) == 0 {
				t.Fatal("expected relay log row for usage accounting")
			}
			entry, err := op.RelayLogGetByID(context.Background(), logs[0].ID, nil)
			if err != nil {
				t.Fatalf("get relay log: %v", err)
			}
			if entry.InputTokens != 2 || entry.OutputTokens != 1 {
				t.Fatalf("usage parsed from decoded stream lost: input=%d output=%d", entry.InputTokens, entry.OutputTokens)
			}
		})
	}
}

func TestResponsesCompressedSSETruncationStillFailsInBand(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	upstreamBody := sseDataLines(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_trunc_enc","object":"response","created_at":123,"model":"enc-model","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":1,"delta":"partial"}`,
	)
	rec, _, _ := runEncodedResponsesSSE(t, ctx, "gzip", upstreamBody)
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("downstream Content-Encoding = %q, want absent", got)
	}
	decoded := rec.Body.String()
	if !strings.Contains(decoded, "moxia_upstream_stream_truncated") || !strings.Contains(decoded, "response.failed") {
		t.Fatalf("truncated encoded stream must still emit failure frame: %s", decoded)
	}
	if strings.Contains(decoded, `"type":"response.completed"`) {
		t.Fatalf("truncated encoded stream must not synthesize completion: %s", decoded)
	}
}

func TestResponsesCompressedJSONDecodesProjectionUsageAndHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	jsonBody := `{"id":"resp_json_enc","object":"response","created_at":123,"model":"enc-model","status":"completed","output":[{"id":"msg_json_enc","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}`
	compressed := encodeResponsesTestBody(t, "gzip", []byte(jsonBody))
	var upstreamAE string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamAE = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(compressed)
	}))
	t.Cleanup(upstream.Close)
	balancer.ResetRuntimeTelemetry()
	channel := dbmodel.Channel{
		Name:     "encoded-json-" + strings.ReplaceAll(t.Name(), "/", "-"),
		Type:     outbound.OutboundTypeOpenAIResponse,
		Enabled:  true,
		Model:    "enc-model",
		Priority: 1,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "encoded-json-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	balancer.ResetChannel(channel.ID)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"enc-model","stream":false,"input":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", encodedResponsesClientAE)
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeOpenAIResponse, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if upstreamAE != encodedResponsesClientAE {
		t.Fatalf("upstream Accept-Encoding = %q, want %q", upstreamAE, encodedResponsesClientAE)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("downstream Content-Encoding = %q, want absent", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "" && got != strconv.Itoa(rec.Body.Len()) {
		t.Fatalf("downstream Content-Length = %q, body len=%d", got, rec.Body.Len())
	}
	if bytes.Equal(rec.Body.Bytes(), compressed) {
		t.Fatal("downstream JSON must be decoded, not raw upstream compressed bytes")
	}
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("downstream JSON not decodable: %v body=%s", err, rec.Body.String())
	}
	if decoded["id"] != "resp_json_enc" || decoded["status"] != "completed" || !strings.Contains(rec.Body.String(), `"OK"`) {
		t.Fatalf("decoded JSON content drifted: %s", rec.Body.String())
	}
	logs, err := op.RelayLogList(context.Background(), nil, nil, 1, 10, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("list relay logs: len=%d err=%v", len(logs), err)
	}
	entry, err := op.RelayLogGetByID(context.Background(), logs[0].ID, nil)
	if err != nil {
		t.Fatalf("get relay log: %v", err)
	}
	if entry.InputTokens != 4 || entry.OutputTokens != 2 {
		t.Fatalf("JSON usage parsed from decoded copy lost: input=%d output=%d", entry.InputTokens, entry.OutputTokens)
	}
}
