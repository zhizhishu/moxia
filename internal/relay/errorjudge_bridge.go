package relay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	transformmodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// judgeFailureEvidence is the relay-side adapter into the unified failure
// referee. The ordering (built-in classification -> operator rules -> replay
// safety) is borrowed from gpt-load internal/health/execution_judge.go.
func judgeFailureEvidence(err error, statusCode int, upstreamAnswered bool, downstreamCommitted bool) errorjudge.Decision {
	return errorjudge.Judge(failureEvidenceFromError(err, statusCode, upstreamAnswered, downstreamCommitted), balancer.CurrentCircuitRules())
}

func failureEvidenceFromError(err error, statusCode int, upstreamAnswered bool, downstreamCommitted bool) errorjudge.Evidence {
	ev := errorjudge.Evidence{
		StatusCode:              statusCode,
		ErrorText:               errSafeMessage(err),
		UpstreamAnswered:        upstreamAnswered,
		DownstreamCommitted:     downstreamCommitted,
		RetryAfter:              upstreamRetryAfter(err),
		Now:                     time.Now(),
		ContentPolicyTerms:      configuredContentPolicyTerms(),
		ExplicitClientRejection: isContextWindowError(err) || isRequestInvalidUpstreamError(err) || isDeterministicClientRejection(err),
		TransientCapacity:       isTransientCapacityUpstreamError(err),
		NonRescuable:            isClientAbortError(err),
		AllowCircuitRescue:      circuitRescueWaitEnabled(),
		// 「首字超时后立即换渠道」(relay_first_token_timeout_switch_channel, 默认开).
		// 关掉时这里保持 false，首字超时回到改动前的通用判定（fallback.ambiguous → 不重试本渠道
		// 剩余 Key），候选循环/救援循环照旧跑，也就是「维持现状」。
		FirstTokenTimeout: isFirstTokenTimeoutError(err) && firstTokenTimeoutSwitchChannelEnabled(),
	}
	if ev.RetryAfter == 0 {
		ev.RetryAfter, _ = retryAfterFromError(err)
	}
	var upErr *upstreamError
	if errors.As(err, &upErr) && upErr != nil {
		ev.StatusCode = upErr.StatusCode()
		body := upErr.Body()
		ev.Code, ev.Type = upstreamErrorFields([]byte(body))
		ev.Message = upstreamBodySummary(body)
		if ev.ErrorText == "" {
			ev.ErrorText = upErr.DetailedMessage()
		}
		// A clear HTTP error response is evidence about the request/credential; it
		// is not the ambiguous "stream started then execution outcome is unknown"
		// case. Replay tightening below therefore keys on stream/committed state,
		// not merely on having received a status line.
		ev.UpstreamAnswered = upstreamAnswered && ev.StatusCode == 0
		if isOpenAIResponsesEndpointUnsupportedError(upErr.StatusCode(), upErr.Body()) {
			ev.NonRescuable = true
		}
		// A quota exhaustion that the upstream says cannot be waited out is still
		// about THIS credential, not the payload: another key/channel may serve the
		// request. Rotate candidates instead of fast-failing the whole request, but
		// keep it out of the delay-based rescue loop (waiting cannot refill quota).
		if isExhaustedQuotaWithoutRetryWindow(upErr) {
			ev.CandidateRotation = true
		}
	}
	var responsesErr *openai.ResponsesStreamFailure
	if errors.As(err, &responsesErr) && responsesErr != nil {
		ev.StreamError = true
		if ev.StatusCode >= 500 {
			ev.StatusCode = 0
		}
		ev.Code, ev.Type = responsesErr.Code, responsesErr.Type
		if responsesErr.Message != "" {
			ev.Message = responsesErr.Message
		} else {
			ev.Message = "upstream stream failed without an error message"
		}
	}
	var clientReqErr *transformmodel.ClientRequestError
	if errors.As(err, &clientReqErr) && clientReqErr != nil {
		if clientReqErr.StatusCode != 0 {
			ev.StatusCode = clientReqErr.StatusCode
		}
		ev.Code, ev.Type = clientReqErr.Code, clientReqErr.Type
		ev.Message = clientReqErr.Message
		ev.ExplicitClientRejection = true
	}
	var responseErr *transformmodel.ResponseError
	if errors.As(err, &responseErr) && responseErr != nil {
		ev.StreamError = responseErr.StatusCode == 0
		if responseErr.StatusCode != 0 {
			ev.StatusCode = responseErr.StatusCode
		}
		ev.Code, ev.Type = responseErr.Detail.Code, responseErr.Detail.Type
		ev.Message = responseErr.Detail.Message
	}
	var frameErr *upstreamStreamFrameError
	if errors.As(err, &frameErr) && frameErr != nil {
		// SSE 带内错误帧（Fusion 三轮中危 4）：按帧里的原始 type/code/message 分类——
		// 政策拒绝/请求形状错误进不了熔断，上游真故障才进。哨兵文案本身没有结构，
		// 不从 ErrorText 猜。
		ev.StreamError = true
		ev.Code, ev.Type = upstreamErrorFields([]byte(frameErr.payload))
		ev.Message = upstreamBodySummary(firstNonEmpty(frameErr.payload, frameErr.diagnostic))
	}
	var failedTerm *upstreamStreamFailedTerminalError
	if errors.As(err, &failedTerm) && failedTerm != nil {
		// response.failed 终态（Fusion 三轮验收）：上游显式失败——按终态原文分类，
		// 政策类失败不进熔断；它算不算渠道健康由裁判的通用规则决定。
		ev.StreamError = true
		ev.Message = upstreamBodySummary(failedTerm.payload)
		// Fusion 四轮中危 3：嵌套 error 的 code/type/message 也要进裁判——
		// 政策类失败（content_policy_violation 等）因此不进熔断。
		var doc struct {
			Response struct {
				Error json.RawMessage `json:"error"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(failedTerm.payload), &doc); err == nil {
			ev.Code, ev.Type = upstreamErrorFields(doc.Response.Error)
			if message := extractUpstreamErrorMessage(doc.Response.Error); message != "" {
				ev.Message = upstreamBodySummary(message)
			}
		}
	}
	var localErr *localRelayError
	if errors.As(err, &localErr) && localErr != nil {
		ev.ErrorText = firstNonEmpty(ev.ErrorText, localErr.Error())
		switch {
		// 本地错误码：现行 moxia_* 与改名前的 octopus_* 指的是同一种本地失败，两边都要认
		// （改名不应该让熔断/无候选的判定静默失效）。
		case model.IsLocalErrorCode(localErr.code, model.RelayLogErrorCodeChannelCircuitOpen, model.RelayLogErrorCodeChannelCircuitOpenLegacy):
			ev.LocalRoute = true
			ev.CircuitOpen = true
		case model.IsLocalErrorCode(localErr.code, model.RelayLogErrorCodeNoAvailableChannel, model.RelayLogErrorCodeNoAvailableChannelLegacy):
			ev.LocalRoute = true
			ev.NoCandidates = true
		}
		if localErr.retryAfter > ev.RetryAfter {
			ev.RetryAfter = localErr.retryAfter
		}
	}
	lower := strings.ToLower(ev.ErrorText)
	if strings.Contains(lower, "circuit_break") || strings.Contains(lower, "circuit open") || strings.Contains(lower, "no available channel") {
		ev.LocalRoute = true
	}
	return ev
}

func circuitRescueWaitEnabled() bool {
	enabled, err := op.SettingGetBool(model.SettingKeyRelayCircuitRescueWait)
	return err == nil && enabled
}

// firstTokenTimeoutSwitchChannelEnabled reports the operator switch for 「首字超时后
// 立即换渠道」. Default ON: an unreadable/missing setting must keep the new behaviour
// (switch candidates on a pre-commit first-token timeout) instead of silently
// reverting to the old one on a fresh/partially-migrated deployment.
func firstTokenTimeoutSwitchChannelEnabled() bool {
	enabled, err := op.SettingGetBool(model.SettingKeyRelayFirstTokenTimeoutSwitchChannel)
	if err != nil {
		return true
	}
	return enabled
}

func configuredContentPolicyTerms() []string {
	raw, err := op.SettingGetString(model.SettingKeyRelayContentPolicyKeywords)
	if err != nil {
		return nil
	}
	parts := strings.Split(raw, ",")
	terms := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			terms = append(terms, part)
		}
	}
	return terms
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// applyErrorDecisionEffects performs the runtime side effects selected by the
// unified judge. Cooldowns reuse the existing breaker hold machinery; hard key /
// channel disable follows axonhub channel_auto_disable.go's immediate-cache-update
// shape instead of waiting for the next operator action.
func applyErrorDecisionEffects(decision errorjudge.Decision, channelID, keyID int, modelName, endpoint, capability string, key model.ChannelKey, noHold bool) {
	customRule := len(decision.RuleID) >= len("custom.") && decision.RuleID[:len("custom.")] == "custom."
	if customRule {
		log.Infof("error judge rule hit channel=%d key=%d rule=%s retry=%s key_effect=%s channel_effect=%s", channelID, keyID, decision.RuleID, decision.Retry, decision.KeyEffect, decision.ChannelEffect)
	}
	// A request dispatched with an older key/generation can finish after an
	// administrator rotated or replaced that key. Its health verdict describes
	// the retired credential, not the live channel/key generation, so neither a
	// new hold nor a persistent channel disable may be applied from it.
	keyObservedCurrent := key.ID != 0 && op.ChannelKeyObservationCurrent(key)
	// Built-in cooldown effects are enforced by the existing key quarantine /
	// runtime telemetry paths. Only operator rules create holds here; otherwise a
	// built-in 429 would double-cool the key and, because hold keys are channel-ID
	// scoped process memory, poison later unrelated traffic in tests and runtime.
	if customRule && decision.Cooldown > 0 && !noHold && keyObservedCurrent {
		scope := ""
		switch {
		case decision.KeyEffect == errorjudge.EffectCooldownKey:
			scope = model.CircuitRuleScopeKey
		case decision.ChannelEffect == errorjudge.EffectCooldownModel:
			scope = model.CircuitRuleScopeModel
		case decision.ChannelEffect == errorjudge.EffectCooldownChannel:
			scope = model.CircuitRuleScopeChannel
		}
		if scope != "" {
			balancer.ApplyHoldScoped(channelID, keyID, modelName, scope, decision.Cooldown, decision.RuleID, endpoint, capability)
			if !op.ChannelKeyObservationCurrent(key) {
				rollbackObservedHold(channelID, keyID, modelName, scope)
			}
		}
	}
	if decision.KeyEffect == errorjudge.EffectDisableKey {
		if err := op.ChannelKeyHardDisable(key, decision.Reason, time.Now().Unix()); err != nil {
			log.Warnf("error judge hard-disable key channel=%d key=%d failed: %v", channelID, keyID, err)
		} else if keyObservedCurrent {
			log.Warnf("error judge hard-disabled key channel=%d key=%d rule=%s reason=%s", channelID, keyID, decision.RuleID, decision.Reason)
		}
	}
	if decision.ChannelEffect == errorjudge.EffectDisableChannel && keyObservedCurrent {
		applied, err := op.ChannelEnabledIfObservedKey(channelID, false, key, context.Background())
		if err != nil {
			log.Warnf("error judge disable channel=%d failed: %v", channelID, err)
		} else if applied {
			log.Warnf("error judge disabled channel=%d rule=%s reason=%s", channelID, decision.RuleID, decision.Reason)
		}
	}
}

// 全关（direct）档 = 熔断彻底关闭（用户拍板）：不论 key/渠道处于何种运行状态都照打，
// 网关不做任何自动停用——内置判据（如 401 强鉴权失效）和熔断错误规则都一样。
// 只有管理员手动停用（enabled=false）与显式配置的 RPM/TPM/并发上限仍生效。
// 本请求自身的判定（重试方式、是否终态、上游 Retry-After）不变，只去掉落库的自动停用副作用。
func localCircuitEffects(ch *model.Channel, d errorjudge.Decision, status int, err error) errorjudge.Decision {
	_, _ = status, err
	if ch == nil || ch.ResolveCircuitMode() != model.CircuitModeDirect {
		return d
	}
	if d.KeyEffect == errorjudge.EffectDisableKey {
		d.KeyEffect = errorjudge.EffectNone
	}
	if d.ChannelEffect == errorjudge.EffectDisableChannel {
		d.ChannelEffect = errorjudge.EffectNone
	}
	return d
}
