package relay

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// A quota/balance/model-availability refusal is about the selected credential, not the
// payload: the sweep must rotate candidates (not fatal), must not wait in the rescue
// loop, and must attribute health to the key+model that refused.
func TestCredentialAndModelRefusalsRotateCandidates(t *testing.T) {
	setupRelayErrorDB(t)
	cases := []struct {
		name string
		err  *upstreamError
	}{
		{
			name: "insufficient_quota_without_retry_window",
			err:  newUpstreamError(http.StatusTooManyRequests, []byte(`{"error":{"code":"insufficient_quota","message":"Insufficient account quota"}}`)),
		},
		{
			name: "quota_exhausted_message_without_retry_window",
			err:  newUpstreamError(http.StatusTooManyRequests, []byte(`{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`)),
		},
		{
			name: "payment_required_insufficient_balance",
			err:  newUpstreamError(http.StatusPaymentRequired, []byte(`{"error":{"type":"invalid_request_error","code":"insufficient_balance","message":"Insufficient account balance"}}`)),
		},
		{
			name: "model_not_found_with_invalid_request_error",
			err:  newUpstreamError(http.StatusBadRequest, []byte(`{"error":{"type":"invalid_request_error","code":"model_not_found","message":"The model 'upstream-model' does not exist"}}`)),
		},
		{
			name: "model_not_found_without_generic_type",
			err:  newUpstreamError(http.StatusNotFound, []byte(`{"error":{"code":"model_not_found","message":"model not found"}}`)),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := judgeFailureEvidence(tc.err, tc.err.StatusCode(), true, false)
			if d.Category != errorjudge.CategoryCandidateRotation || d.Retry != errorjudge.RetryNextKey ||
				d.Rescue || !d.CountFailure || d.RuleID != "upstream.candidate_rotation" {
				t.Fatalf("decision = %+v, want candidate rotation", d)
			}
			// No delay-retry: waiting cannot fix quota, balance or model availability.
			if isEligibleForInterventionRescue(tc.err) {
				t.Fatal("candidate rotation must not enter the rescue loop")
			}
			// Not request-fatal: the candidate sweep (and the race failover gate that
			// shares this predicate) must keep going.
			if isDeterministicClientRejection(tc.err) {
				t.Fatal("candidate rotation must not be a deterministic client rejection")
			}
			// Health is attributed to this key+model only: the recording paths are
			// scoped by channel+key+model and the channel is never disabled.
			if !shouldRecordBreakerFailure(tc.err.StatusCode(), tc.err) {
				t.Fatal("candidate rotation must be eligible for key/model scoped health")
			}
			// Each refusal belongs to the supplier's key/model, even if its status is 400.
			const requestID = "123456789"
			status, typ, code, msg := relayErrorResponseFor(tc.err, clientErrorScope{RequestID: requestID})
			if status != http.StatusServiceUnavailable || typ != "server_error" || code != "service_unavailable" ||
				!strings.Contains(msg, "(request id: "+requestID+")") {
				t.Fatalf("public projection = %d/%q/%q/%q, want unified supplier failure with request id", status, typ, code, msg)
			}
		})
	}
}

// Positive guard: genuine bad client params, context-window overflow and content
// refusals stay deterministic request faults (terminal, no candidate rotation).
func TestGenuineRequestFaultsStayDeterministic(t *testing.T) {
	cases := []struct {
		name string
		err  *upstreamError
	}{
		{
			name: "bad_client_params",
			err:  newUpstreamError(http.StatusBadRequest, []byte(`{"error":{"type":"invalid_request_error","message":"Invalid schema for text.format"}}`)),
		},
		{
			name: "context_length_exceeded",
			err:  newUpstreamError(http.StatusBadRequest, []byte(`{"error":{"code":"context_length_exceeded","message":"maximum context length exceeded"}}`)),
		},
		{
			name: "content_refusal",
			err:  newUpstreamError(http.StatusBadRequest, []byte(`{"error":{"type":"invalid_request_error","code":"cyber_policy","message":"blocked by upstream safety policy"}}`)),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := judgeFailureEvidence(tc.err, tc.err.StatusCode(), true, false)
			want := errorjudge.CategoryClientError
			if tc.name == "content_refusal" {
				want = errorjudge.CategoryContentPolicy
			}
			if d.Category != want || d.Retry != errorjudge.RetryNone || d.Rescue {
				t.Fatalf("decision = %+v, want terminal %s", d, want)
			}
			if !isDeterministicClientRejection(tc.err) {
				t.Fatal("genuine payload fault must stay a deterministic client rejection")
			}
			if isEligibleForInterventionRescue(tc.err) {
				t.Fatal("genuine payload fault must not enter rescue")
			}
		})
	}
}

