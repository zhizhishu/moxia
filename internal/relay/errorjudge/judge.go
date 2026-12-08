// Package errorjudge is the single failure referee for relay attempts.
//
// Shape borrowed from gpt-load internal/health/decision.go:21-80 and
// internal/health/execution_judge.go:299-360,363-490: one Decision carries the
// retry direction separately from the runtime effect, and user rules are applied
// after built-in classification but before replay-safety tightening.
package errorjudge

import (
	"net/http"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

type RetryDirection string

const (
	RetryNone        RetryDirection = "none"
	RetrySameKey     RetryDirection = "same_key"
	RetryNextKey     RetryDirection = "next_key"
	RetryNextChannel RetryDirection = "next_channel"
)

type Effect string

const (
	EffectNone            Effect = "none"
	EffectCooldownKey     Effect = "cooldown_key"
	EffectCooldownModel   Effect = "cooldown_model"
	EffectCooldownChannel Effect = "cooldown_channel"
	EffectRecordFailure   Effect = "record_failure"
	EffectDisableKey      Effect = "disable_key"
	EffectDisableChannel  Effect = "disable_channel"
)

type Category string

const (
	CategoryNone             Category = "none"
	CategoryContentPolicy    Category = "content_policy"
	CategoryStrongAuth       Category = "strong_auth_failure"
	CategoryAuth             Category = "auth_failure"
	CategoryRateLimited      Category = "rate_limited"
	CategoryClientError      Category = "client_error"
	CategoryUpstreamError    Category = "upstream_error"
	CategoryLocalUnavailable Category = "local_unavailable"
	CategoryAmbiguous        Category = "ambiguous"

	// CategoryCandidateRotation is a refusal about the selected credential or the
	// model's availability on it (exhausted quota/balance, model not served by
	// this credential), not about the request payload. It rotates keys/channels
	// but never enters the delay-based rescue loop.
	CategoryCandidateRotation Category = "candidate_rotation"
)

type Evidence struct {
	StatusCode          int
	Type                string
	Code                string
	Message             string
	ErrorText           string
	StreamError         bool
	LocalRoute          bool
	CircuitOpen         bool
	NoCandidates        bool
	UpstreamAnswered    bool
	DownstreamCommitted bool
	// FirstTokenTimeout marks the relay's own "no content before the first-token
	// deadline" failure (relay.go handleStreamResponse / the aggregation path /
	// images.go). It is a fact about THIS attempt only: the upstream sent response
	// headers and then nothing meaningful before the group's first_token_time_out
	// budget expired. DownstreamCommitted stays the separate gate for whether that
	// attempt may still be replayed elsewhere (see baseDecision's pre-commit branch).
	FirstTokenTimeout       bool
	RetryAfter              time.Duration
	ExplicitClientRejection bool
	TransientCapacity       bool
	NonRescuable            bool
	AllowCircuitRescue      bool
	Now                     time.Time
	ContentPolicyTerms      []string

	// CandidateRotation marks a refusal that is about the selected credential or
	// its model availability — an exhausted quota the upstream says cannot be
	// waited out — rather than the request payload. It must rotate keys/channels,
	// never rescue: waiting cannot refill a quota. (Payment-required and
	// model-not-found evidence is recognised directly in baseDecision so it also
	// covers streamed error envelopes.)
	CandidateRotation bool
}

type Decision struct {
	Category      Category
	Retry         RetryDirection
	KeyEffect     Effect
	ChannelEffect Effect
	Rescue        bool
	CountFailure  bool
	Cooldown      time.Duration
	RuleID        string
	Reason        string
}

func (d Decision) ShouldRetry() bool { return d.Retry != "" && d.Retry != RetryNone }

// Terminal request-fault codes borrowed from CLIProxyAPI
// internal/clienterror/client_error.go requestFaultCodes/requestFaultTypes.
// These are payload faults: resending the same bytes to another credential or
// channel can only fail the same way, so they must neither rescue nor poison
// channel health.
var defaultContentPolicyTerms = []string{
	"cyber_policy",
	"cyber_policy_violation",
	"bio_policy",
	"misalignment_policy_violation",
	"content_policy_violation",
	"image_content_policy_violation",
	"content_policy",
	"safety_policy",
	"context_length_exceeded",
	"message_too_big",
	"string_above_max_length",
	"invalid_prompt",
	"invalid_value",
	"unsupported_value",
	"invalid_request_error",
	"previous_response_not_found",
}

// RuleFirstTokenTimeoutUncommitted is the built-in rule id for the pre-commit
// first-token timeout (user rule 2026-11-29 02:56). Exported so a caller that has
// to recognise that one verdict — the images family retries the current channel
// once it has no other candidate left — can compare Decision.RuleID against the
// identifier instead of a copy of the literal text.
const RuleFirstTokenTimeoutUncommitted = "upstream.first_token_timeout_uncommitted"

// policyDenialCodes is the exact-match subset of defaultContentPolicyTerms that
// really means "the upstream refused this content on policy grounds".
//
// 为什么另列一份而不是直接用整张词表：baseDecision 那套判定为了不放过真拒绝，
// 对 code/type/正文都做了「包含即命中」，连 invalid_request_error、
// context_length_exceeded 这类通用请求错也算进 content_policy。那是「这一次怎么处理」
// 的口径，不能拿来当「这份内容以后 10 分钟都别再发给上游」的依据——否则一个
// 写错参数的请求会把用户正常内容拦在本地。这里只认**结构化 envelope 里 code/type
// 精确等于**下面某一条的情况（next-1130 第 2 件）。
var policyDenialCodes = []string{
	"cyber_policy",
	"cyber_policy_violation",
	"bio_policy",
	"misalignment_policy_violation",
	"content_policy_violation",
	"image_content_policy_violation",
	"content_policy",
	"safety_policy",
}

// StructuredPolicyDenial reports the normalised policy code when the evidence came
// from a PARSED upstream error envelope (HTTP body JSON or SSE error event) whose
// code/type is exactly one of the built-in policy codes.
//
// Evidence.Code / Evidence.Type are only ever filled from such an envelope
// (failureEvidenceFromError extracts them from the upstream body or the stream
// error fields), so plain 403/429s, free-text bodies that merely mention a policy
// word, client aborts and octopus' own rules all fall through to false.
func StructuredPolicyDenial(ev Evidence) (string, bool) {
	for _, candidate := range []string{ev.Code, ev.Type} {
		code := strings.ToLower(strings.TrimSpace(candidate))
		if code == "" {
			continue
		}
		for _, term := range policyDenialCodes {
			if code == term {
				return code, true
			}
		}
	}
	return "", false
}

func baseDecision(ev Evidence) Decision {
	now := ev.Now
	if now.IsZero() {
		now = time.Now()
	}
	_ = now
	text := strings.ToLower(strings.Join([]string{ev.Type, ev.Code, ev.Message, ev.ErrorText}, " "))
	code := strings.ToLower(strings.TrimSpace(ev.Code))
	typ := strings.ToLower(strings.TrimSpace(ev.Type))

	if ev.NonRescuable {
		return Decision{Category: CategoryClientError, Retry: RetryNone, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: false, CountFailure: false, RuleID: "request.non_rescuable", Reason: "explicitly non-rescuable failure"}
	}

	if ev.LocalRoute || ev.CircuitOpen || ev.NoCandidates {
		if ev.AllowCircuitRescue && ev.RetryAfter > 0 {
			return Decision{Category: CategoryLocalUnavailable, Retry: RetryNone, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: true, CountFailure: false, Cooldown: ev.RetryAfter, RuleID: "local.wait_for_recovery", Reason: "local route/circuit state may recover inside the rescue window"}
		}
		return Decision{Category: CategoryLocalUnavailable, Retry: RetryNone, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: false, CountFailure: false, Cooldown: ev.RetryAfter, RuleID: "local.fast_fail", Reason: "local route/circuit state cannot be fixed by immediate rescue"}
	}

	// Payment-required and model-not-found refusals are credential/model
	// capability problems, not payload faults: the same bytes may succeed on
	// another key or channel, so the sweep must rotate candidates instead of
	// ending as a client error. Waiting cannot fix either, so they never rescue.
	// A 429 quota exhaustion that the upstream says cannot be waited out arrives as
	// Evidence.CandidateRotation from the relay bridge (which owns the Retry-After
	// and "try again" heuristics). Order matters: this branch must run before the
	// content-policy term scan, whose generic invalid_request_error term would
	// otherwise swallow a model_not_found envelope that pairs the two.
	if ev.StatusCode == http.StatusPaymentRequired || isModelNotFoundCode(code, typ) || ev.CandidateRotation {
		return Decision{Category: CategoryCandidateRotation, Retry: RetryNextKey, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: false, CountFailure: true, RuleID: "upstream.candidate_rotation", Reason: "credential/model unavailable; rotate candidates instead of ending the request"}
	}

	terms := append([]string(nil), defaultContentPolicyTerms...)
	for _, term := range ev.ContentPolicyTerms {
		if term = strings.ToLower(strings.TrimSpace(term)); term != "" {
			terms = append(terms, term)
		}
	}
	for _, term := range terms {
		if term == "" {
			continue
		}
		if code == term || typ == term || (term != "safety" && strings.Contains(text, term)) {
			return Decision{Category: CategoryContentPolicy, Retry: RetryNone, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: false, CountFailure: false, RuleID: "request.content_policy", Reason: "content-policy rejection is terminal for this payload"}
		}
	}

	// Explicit request rejections borrowed from gpt-load
	// internal/execution/request_rejection.go:5-15, with cyber_policy added above.
	if ev.ExplicitClientRejection || containsAny(text, "context_length_exceeded", "invalid_parameter", "prompt is too long") {
		return Decision{Category: CategoryClientError, Retry: RetryNone, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: false, CountFailure: false, RuleID: "request.explicit_rejection", Reason: "deterministic request rejection"}
	}

	// Pre-commit first-token timeout (user rule 2026-11-29 02:56: 「未提交首字超时」→ 换候选
	// 渠道/Key、不计熔断、RPM 口径不变). The retry shape is axonhub
	// llm/pipeline/pipeline.go:344-390: a first-event timeout is excluded from the
	// same-channel retry branch (timeoutRetry skips step 1 at :349) and the loop goes
	// straight to step 2 at :367-385, the next channel. The replay half is sub2api's
	// committed boundary (backend/internal/service/openai_first_output_timeout.go:287
	// sets SafeToFailoverAfterWrite for a first-output timeout, and
	// openai_gateway_passthrough.go:1256-1267 counts only real model output as
	// "started", so keepalive comments still allow a safe retry). octopus keeps that
	// boundary as Evidence.DownstreamCommitted, which the relay fills from
	// wroteMeaningfulDownstream (real content only) — openers/heartbeats do not commit.
	// CountFailure is deliberately false: a slow upstream is not a broken channel, so
	// this must not charge the circuit breaker or the runtime health score.
	if ev.FirstTokenTimeout && !ev.DownstreamCommitted {
		return Decision{Category: CategoryUpstreamError, Retry: RetryNextChannel, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: true, CountFailure: false, RuleID: RuleFirstTokenTimeoutUncommitted, Reason: "no content before the first-token deadline with nothing committed downstream"}
	}

	if ev.TransientCapacity && (ev.StatusCode == http.StatusBadRequest || ev.StatusCode == http.StatusUnprocessableEntity) {
		return Decision{Category: CategoryRateLimited, Retry: RetryNextChannel, KeyEffect: EffectCooldownKey, ChannelEffect: EffectRecordFailure, Rescue: true, CountFailure: true, Cooldown: maxDuration(5*time.Second, ev.RetryAfter), RuleID: "upstream.transient_capacity", Reason: "400/422 body carries generic transient-capacity evidence"}
	}

	if ev.StatusCode == http.StatusUnauthorized {
		if containsAny(text,
			"user account is not active",
			"account is not active",
			"account suspended",
			"account deactivated",
			"account disabled",
			"key revoked",
			"api key revoked",
			"invalid_api_key",
		) {
			return Decision{Category: CategoryStrongAuth, Retry: RetryNextKey, KeyEffect: EffectDisableKey, ChannelEffect: EffectNone, Rescue: true, CountFailure: false, RuleID: "auth.strong_disable_key", Reason: "upstream says the credential/account is dead"}
		}
		return Decision{Category: CategoryAuth, Retry: RetryNextKey, KeyEffect: EffectCooldownKey, ChannelEffect: EffectRecordFailure, Rescue: true, CountFailure: true, Cooldown: 15 * time.Minute, RuleID: "auth.ambiguous_credential", Reason: "ambiguous 401 may be a flaky gateway"}
	}

	if ev.StatusCode == http.StatusTooManyRequests || containsAny(text, "rate_limit", "rate limit", "too_many_requests", "throttl") {
		return Decision{Category: CategoryRateLimited, Retry: RetryNextChannel, KeyEffect: EffectCooldownKey, ChannelEffect: EffectRecordFailure, Rescue: true, CountFailure: true, Cooldown: maxDuration(5*time.Second, ev.RetryAfter), RuleID: "upstream.rate_limited", Reason: "temporary capacity/rate-limit rejection"}
	}

	if ev.StatusCode >= 400 && ev.StatusCode < 500 && ev.StatusCode != 0 {
		return Decision{Category: CategoryClientError, Retry: RetryNone, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: false, CountFailure: false, RuleID: "upstream.client_error", Reason: "deterministic 4xx"}
	}

	if ev.StatusCode >= 500 || ev.StreamError || ev.StatusCode == 0 {
		return Decision{Category: CategoryUpstreamError, Retry: RetryNextChannel, KeyEffect: EffectNone, ChannelEffect: EffectRecordFailure, Rescue: true, CountFailure: true, Cooldown: ev.RetryAfter, RuleID: "upstream.ambiguous_failure", Reason: "transient or ambiguous upstream failure"}
	}

	return Decision{Category: CategoryAmbiguous, Retry: RetryNone, KeyEffect: EffectNone, ChannelEffect: EffectNone, Rescue: false, CountFailure: false, RuleID: "fallback.ambiguous", Reason: "unclassified failure"}
}

// Judge applies built-in classification, then operator rules, then replay safety.
func Judge(ev Evidence, rules []model.CircuitErrorRule) Decision {
	d := baseDecision(ev)
	for i, rule := range rules {
		if !rule.Match(ev.StatusCode, strings.ToLower(strings.Join([]string{ev.Type, ev.Code, ev.Message, ev.ErrorText}, " "))) {
			continue
		}
		if retry := NormalizeRetry(rule.Retry); retry != "" {
			d.Retry = retry
		}
		if effect := NormalizeEffect(rule.Effect); effect != "" {
			applyEffect(&d, effect)
		} else if rule.Scope != "" {
			// Legacy rules only meant "hold this scope".
			switch rule.Scope {
			case model.CircuitRuleScopeKey:
				applyEffect(&d, EffectCooldownKey)
			case model.CircuitRuleScopeModel:
				applyEffect(&d, EffectCooldownModel)
			case model.CircuitRuleScopeChannel:
				applyEffect(&d, EffectCooldownChannel)
			}
		}
		if rule.CooldownSeconds > 0 {
			d.Cooldown = time.Duration(rule.CooldownSeconds) * time.Second
		}
		d.RuleID = "custom." + rule.Name
		if strings.TrimSpace(d.RuleID) == "custom." {
			d.RuleID = "custom.rule"
		}
		d.CountFailure = d.KeyEffect == EffectRecordFailure || d.ChannelEffect == EffectRecordFailure || d.CountFailure
		if d.Retry == RetryNone {
			d.Rescue = false
		}
		_ = i
		break
	}
	// Replay safety is always last. Once upstream has started answering, or once
	// meaningful bytes reached the downstream, a retry would risk duplicate execution
	// or duplicate visible output. Terminal deterministic decisions are unaffected
	// because they already carry RetryNone.
	if (ev.UpstreamAnswered || ev.DownstreamCommitted) && d.Retry != RetryNone {
		// The pre-commit first-token timeout is the ONE exception to this tightening:
		// the upstream did start answering (headers arrived, so UpstreamAnswered is
		// true) yet produced no content and nothing reached the client — exactly the
		// window axonhub pipeline.go:344-390 and sub2api's pre-commit boundary retry on
		// another candidate. Once real content reached the client (DownstreamCommitted)
		// the general rule applies again and the stream is never replayed.
		if !(ev.FirstTokenTimeout && !ev.DownstreamCommitted) {
			d.Retry = RetryNone
			d.Rescue = false
			d.RuleID = "safety.replay_unknown"
			d.Reason = "upstream/downstream already started; replay is not safe"
		}
	}
	return d
}

// isModelNotFoundCode reports the structured "this credential does not serve the
// requested model" codes. Exact match only: a generic 404 ("resource not found")
// stays a client error, and a prose "model not found" message without the
// structured code keeps its old classification.
func isModelNotFoundCode(code, typ string) bool {
	for _, value := range []string{code, typ} {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "model_not_found", "model_not_found_error":
			return true
		}
	}
	return false
}

func applyEffect(d *Decision, effect Effect) {
	switch effect {
	case EffectCooldownKey, EffectDisableKey:
		d.KeyEffect = effect
	case EffectCooldownModel, EffectCooldownChannel, EffectDisableChannel, EffectRecordFailure:
		d.ChannelEffect = effect
		if effect == EffectRecordFailure {
			d.CountFailure = true
		}
	}
}

func NormalizeRetry(value string) RetryDirection {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "none", "no_retry", "stop":
		return RetryNone
	case "same_key", "same_credential":
		return RetrySameKey
	case "next_key", "refresh_credential", "next_credential":
		return RetryNextKey
	case "next_channel", "next_candidate", "retry":
		return RetryNextChannel
	}
	return ""
}

func NormalizeEffect(value string) Effect {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "none":
		return EffectNone
	case "cooldown_key", "cooldown_credential":
		return EffectCooldownKey
	case "cooldown_model":
		return EffectCooldownModel
	case "cooldown_channel", "skip_group":
		return EffectCooldownChannel
	case "record_failure", "record_credential_failure":
		return EffectRecordFailure
	case "disable_key", "disable_credential":
		return EffectDisableKey
	case "disable_channel":
		return EffectDisableChannel
	}
	return ""
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}
