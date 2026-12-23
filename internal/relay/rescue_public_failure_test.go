package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// streamFailureBody 报告一次 200 响应体里是否带有协议正确的流内错误帧（Chat: data.error /
// Anthropic: event: error / Responses: response.failed）。它是「已保活后流内报错」与
// 「200 + 空回答」假成功之间的判据：状态码已经不能区分两者。
func streamFailureBody(body string) bool {
	if strings.Contains(body, "event: error") || strings.Contains(body, "event: response.failed") {
		return true
	}
	if !strings.Contains(body, `"error"`) {
		return false
	}
	return strings.Contains(body, "service_unavailable") ||
		strings.Contains(body, "overloaded_error") ||
		strings.Contains(body, "server_error")
}

// unifiedRelaySetting 写一项本用例需要的运行时设置（失败即终止）。
func unifiedRelaySetting(t *testing.T, key dbmodel.SettingKey, value string) {
	t.Helper()
	if err := op.SettingSetString(key, value); err != nil {
		t.Fatalf("set %s=%q: %v", key, value, err)
	}
}

// newUnifiedRelayServer 起一个真实的 gin 服务，让测试能以流式方式读取下行字节
// （httptest.ResponseRecorder 在写完之前拿不到增量）。
func newUnifiedRelayServer(t *testing.T, inboundType inbound.InboundType, path string) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST(path, func(c *gin.Context) {
		c.Set("api_key_id", 0)
		c.Set("user_id", 0)
		c.Set("request_ip", "127.0.0.1")
		Handler(inboundType, c)
	})
	srv := httptest.NewServer(engine)
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv
}

// postUnifiedRelay posts one request and reads the whole body (waits for the handler).
func postUnifiedRelay(t *testing.T, url string, body string) (*http.Response, string) {
	t.Helper()
	client := &http.Client{Timeout: 25 * time.Second}
	resp, err := client.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post relay: %v", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read relay body: %v", err)
	}
	return resp, string(payload)
}

// newAnthropicRescueChannel registers a direct-tier Anthropic channel so the /v1/messages
// inbound is talked to in its own protocol end-to-end (the 429 and the recovered SSE are
// both Anthropic-shaped). Circuit breaker off keeps the rescue stateless across attempts.
func newAnthropicRescueChannel(t *testing.T, upstream string) {
	t.Helper()
	channel := dbmodel.Channel{
		Name:                  "anthropic-rescue-channel",
		Type:                  outbound.OutboundTypeAnthropic,
		Enabled:               true,
		DisableCircuitBreaker: true,
		BaseUrls:              []dbmodel.BaseUrl{{URL: upstream}},
		Keys:                  []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "anthropic-key"}},
		Model:                 "upstream-model",
		ModelMapping:          map[string]string{"request-model": "upstream-model"},
		Priority:              1,
	}
	if err := op.ChannelCreate(&channel, context.Background()); err != nil {
		t.Fatalf("create anthropic channel: %v", err)
	}
	balancer.ResetChannel(channel.ID)
}

// alwaysFailUpstream answers every request with the given status/body and counts hits.
type alwaysFailUpstream struct {
	srv  *httptest.Server
	hits atomic.Int32
}

func newAlwaysFailUpstream(t *testing.T, status int, body string) *alwaysFailUpstream {
	t.Helper()
	u := &alwaysFailUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(func() {
		u.srv.CloseClientConnections()
		u.srv.Close()
	})
	return u
}

// anthropicSuccessStream is a minimal, protocol-complete Anthropic SSE answer. The rescue
// path must hand it through untouched after a first-attempt failure.
const anthropicSuccessStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_rescued","type":"message","role":"assistant","model":"upstream-model","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"RESCUED-ANSWER"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}

event: message_stop
data: {"type":"message_stop"}

