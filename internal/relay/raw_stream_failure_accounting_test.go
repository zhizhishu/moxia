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

func TestRawCompactFailedTerminalDoesNotRecordSuccess(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")
	const model = "compact-failed-terminal"
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.failed\n" +
			`data: {"type":"response.failed","response":{"id":"resp_compact_failed_terminal","object":"response","status":"failed"}}` + "\n\n"))
	})
	createRawProtocolGroup(t, ctx, upstream.URL, model, model, "compact-test-key")

	rec, c := newPathTestGin(http.MethodPost, "/v1/responses/compact",
		`{"model":"`+model+`","input":"compact this","stream":true}`)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	after := op.StatsTotalGet()

	if got := atomic.LoadInt32(hits); got != 1 {
		t.Errorf("upstream calls = %d, want 1", got)
	}
	if got := strings.Count(rec.Body.String(), `"type":"response.failed"`); got != 1 {
		t.Errorf("failure terminal events = %d, want 1", got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Errorf("failed compact terminal: success +%d, failure +%d, want +0 and +1", success, failed)
	}
}

func TestRawStreamPolicyRejectionDoesNotCountChannelFailure(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	balancer.ResetRuntimeTelemetry()
	const model = "raw-policy-terminal"
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"error":{"code":"content_policy","type":"invalid_request_error","message":"request declined"}}` + "\n\n"))
	})
	channel := createRawProtocolGroup(t, ctx, upstream.URL, model, model, "raw-policy-test-key")

	rec, c := newPathTestGin(http.MethodPost, "/v1/completions",
		`{"model":"`+model+`","prompt":"no upstream retry needed","stream":true}`)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	after := op.StatsTotalGet()

	if got := atomic.LoadInt32(hits); got != 1 {
		t.Errorf("upstream calls = %d, want 1", got)
	}
	if got := strings.Count(rec.Body.String(), imagesSafeErrorFrameMarker); got != 1 {
		t.Errorf("terminal failure frames = %d, want 1", got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Errorf("policy terminal: success +%d, failure +%d, want +0 and +1", success, failed)
	}
	runtime := balancer.SnapshotKeyRuntime(channel.ID, channel.Keys[0].ID, model)
	if runtime.ConsecutiveFailures != 0 || runtime.RequestFailed != 0 {
		t.Errorf("policy refusal changed channel health: consecutive failures=%d, failed requests=%d, want 0 and 0",
			runtime.ConsecutiveFailures, runtime.RequestFailed)
	}
}
