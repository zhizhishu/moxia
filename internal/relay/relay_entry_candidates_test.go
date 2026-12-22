package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

func TestStructuredProviderDenialOverridesGatewayWrapper(t *testing.T) {
	setupRelayErrorDB(t)
	for _, raw := range []string{
		`{"error":{"code":"PROHIBITED_CONTENT"}}`,
		`{"error":{"code":503,"type":"IMAGE_PROHIBITED_CONTENT"}}`,
		`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"}}`,
		`{"candidates":[{"finishReason":"PROHIBITED_CONTENT"}]}`,
		`{"error":{"code":"content_policy_violation"}}`,
	} {
		for _, transport := range []int{502, 503} {
			up := newUpstreamError(transport, []byte(raw))
			err := fmt.Errorf("upstream: %w", up)
			d := judgeFailureEvidence(err, transport, true, false)
			if up.statusCode != transport || up.ErrorCode() != "content_policy_violation" || d.Category != errorjudge.CategoryContentPolicy ||
				d.ShouldRetry() || d.Rescue || d.CountFailure || isEligibleForInterventionRescue(err) {
				t.Fatalf("transport=%d class=%+v; raw=%s", transport, d, raw)
			}
			if status, code, _ := relayErrorResponse(err); status != 403 || code != "content_policy_violation" {
				t.Fatalf("downstream = (%d, %s)", status, code)
			}
			ev := failureEvidenceFromError(err, transport, false, false)
			if _, ok := errorjudge.StructuredPolicyDenial(ev); !ok {
				t.Fatal("missing structured resubmission-block evidence")
			}
		}
	}
	msgOnly := newUpstreamError(503, []byte(`{"error":{"message":"generation stopped: PROHIBITED_CONTENT"}}`))
	if d := judgeFailureEvidence(msgOnly, 503, true, false); d.Category != errorjudge.CategoryContentPolicy || d.ShouldRetry() || d.Rescue || d.CountFailure {
		t.Fatalf("flattened provider marker: %+v", d)
	}
	if _, ok := errorjudge.StructuredPolicyDenial(failureEvidenceFromError(msgOnly, 503, false, false)); ok {
		t.Fatal("message-only rejection must not persist a cross-request block")
	}
	for _, raw := range []string{`{"prompt":"PROHIBITED_CONTENT"}`, `bad json`, `{"error":{"code":"NOT_PROHIBITED_CONTENT"}}`} {
		up := newUpstreamError(503, []byte(raw))
		d := judgeFailureEvidence(up, 503, true, false)
		if up.ErrorCode() != "moxia_upstream_unavailable" || !d.ShouldRetry() || d.Category == errorjudge.CategoryContentPolicy {
			t.Fatal("unstructured or unrelated content treated as a policy verdict")
		}
	}
}

func TestTerminalCandidateKeepsNoReplayEvidence(t *testing.T) {
	setupRelayErrorDB(t)
	err := errors.New("stream stopped")
	policyErr := newUpstreamError(503, []byte(`{"error":{"code":"PROHIBITED_CONTENT"}}`))
	client400 := newUpstreamError(400, []byte(`{"error":{"type":"invalid_request_error","message":"bad param"}}`))
	for _, tc := range []struct {
		name string
		r    attemptResult
		want bool
	}{
		{"policy-denial-503", attemptResult{Err: policyErr, StatusCode: 503, RetryDirection: errorjudge.RetryNone}, true},
		{"deterministic-400", attemptResult{Err: client400, StatusCode: 400, RetryDirection: errorjudge.RetryNone}, true},
		{"ambiguous-200-empty-allows-channel-failover", attemptResult{Err: err, StatusCode: 200, RetryDirection: errorjudge.RetryNone}, false},
		{"ambiguous-first-token-allows-channel-failover", attemptResult{Err: &firstTokenTimeoutError{seconds: 1}, StatusCode: 0, RetryDirection: errorjudge.RetryNone}, false},
		{"ordinary-rotation", attemptResult{Err: err, StatusCode: 429, Retryable: true, RetryDirection: errorjudge.RetryNextKey}, false},
		{"cancel", attemptResult{Err: fmt.Errorf("caller: %w", context.Canceled), StatusCode: 503}, true},
		{"fatal", attemptResult{Err: err, Fatal: true, Retryable: true}, true},
		{"race-transient", attemptResult{Err: newUpstreamError(503, nil), StatusCode: 503}, false},
		{"skipped", attemptResult{Skipped: true}, false},
	} {
		if got := terminalCandidateResult(tc.r); got != tc.want {
			t.Errorf("%s: terminal = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// Both HTTP handlers see a refusal on the route and have an untried candidate
// in the fallback pool. Neither the fallback nor automatic rescue may send it.
func TestPolicyDenialStopsRouteAndPool(t *testing.T) {
	for _, endpoint := range []string{"chat/completions", "images/generations"} {
		t.Run(endpoint, func(t *testing.T) {
			ctx := setupRelayErrorDB(t)
			enableAutomaticRescue(t)
			withAutoRescueCap(t, time.Second)
			const m = "policy-test-model"
			u, hits := countingUpstream(t, 503, `{"error":{"code":"PROHIBITED_CONTENT"}}`)
			spare, replays := countingUpstream(t, 503, `{"error":{"code":"PROHIBITED_CONTENT"}}`)
			ch := newRouteFallbackChannel(t, ctx, u.URL, "primary", m, "upstream-model")
			newRouteFallbackChannel(t, ctx, spare.URL, "spare", m, "upstream-model")
			withAccessRouteTo(t, ctx, m, ch.ID, "upstream-model")
			payload := `{"model":"policy-test-model","messages":[{"role":"user","content":"inert fixture"}]}`
			if endpoint == "images/generations" {
				payload = `{"model":"policy-test-model","prompt":"inert fixture"}`
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+endpoint, strings.NewReader(payload))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("User-Agent", "policy-terminal-fixture/"+endpoint)
			if endpoint == "images/generations" {
				ImagesHandler("/"+endpoint, c)
			} else {
				Handler(inbound.InboundTypeOpenAIChat, c)
			}
			if rec.Code != 403 || len(hits()) != 1 || len(replays()) != 0 {
				t.Fatalf("status=%d route=%d fallback=%d", rec.Code, len(hits()), len(replays()))
			}
			rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
			if err != nil {
				t.Fatal(err)
			}
			matches := 0
			for _, row := range rows {
				if row.RequestUserAgent == "policy-terminal-fixture/"+endpoint {
					matches++
					if row.ErrorCode != "content_policy_violation" || len(row.Attempts) != 1 || row.Attempts[0].Status != dbmodel.AttemptFailed {
						t.Fatal("expected one recorded failed attempt with a policy code")
					}
				}
			}
			if matches != 1 {
				t.Fatalf("matching audit rows=%d", matches)
			}
		})
	}
}