`

// TestUnifiedRescueExhaustionStreamSingleOverloadedError is the core of the 2026-12
// contract: a single direct-tier 429 member is rescured until the window dies; the
// streaming client gets 200 + comment heartbeats (header committed, so no SDK head
// timeout), then exactly ONE protocol-correct Anthropic overloaded_error event, and the
// admin log keeps the real 429 + the "heartbeat then in-band error" marker while the
// user-visible summary only sees the unified 503/service_unavailable.
func TestUnifiedRescueExhaustionStreamSingleOverloadedError(t *testing.T) {
	setupRescueDeadlineDB(t)
	ctx := context.Background()
	withAutoRescueCap(t, 2500*time.Millisecond)
	withZeroRescueJitter(t)
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "2")

	upstream := newAlwaysFailUpstream(t, http.StatusTooManyRequests,
		`{"error":{"type":"rate_limit_error","message":"slow down sk-upstream-secret"}}`)
	newAnthropicRescueChannel(t, upstream.srv.URL)

	srv := newUnifiedRelayServer(t, inbound.InboundTypeAnthropic, "/v1/messages")
	resp, body := postUnifiedRelay(t, srv.URL+"/v1/messages",
		`{"model":"request-model","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"unified-exhaust-anthropic"}]}`)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the rescue-committed stream must be HTTP 200, got %d body=%q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream after the rescue commit, got %q", ct)
	}
	if !strings.Contains(body, ":\n\n") {
		t.Fatalf("the rescue must write comment heartbeats before the head commits, body=%q", body)
	}
	if n := strings.Count(body, "event: error"); n != 1 {
		t.Fatalf("expected exactly one in-band error event, got %d in %q", n, body)
	}
	if !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, `"type":"overloaded_error"`) {
		t.Fatalf("the in-band failure must be an Anthropic overloaded_error event, body=%q", body)
	}
	if strings.Contains(body, "message_start") || strings.Contains(body, "content_block_delta") {
		t.Fatalf("a heartbeat must not turn into a fake business stream, body=%q", body)
	}
	if got := upstream.hits.Load(); got < 2 {
		t.Fatalf("the heartbeat must not end the rescue: expected several 429 attempts, got %d", got)
	}

	// request id: the same string in the response header, the error text and the log row.
	requestID := resp.Header.Get("request-id")
	if requestID == "" || resp.Header.Get("x-request-id") != requestID {
		t.Fatalf("expected the request id in both protocol headers, got request-id=%q x-request-id=%q",
			requestID, resp.Header.Get("x-request-id"))
	}
	if !strings.Contains(body, "request id: "+requestID) {
		t.Fatalf("the error text must carry the same request id %q, body=%q", requestID, body)
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("read relay logs: err=%v rows=%d", err, len(logs))
	}
	admin := logs[0]
	if got := formatRelayRequestID(admin.ID); got != requestID {
		t.Fatalf("log row id %q must equal the response request id %q", got, requestID)
	}
	// Admin truth: the real upstream failure, plus the explicit delivery marker.
	if admin.ErrorStatus != http.StatusTooManyRequests || !strings.Contains(admin.ErrorCode, "rate_limited") {
		t.Fatalf("admin log must keep the real upstream 429, got status=%d code=%q", admin.ErrorStatus, admin.ErrorCode)
	}
	if !strings.Contains(admin.ErrorStrategy, "delivery=heartbeat_then_inband_error") {
		t.Fatalf("admin log must mark the heartbeat-then-in-band-error delivery, got %q", admin.ErrorStrategy)
	}
	if !strings.Contains(admin.ErrorStrategy, "public_status=503") || !strings.Contains(admin.ErrorStrategy, "public_code=service_unavailable") {
		t.Fatalf("admin log must record the public projection, got %q", admin.ErrorStrategy)
	}

	// Normal user: unified public values only, no attempts / channel / upstream wording.
	summary := op.RelayLogUserSummary(admin)
	if summary.ErrorStatus != 503 || summary.ErrorCode != "service_unavailable" {
		t.Fatalf("user summary must carry the unified public error, got %d %q", summary.ErrorStatus, summary.ErrorCode)
	}
	if summary.TotalAttempts != 0 {
		t.Fatalf("user summary must not disclose the retry count, got %d", summary.TotalAttempts)
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal user summary: %v", err)
	}
	for _, leak := range []string{"rescue-stall-channel", "moxia_upstream", "slow down", "upstream-model"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("user summary leaked %q: %s", leak, raw)
		}
	}
	redacted := op.RelayLogRedact(admin)
	if redacted.ErrorStatus != 503 || redacted.ErrorCode != "service_unavailable" || redacted.Attempts != nil || redacted.Error != "[redacted]" {
		t.Fatalf("redacted admin row must be the public projection, got status=%d code=%q attempts=%d error=%q",
			redacted.ErrorStatus, redacted.ErrorCode, len(redacted.Attempts), redacted.Error)
	}
	// Admin light export keeps the truth.
	adminExport := op.RelayLogExportSummary(admin, false)
	if adminExport.ErrorStatus != http.StatusTooManyRequests || adminExport.TotalAttempts < 2 {
		t.Fatalf("admin export must keep the real status/attempts, got %d/%d", adminExport.ErrorStatus, adminExport.TotalAttempts)
	}
	userExport := op.RelayLogExportSummary(admin, true)
	if userExport.ErrorStatus != 503 || userExport.ErrorCode != "service_unavailable" || userExport.TotalAttempts != 0 {
		t.Fatalf("user export must be the public projection, got %d/%q/%d",
			userExport.ErrorStatus, userExport.ErrorCode, userExport.TotalAttempts)
	}
}

