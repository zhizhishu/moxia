package relay

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
)

// Fusion 四轮高危 1：response.failed 内嵌的上游原文 message 必须经 clientSafeUpstreamMessage
// 打码后才下发——终态帧本身保留（客户端靠它知道失败），原文不外泄。
func TestRawCompactFailedTerminalIsSanitizedForTheClient(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")
	const model = "compact-failed-sanitize"
	const secretKey = "sk-failed-term-secret-0001"
	var upstreamURL string
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.failed\n" +
			`data: {"type":"response.failed","response":{"id":"resp_x","object":"response","status":"failed","error":{"code":"server_error","type":"server_error","message":"upstream key ` + secretKey + ` died at ` + upstreamURL + `/v1` + `"}}}` + "\n\n"))
	})
	upstreamURL = upstream.URL
	createRawProtocolGroup(t, ctx, upstream.URL, model, model, secretKey)

	rec, c := newPathTestGin(http.MethodPost, "/v1/responses/compact",
		`{"model":"`+model+`","input":"compact this","stream":true}`)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	after := op.StatsTotalGet()

	body := rec.Body.String()
	if got := atomic.LoadInt32(hits); got != 1 {
		t.Errorf("upstream calls = %d, want 1", got)
	}
	if strings.Contains(body, secretKey) || strings.Contains(body, upstreamURL) {
		t.Fatalf("client saw the raw upstream message: %q", body)
	}
	if got := strings.Count(body, `"type":"response.failed"`); got != 1 {
		t.Errorf("failure terminal events = %d, want 1, body %q", got, body)
	}
	if !strings.Contains(body, "[已省略]") {
		t.Errorf("expected the redacted safe message in the terminal frame, got %q", body)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Errorf("failed terminal: success +%d, failure +%d, want +0 and +1", success, failed)
	}
}

// Fusion 四轮中危 3：response.failed 嵌套政策错误不进熔断（裁判拿到结构化 code/type）。
func TestRawStreamFailedTerminalPolicyDoesNotCountChannelFailure(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	balancer.ResetRuntimeTelemetry()
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")
	const model = "raw-failed-policy"
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.failed\n" +
			`data: {"type":"response.failed","response":{"id":"resp_y","object":"response","status":"failed","error":{"code":"content_policy","type":"invalid_request_error","message":"declined by policy"}}}` + "\n\n"))
	})
	channel := createRawProtocolGroup(t, ctx, upstream.URL, model, model, "raw-failed-policy-key")

	_, c := newPathTestGin(http.MethodPost, "/v1/responses/compact",
		`{"model":"`+model+`","input":"compact this","stream":true}`)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	after := op.StatsTotalGet()

	if got := atomic.LoadInt32(hits); got != 1 {
		t.Errorf("upstream calls = %d, want 1", got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Errorf("failed terminal: success +%d, failure +%d, want +0 and +1", success, failed)
	}
	runtime := balancer.SnapshotKeyRuntime(channel.ID, channel.Keys[0].ID, model)
	if runtime.ConsecutiveFailures != 0 || runtime.RequestFailed != 0 {
		t.Errorf("policy failed terminal changed channel health: consecutive failures=%d, failed requests=%d, want 0 and 0",
			runtime.ConsecutiveFailures, runtime.RequestFailed)
	}
}
