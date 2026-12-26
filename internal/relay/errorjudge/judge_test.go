package errorjudge

import (
	"net/http"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestContentPolicyTerminalNoRescueNoBreaker(t *testing.T) {
	d := Judge(Evidence{
		ErrorText:        "failed to transform stream event: responses stream failed: This content was flagged, code: cyber_policy, type: invalid_request",
		Code:             "cyber_policy",
		Type:             "invalid_request",
		StreamError:      true,
		UpstreamAnswered: true,
	}, nil)
	if d.Category != CategoryContentPolicy || d.Retry != RetryNone || d.Rescue || d.CountFailure || d.KeyEffect != EffectNone || d.ChannelEffect != EffectNone {
		t.Fatalf("content policy decision = %+v", d)
	}
}

func TestBareSafetyTypeIsNotInCLIPolicyList(t *testing.T) {
	d := Judge(Evidence{StatusCode: http.StatusBadRequest, Type: "safety", Message: "blocked"}, nil)
	if d.Category == CategoryContentPolicy {
		t.Fatalf("bare safety is not in the CLIProxyAPI terminal list: %+v", d)
	}
}

func TestDisabledAccount401RotatesWithoutRescue(t *testing.T) {
	d := Judge(Evidence{
		StatusCode: http.StatusUnauthorized,
		Message:    "User account is not active",
	}, nil)
	if d.Category != CategoryAuth || d.KeyEffect != EffectDisableKey || d.Rescue || d.CountFailure {
		t.Fatalf("strong 401 decision = %+v", d)
	}
	if d.Retry != RetryNextKey {
		t.Fatalf("disabled account 401 must fail over to a healthy backup key: %+v", d)
	}
}

func TestGenericAuthChallengeRotatesButNeverRescues(t *testing.T) {
	d := Judge(Evidence{StatusCode: http.StatusUnauthorized, Message: "authentication failed"}, nil)
	if d.Category != CategoryAuth || d.Retry != RetryNextKey || d.Rescue || d.KeyEffect != EffectCooldownKey || d.CountFailure {
		t.Fatalf("ambiguous 401 decision = %+v", d)
	}
}

func TestCircuitOpenFastFailsWithoutRescue(t *testing.T) {
	d := Judge(Evidence{LocalRoute: true, CircuitOpen: true, ErrorText: "octopus_channel_circuit_open"}, nil)
	if d.Category != CategoryLocalUnavailable || d.Rescue || d.Retry != RetryNone || d.CountFailure {
		t.Fatalf("circuit decision = %+v", d)
	}
}

func TestCircuitRescueWaitSwitchKeepsDefaultFastFailAndOptInRescue(t *testing.T) {
	ev := Evidence{LocalRoute: true, CircuitOpen: true, RetryAfter: 3 * time.Second, ErrorText: "octopus_channel_circuit_open"}
	fast := Judge(ev, nil)
	if fast.Rescue || fast.RuleID != "local.fast_fail" || fast.Cooldown != 3*time.Second {
		t.Fatalf("default circuit decision = %+v", fast)
	}
	ev.AllowCircuitRescue = true
	wait := Judge(ev, nil)
	if !wait.Rescue || wait.RuleID != "local.wait_for_recovery" || wait.Cooldown != 3*time.Second {
		t.Fatalf("opt-in circuit decision = %+v", wait)
	}
}

func TestOperatorRuleOverridesAndReplaySafetyTightens(t *testing.T) {
	rules := []model.CircuitErrorRule{{
		Name: "retry-429", StatusCodes: []int{429}, Retry: "next_channel", Effect: "cooldown_channel", CooldownSeconds: 30,
	}}
	d := Judge(Evidence{StatusCode: 429, ErrorText: "rate limited", UpstreamAnswered: true}, rules)
	if d.Retry != RetryNone || d.Rescue || d.RuleID != "safety.replay_unknown" {
		t.Fatalf("replay safety must be last, got %+v", d)
	}
}

func TestRateLimitOrTransientCanRescue(t *testing.T) {
	d := Judge(Evidence{StatusCode: 429, ErrorText: "rate limited"}, nil)
	if !d.Rescue || !d.CountFailure || d.Retry != RetryNextChannel {
		t.Fatalf("429 decision = %+v", d)
	}
}

// Payment-required is authoritative even when the upstream pairs it with a generic
// invalid_request_error envelope (CLIProxyAPI client_error.go:92-97): the credential is
// out of balance, the payload is fine, so rotate candidates instead of ending the sweep.
func TestPaymentRequiredRotatesCandidates(t *testing.T) {
	d := Judge(Evidence{
		StatusCode: http.StatusPaymentRequired,
		Type:       "invalid_request_error",
		Code:       "insufficient_balance",
		Message:    "Insufficient account balance",
	}, nil)
	if d.Category != CategoryCandidateRotation || d.Retry != RetryNextKey || d.Rescue ||
		!d.CountFailure || d.KeyEffect != EffectNone || d.ChannelEffect != EffectNone {
		t.Fatalf("402 decision = %+v", d)
	}
}

// model_not_found is a credential/model capability mismatch, not a request fault
// (CLIProxyAPI client_error.go:519-529). The generic invalid_request_error type must not
// let the content-policy term scan swallow it.
func TestModelNotFoundRotatesCandidates(t *testing.T) {
	d := Judge(Evidence{
		StatusCode: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "model_not_found",
		Message:    "The model 'm' does not exist for this credential",
	}, nil)
	if d.Category != CategoryCandidateRotation || d.Retry != RetryNextKey || d.Rescue ||
		!d.CountFailure || d.RuleID != "upstream.candidate_rotation" {
		t.Fatalf("model_not_found decision = %+v", d)
	}
}

// A 429 quota exhaustion with no retry window arrives as Evidence.CandidateRotation
// from the relay bridge: rotate to another key/channel, but never wait in rescue.
func TestQuotaExhaustedEvidenceRotatesWithoutRescue(t *testing.T) {
	d := Judge(Evidence{StatusCode: http.StatusTooManyRequests, Code: "insufficient_quota", CandidateRotation: true}, nil)
	if d.Category != CategoryCandidateRotation || d.Retry != RetryNextKey || d.Rescue || !d.CountFailure {
		t.Fatalf("quota decision = %+v", d)
	}
}

// Positive guard: genuine payload faults keep their terminal classification.
func TestRequestFaultsStayTerminal(t *testing.T) {
	cases := []Evidence{
		{StatusCode: http.StatusBadRequest, Type: "invalid_request_error", Message: "Invalid schema for text.format"},
		{StatusCode: http.StatusBadRequest, Code: "context_length_exceeded", Message: "maximum context length exceeded"},
		{StatusCode: http.StatusBadRequest, Type: "invalid_request_error", Code: "cyber_policy", Message: "blocked by safety policy"},
	}
	for _, ev := range cases {
		d := Judge(ev, nil)
		if d.Category == CategoryCandidateRotation || d.Retry != RetryNone || d.Rescue || d.CountFailure {
			t.Fatalf("%+v => terminal request fault expected, got %+v", ev, d)
		}
	}
}

func TestRequestFaultPriority(t *testing.T) {
	for _, tc := range []struct {
		ev   Evidence
		want Category
	}{
		{Evidence{StatusCode: 401, Code: "invalid_api_key", Type: "invalid_request_error"}, CategoryAuth},
		{Evidence{StatusCode: 401, Code: "cyber_policy"}, CategoryContentPolicy},
		{Evidence{StatusCode: 401, Type: "invalid_request_error"}, CategoryAuth},
		{Evidence{StatusCode: 429, Type: "invalid_request_error"}, CategoryRateLimited},
		{Evidence{StatusCode: 500, Code: "invalid_request_error"}, CategoryUpstreamError},
		{Evidence{StatusCode: 503, Message: "context_length_exceeded"}, CategoryUpstreamError},
		{Evidence{StatusCode: 400, Type: "invalid_request_error", TransientCapacity: true}, CategoryRateLimited},
		{Evidence{StatusCode: 422, Type: "invalid_request_error", TransientCapacity: true}, CategoryRateLimited},
		{Evidence{StreamError: true, Type: "invalid_request_error"}, CategoryClientError},
		{Evidence{StreamError: true, Type: "invalid_request_error", Code: "cyber_policy"}, CategoryContentPolicy},
		{Evidence{StatusCode: 400, Code: "unsupported_value"}, CategoryClientError},
		{Evidence{StatusCode: 422, Message: "invalid_value"}, CategoryClientError},
		{Evidence{ErrorText: "failed: previous_response_not_found"}, CategoryClientError},
		{Evidence{StatusCode: 400, Code: "message_too_big"}, CategoryClientError},
		{Evidence{StatusCode: 400, Code: "string_above_max_length"}, CategoryClientError},
		{Evidence{StatusCode: 400, Code: "invalid_prompt"}, CategoryClientError},
	} {
		d := Judge(tc.ev, nil)
		if d.Category != tc.want || tc.want == CategoryClientError && (d.RuleID != "request.fault" || d.Retry != RetryNone || d.CountFailure || d.Rescue) {
			t.Fatalf("%+v: got %+v, want %s", tc.ev, d, tc.want)
		}
	}
}

func TestAuthFailureIsNotAnAccessGrant(t *testing.T) {
	for _, tc := range []struct {
		ev     Evidence
		rotate bool
	}{
		{Evidence{StatusCode: 401, Code: "invalid_api_key"}, true},
		{Evidence{StatusCode: 403, Code: "expired_token"}, true},
		{Evidence{StatusCode: 403, Type: "authentication_error", Message: "invalid x-api-key"}, true},
		{Evidence{StatusCode: 403, Message: "invalid x-api-key"}, false},
		{Evidence{StatusCode: 403, Code: "permission_denied"}, false},
		{Evidence{StatusCode: 403, Code: "model_not_found"}, false},
		{Evidence{StatusCode: 403, Code: "content_policy_violation"}, false},
		{Evidence{StatusCode: 401, Code: "invalid_api_key", Message: "account suspended"}, true},
		{Evidence{StatusCode: 401, Message: "Incorrect API key provided: sk-fixture*****abcd"}, true},
		{Evidence{StatusCode: 401, Message: "account disabled"}, true},
		{Evidence{StatusCode: 401, Type: "invalid_request_error", Message: "API key revoked"}, true},
		{Evidence{StatusCode: 401}, true},
		{Evidence{StatusCode: 403, Message: "Incorrect API key provided"}, false},
		{Evidence{StatusCode: 403, Message: "account disabled"}, false},
		{Evidence{StatusCode: 403, Code: "expired_token", DownstreamCommitted: true}, false},
	} {
		d := Judge(tc.ev, nil)
		if d.Rescue || d.ShouldRetry() != tc.rotate {
			t.Fatalf("status=%d code=%q: got retry=%s rescue=%v", tc.ev.StatusCode, tc.ev.Code, d.Retry, d.Rescue)
		}
	}
}