// TestUnifiedRescueExhaustionNonStreamReturns503 pins that a non-stream request never gets
// a pre-written byte: it keeps the real HTTP status and returns the unified 503 body.
func TestUnifiedRescueExhaustionNonStreamReturns503(t *testing.T) {
	setupRescueDeadlineDB(t)
	ctx := context.Background()
	withAutoRescueCap(t, 2000*time.Millisecond)
	withZeroRescueJitter(t)
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "2")

	upstream := newAlwaysFailUpstream(t, http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`)
	newAnthropicRescueChannel(t, upstream.srv.URL)

	srv := newUnifiedRelayServer(t, inbound.InboundTypeAnthropic, "/v1/messages")
	resp, body := postUnifiedRelay(t, srv.URL+"/v1/messages",
		`{"model":"request-model","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"unified-exhaust-nonstream"}]}`)

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a non-stream upstream failure must stay a real 503, got %d body=%q", resp.StatusCode, body)
	}
	if strings.Contains(body, ":\n\n") || strings.Contains(body, "event:") {
		t.Fatalf("a non-stream body must stay pure JSON (no SSE heartbeat), got %q", body)
	}
	if !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, `"type":"overloaded_error"`) {
		t.Fatalf("expected the Anthropic unified error envelope, got %q", body)
	}
	requestID := resp.Header.Get("request-id")
	if requestID == "" || !strings.Contains(body, "request id: "+requestID) {
		t.Fatalf("expected the request id in header and text, header=%q body=%q", requestID, body)
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("read relay logs: err=%v rows=%d", err, len(logs))
	}
	if logs[0].ErrorStatus != http.StatusTooManyRequests {
		t.Fatalf("admin log must keep the real 429, got %d", logs[0].ErrorStatus)
	}
	if strings.Contains(logs[0].ErrorStrategy, "delivery=heartbeat_then_inband_error") {
		t.Fatalf("a non-stream failure never commits a heartbeat, got %q", logs[0].ErrorStrategy)
	}
}

// TestRescueHeartbeatThenContentDeliversCleanStream proves a committed heartbeat does not
// corrupt a later success: the recovered stream is a normal business stream with no error
// frame, and the heartbeat is not counted as the first token (Ftut follows the real
// content, not the comment).
func TestRescueHeartbeatThenContentDeliversCleanStream(t *testing.T) {
	setupRescueDeadlineDB(t)
	ctx := context.Background()
	withAutoRescueCap(t, 8*time.Second)
	withZeroRescueJitter(t)
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "6")

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		// Slow first content so Ftut can only be right if the heartbeat is NOT counted.
		time.Sleep(400 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write([]byte(anthropicSuccessStream))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(func() {
		upstream.CloseClientConnections()
		upstream.Close()
	})
	newAnthropicRescueChannel(t, upstream.URL)

	srv := newUnifiedRelayServer(t, inbound.InboundTypeAnthropic, "/v1/messages")
	resp, body := postUnifiedRelay(t, srv.URL+"/v1/messages",
		`{"model":"request-model","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"unified-rescue-recovers"}]}`)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the recovered stream must be HTTP 200, got %d body=%q", resp.StatusCode, body)
	}
	if !strings.Contains(body, ":\n\n") {
		t.Fatalf("the rescue must have committed a heartbeat before content, body=%q", body)
	}
	if !strings.Contains(body, "RESCUED-ANSWER") || !strings.Contains(body, "message_stop") {
		t.Fatalf("the recovered business stream must be delivered in full, body=%q", body)
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("a recovered stream must carry no error frame, body=%q", body)
	}
	if got := hits.Load(); got < 2 {
		t.Fatalf("expected a rescue retry after the first 429, got %d hits", got)
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("read relay logs: err=%v rows=%d", err, len(logs))
	}
	if logs[0].ErrorStatus != 0 || logs[0].TotalAttempts < 2 {
		t.Fatalf("a recovered request must log success with retries, got status=%d attempts=%d",
			logs[0].ErrorStatus, logs[0].TotalAttempts)
	}
	if logs[0].Ftut < 300 {
		t.Fatalf("a comment heartbeat must not be counted as the first token: ftut=%dms", logs[0].Ftut)
	}
}