// End-to-end candidate sweep: the first key of the only channel refuses with each
// credential/model error; the relay must rotate to the second key and succeed, and the
// health record must stay on the failing key+model (the channel and its sibling models
// remain routable).
func TestRelayRotatesToNextKeyForCredentialAndModelRefusals(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int
		body       string
	}{
		{
			name:       "quota_exhausted_429",
			statusCode: http.StatusTooManyRequests,
			body:       `{"error":{"code":"insufficient_quota","message":"Insufficient account quota"}}`,
		},
		{
			name:       "insufficient_balance_402",
			statusCode: http.StatusPaymentRequired,
			body:       `{"error":{"type":"invalid_request_error","code":"insufficient_balance","message":"Insufficient account balance"}}`,
		},
		{
			name:       "model_not_found_400",
			statusCode: http.StatusBadRequest,
			body:       `{"error":{"type":"invalid_request_error","code":"model_not_found","message":"The model 'upstream-model' does not exist for this key"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayKeyRetryDB(t)
			gin.SetMode(gin.TestMode)

			var mu sync.Mutex
			var seenAuth []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				auth := r.Header.Get("Authorization")
				mu.Lock()
				seenAuth = append(seenAuth, auth)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if auth == "Bearer key-two" {
					_, _ = w.Write([]byte(`{"id":"chatcmpl-rotation","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
					return
				}
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(upstream.Close)

			channel := dbmodel.Channel{
				Name:         "candidate-rotation-" + tc.name,
				Type:         outbound.OutboundTypeOpenAIChat,
				Enabled:      true,
				Model:        "upstream-model",
				ModelMapping: map[string]string{"request-model": "upstream-model"},
				Priority:     1,
				BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
				Keys: []dbmodel.ChannelKey{
					{Enabled: true, ChannelKey: "key-one"},
					{Enabled: true, ChannelKey: "key-two"},
				},
			}
			if err := op.ChannelCreate(&channel, ctx); err != nil {
				t.Fatalf("create channel: %v", err)
			}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"request-model","messages":[{"role":"user","content":"ping"}]}`))
			req.Header.Set("Content-Type", "application/json")
			c.Request = req
			c.Set("api_key_id", 0)
			c.Set("user_id", 0)
			c.Set("request_ip", "127.0.0.1")

			Handler(inbound.InboundTypeOpenAIChat, c)

			if rec.Code != http.StatusOK {
				t.Fatalf("relay must rotate to the second key and succeed, got %d body=%s", rec.Code, rec.Body.String())
			}
			mu.Lock()
			gotAuth := append([]string(nil), seenAuth...)
			mu.Unlock()
			if len(gotAuth) != 2 || gotAuth[0] != "Bearer key-one" || gotAuth[1] != "Bearer key-two" {
				t.Fatalf("upstream auth sequence = %v, want [Bearer key-one Bearer key-two]", gotAuth)
			}

			if failed := balancer.SnapshotKeyRuntime(channel.ID, channel.Keys[0].ID, "upstream-model"); failed.RequestFailed != 1 {
				t.Fatalf("failing key/model failure count = %d, want 1 (%+v)", failed.RequestFailed, failed)
			}
			if sibling := balancer.SnapshotKeyRuntime(channel.ID, channel.Keys[0].ID, "sibling-model"); sibling.RequestFailed != 0 || sibling.ConsecutiveFailures != 0 {
				t.Fatalf("sibling model inherited the failure: %+v", sibling)
			}
			stored, err := op.ChannelGet(channel.ID, ctx)
			if err != nil || stored == nil || !stored.Enabled {
				t.Fatalf("channel must stay enabled after a credential/model refusal: channel=%+v err=%v", stored, err)
			}
		})
	}
}

// Positive guard for the fatal boundary: a genuine payload fault (bad client params)
// must stop the sweep before the second key instead of rotating onto it.
func TestRelayBadRequestStopsCandidateSweep(t *testing.T) {
	ctx := setupRelayKeyRetryDB(t)
	gin.SetMode(gin.TestMode)

	var mu sync.Mutex
	hits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"Invalid schema for text.format"}}`))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:         "candidate-rotation-bad-request",
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		Model:        "upstream-model",
		ModelMapping: map[string]string{"request-model": "upstream-model"},
		Priority:     1,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys: []dbmodel.ChannelKey{
			{Enabled: true, ChannelKey: "key-one"},
			{Enabled: true, ChannelKey: "key-two"},
		},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"request-model","messages":[{"role":"user","content":"ping"}]}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	Handler(inbound.InboundTypeOpenAIChat, c)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad client params must surface the upstream 400, got %d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotHits := hits
	mu.Unlock()
	if gotHits != 1 {
		t.Fatalf("a deterministic payload rejection must stop the sweep before the second key, got %d upstream hits", gotHits)
	}
}