// TestClientFaultsStayTruthfulUnderUnifiedErrors pins the exception list: request-shape
// rejections, context overflow and content-policy denials are the caller's own problem and
// must keep their real status even with the unified profile active. Anthropic's wire has no
// custom "code" field (only error.type), so the class is asserted on the type while the
// admin log keeps the real upstream status.
func TestClientFaultsStayTruthfulUnderUnifiedErrors(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		upstream   string
		wantStatus int
		wantType   string
		wantText   string
	}{
		{"request invalid", http.StatusBadRequest,
			`{"error":{"type":"invalid_request_error","message":"bad parameter max_tokens"}}`,
			http.StatusBadRequest, "invalid_request_error", "bad parameter"},
		{"context window", http.StatusBadRequest,
			`{"error":{"code":"context_length_exceeded","message":"prompt is too long: 300000 tokens > 200000 maximum"}}`,
			http.StatusBadRequest, "invalid_request_error", "prompt is too long"},
		{"content policy", http.StatusForbidden,
			`{"error":{"code":"cyber_policy","message":"request declined by policy"}}`,
			http.StatusForbidden, "permission_error", "request declined by policy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			ctx := context.Background()
			withAutoRescueCap(t, 2*time.Second)
			unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
			unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "2")

			upstream := newAlwaysFailUpstream(t, tc.status, tc.upstream)
			newAnthropicRescueChannel(t, upstream.srv.URL)

			srv := newUnifiedRelayServer(t, inbound.InboundTypeAnthropic, "/v1/messages")
			resp, body := postUnifiedRelay(t, srv.URL+"/v1/messages",
				`{"model":"request-model","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"client-fault-`+tc.name+`"}]}`)

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("a client fault must keep its real status %d, got %d body=%q", tc.wantStatus, resp.StatusCode, body)
			}
			if strings.Contains(body, ":\n\n") || strings.Contains(body, "overloaded_error") {
				t.Fatalf("a deterministic client fault must not enter the rescue/heartbeat path, body=%q", body)
			}
			if !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, `"type":"`+tc.wantType+`"`) {
				t.Fatalf("expected the Anthropic error envelope with type %q, body=%q", tc.wantType, body)
			}
			if !strings.Contains(body, tc.wantText) {
				t.Fatalf("expected the sanitized reason %q, body=%q", tc.wantText, body)
			}
			if got := upstream.hits.Load(); got != 1 {
				t.Fatalf("a deterministic rejection must not be retried, got %d upstream hits", got)
			}
			logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
			if err != nil || len(logs) == 0 {
				t.Fatalf("read relay logs: err=%v rows=%d", err, len(logs))
			}
			if logs[0].ErrorStatus != tc.status {
				t.Fatalf("admin log must keep the real upstream status %d, got %d", tc.status, logs[0].ErrorStatus)
			}
			// The user-visible summary of a client fault keeps the real (4xx) semantics.
			summary := op.RelayLogUserSummary(logs[0])
			if summary.ErrorStatus != tc.status {
				t.Fatalf("user summary of a client fault must stay %d, got %d", tc.status, summary.ErrorStatus)
			}
		})
	}
}

// TestRequestStateRedactKeepsPublicErrorForUsers locks the live-page projection: users see
// only the unified public values, admins keep the real upstream status/code.
func TestRequestStateRedactKeepsPublicErrorForUsers(t *testing.T) {
	state := &RequestState{Status: "failed", Error: "Upstream request failed (status 429)",
		ErrorStatus: 503, ErrorCode: "service_unavailable", rawErrorStatus: 429, rawErrorCode: "moxia_upstream_rate_limited"}

	user := RedactRequestState(state, false)
	if user.Error != "" || user.ErrorStatus != 503 || user.ErrorCode != "service_unavailable" {
		t.Fatalf("user state must be the public projection, got error=%q status=%d code=%q",
			user.Error, user.ErrorStatus, user.ErrorCode)
	}
	admin := RedactRequestState(state, true)
	if admin.ErrorStatus != 429 || admin.ErrorCode != "moxia_upstream_rate_limited" || admin.Error == "" {
		t.Fatalf("admin state must keep the truth, got status=%d code=%q error=%q",
			admin.ErrorStatus, admin.ErrorCode, admin.Error)
	}
}
