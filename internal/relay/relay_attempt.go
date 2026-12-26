package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/helper"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// recordAttemptProxy annotates a forwarding attempt with the egress route it used
// (direct, or a specific proxy incl. its scheme + host). The proxy metadata is
// app-layer channel config, not an outbound byte, so this never touches the
// upstream request's TLS/header shape. Only real forward attempts carry a route.
func recordAttemptProxy(span *balancer.AttemptSpan, channel *dbmodel.Channel) {
	if span == nil || channel == nil {
		return
	}
	if !channel.Proxy {
		span.SetProxy(false, "", "", "")
		return
	}
	info, err := helper.ChannelProxyInfoFor(channel)
	if err != nil {
		// Proxy configured but its URL is unusable — still record that a proxy was
		// intended so the log never mislabels this attempt as a direct route.
		span.SetProxy(true, info.Source, info.Scheme, info.Host)
		return
	}
	span.SetProxy(info.Used, info.Source, info.Scheme, info.Host)
}

// endAttemptSpan 结束这次尝试的审计 span，并把记账用的等待时间起点收紧到「真的发包」。
//
// AttemptSpan 从 StartAttempt 起表，那时还在做本地准备（适配器转换、序列化、建 HTTP
// 客户端、闸门排队）——那段时间没有等上游，不属于渠道 wait_time。span.End 会把它算进
// attempt.Duration，也就是记到渠道的等待时间里。所以这里改用「发出请求」→「上游交互结束」
// 这一段重算，只覆盖 Duration 这一个账面字段：status/msg/审计/熔断器用的 span.Duration() 一律不变。
//
// 结束时刻用 attempt() 在 forward() 返回处捕获的 attemptEndAt，不是调用本函数时的墙钟：
// 失败分支在 endAttemptSpan 之前还做了失败归因 / 重复拒绝检查（本地落库），那段也不是在等上游。
//
// 没发过包（本地准备就失败）的尝试没有渠道等待时间，记 0：从起表到失败的那段是
// 我们自己没准备好，不是渠道慢。
func (ra *relayAttempt) endAttemptSpan(span *balancer.AttemptSpan, status dbmodel.AttemptStatus, statusCode int, msg string) {
	if span == nil {
		return
	}
	before := 0
	if ra != nil && ra.iter != nil {
		before = len(ra.iter.Attempts())
	}
	// 本次尝试自己「最后一次真的发出」的摘要，随 span.End 一起落到这条 attempt 上。
	span.SetCacheSummary(ra.takeOutboundCacheSummary())
	span.End(status, statusCode, msg)
	if ra == nil || ra.iter == nil {
		return
	}
	attempts := ra.iter.Attempts()
	// span.End 是幂等的：已经 End 过就不会再追加一行，这时没有「本次尝试」
	// 可改，碰最后一行会抹掉别人的时长。
	if len(attempts) <= before {
		return
	}
	// 发包不在本层观测范围（chat→images 桥）：保留 span 自己的计时。
	if ra.metrics != nil && ra.metrics.attemptDispatchUnobserved {
		return
	}
	// 用时 = 这次尝试在 forward() 返回处捕获的结束时刻 − 真的发包时刻。两个时刻都
	// 非零才记账；没发包（本地准备就失败）的尝试记 0，与旧口径一致。
	// 不在这里取墙钟：endAttemptSpan 之前还夹着失败归因 / 重复拒绝检查等本地工作
	// （含落库），那几段也不是在等上游。
	wait := time.Duration(0)
	if ra.metrics != nil && !ra.metrics.attemptDispatchAt.IsZero() && !ra.metrics.attemptEndAt.IsZero() {
		wait = ra.metrics.attemptEndAt.Sub(ra.metrics.attemptDispatchAt)
	}
	attempts[len(attempts)-1].Duration = int(wait.Milliseconds())
}

// attemptGateContext 返回「这次尝试还该不该继续等」所依据的上下文。
//
// 它就是本轮的 c.Request，因此同时携带客户端断开与救援/总钟取消：闸门排队期间
// 只要它被取消，就立刻停止等待（绝不把一个已经走掉的调用端的位子继续排队占着）。
func (ra *relayAttempt) attemptGateContext() context.Context {
	if ra == nil || ra.c == nil || ra.c.Request == nil {
		return context.Background()
	}
	return ra.c.Request.Context()
}

// appendGateCandidates 把这一波被闸门拒掉的渠道并进整轮排队候选集：按渠道 ID 去重，
// 上限配置以最后一次看到的为准（同一渠道不会重复探测）。dst 原切片不 shorten。
func appendGateCandidates(dst, src []balancer.GateCandidate) []balancer.GateCandidate {
	for _, candidate := range src {
		if candidate.ChannelID <= 0 {
			continue
		}
		merged := false
		for i := range dst {
			if dst[i].ChannelID == candidate.ChannelID {
				dst[i] = candidate
				merged = true
				break
			}
		}
		if !merged {
			dst = append(dst, candidate)
		}
	}
	return dst
}

func wireModelForItem(ch *dbmodel.Channel, item dbmodel.GroupItem) string {
	if !item.UpstreamResolved && ch != nil {
		if wire, ok := dbmodel.ModelMappingLookup(ch.ModelMapping, item.ModelName); ok {
			return wire
		}
	}
	return item.ModelName
}

func (ra *relayAttempt) resolveRuntimeModel() string {
	if ra == nil {
		return ""
	}
	if ra.wireModel != "" || ra.relayRequest == nil {
		return ra.wireModel
	}
	return runtimeModelForChannel(ra.channel, ra.internalRequest)
}

// estInputTokensForGate 把入站请求体字节数折算成渠道 TPM 闸门的估算输入 tokens。
// len/4 口径：仓内既有近似（modelverify/fingerprint/detector.go:151、feature.go:122），
// tier-1 接受误差；精确 tiktoken 输入计数留作第二档（见 balancer/channel_gate.go 头注释）。
func estInputTokensForGate(internalRequest *model.InternalLLMRequest) int64 {
	if internalRequest == nil {
		return 0
	}
	return estInputTokensForBodyBytes(int64(internalRequest.RawInboundBodyBytes))
}

func estInputTokensForBodyBytes(size int64) int64 {
	if size <= 0 {
		return 0
	}
	return size / 4
}

// localUndispatchedClientError reports a deterministic local 4xx rejection that
// happened before any bytes reached the upstream. Such a rejection is about the
// request/configuration, never evidence against the selected key or channel
// health, so callers must not charge key/channel health side effects.
func localUndispatchedClientError(err error, statusCode int, upstreamResponded, dispatched bool) bool {
	if err == nil || upstreamResponded || dispatched {
		return false
	}
	if upstreamErrorOf(err) != nil {
		return false
	}
	status := statusCode
	if status == 0 {
		if s, _, _, ok := relayErrorDetails(err); ok {
			status = s
		}
	}
	return status == http.StatusBadRequest
}

// attempt 统一管理一次通道尝试的完整生命周期
func (ra *relayAttempt) attempt() attemptResult {
	runtimeModel := ra.resolveRuntimeModel()
	if creativeScope(relayAttemptGin(ra)) != nil && ra.shouldBridgeImageGenerationToImages() {
		return attemptResult{Err: errCreativeNotAdmitted, Fatal: true}
	}

	// 渠道级硬限流闸门（见 balancer/channel_gate.go）：真正发往上游之前，先原子地占住
	// 本渠道的「并发位 + RPM 滑动窗口名额」。占不到就不是「失败」，是「此刻发不出去」——
	// 先于 StartAttempt 返回，所以不会留下半个 span，也不会记任何错误统计/熔断/健康分。
	// 闸门只按渠道计数，所以它用的是 BeginRuntimeAttempt 的同一个 channel。
	// maxWait=0：占不到位立即退，排队统一在 Handler 收尾按渠道排队配置只做一次。
	gateCtx := ra.attemptGateContext()
	clientGone := func() bool { return gateCtx.Err() != nil }
	releaseGate, gateReason := balancer.AdmitChannelGate(gateCtx, ra.channel.ID, ra.channel.MaxConcurrent, ra.channel.RPMLimit, ra.channel.TPMLimit, estInputTokensForGate(ra.internalRequest), 0, clientGone)
	if gateReason != "" {
		if releaseGate != nil {
			releaseGate.Release()
		}
		// 审计留给主循环（iter.Skip），这里把「没发，为什么没发」连渠道一起交回去。
		return attemptResult{
			Skipped:    true,
			SkipReason: gateReason,
			GateSkippedChannels: []balancer.GateCandidate{{
				ChannelID:      ra.channel.ID,
				MaxConcurrent:  ra.channel.MaxConcurrent,
				RPMLimit:       ra.channel.RPMLimit,
				TPMLimit:       ra.channel.TPMLimit,
				QueueSize:      ra.channel.QueueSize,
				QueueTimeoutMs: ra.channel.QueueTimeoutMs,
			}},
		}
	}
	// 票的所有者锁在这次 attempt 上（relayAttempt.gateTicket）：封口不在这里拍板，而在实际
	// 发送层 relayAttempt.sendRequest 紧贴真实 Do 之前，所以下面任何一步本地构造/准备失败
	// 或发送前取消都还是未封口票，这个 defer 的 Release 会把 RPM/TPM 预占精确退还。
	//
	// 第一层释放保险：成功/失败/客户端断开/流中断/panic 都会经过这个 defer。
	// releaseGate 幂等，和后面 BeginRuntimeAttempt 自己的 finish closure 互不依赖。
	if releaseGate != nil {
		ra.gateTicket = releaseGate
		defer releaseGate.Release()
	}

	span := ra.iter.StartAttempt(ra.channel.ID, ra.usedKey.ID, ra.channel.Name)
	span.SetRouteScope(ra.metrics.RequestEndpoint, ra.routingCapabilityKey())
	recordAttemptProxy(span, ra.channel)
	// 每次 attempt 重新起算「真的发包」时刻：上一次尝试的时刻不能留到这一次
	// （否则本地准备就失败的尝试会拿着上一次的时长记账）。
	ra.metrics.resetAttemptDispatch()
	// 摘要同理：上一次尝试的暂存/已发摘要绝不能飘到这一次的 attempt 上。
	ra.metrics.clearOutboundCacheSummary()
	finishRuntimeAttempt := balancer.BeginRuntimeAttempt(ra.channel.ID, ra.usedKey.ID, runtimeModel)
	defer finishRuntimeAttempt()
	// 凭据脱敏: 每次 attempt 自己的 session (占位符映射随 attempt 丢弃), attempt 返回即释放 VM。
	defer ra.redactClose()

	// 转发请求。字节出门口不在这里：票已经交给这次 attempt（ra.gateTicket），由实际发送层
	// relayAttempt.sendRequest 在本地 URL/body/头/HTTP client 全部构造成功、紧贴真实 Do 之前
	// 封口（feat/rpm-tpm 口径：封口后 RPM/TPM 名额不再退还，成败/超时都计数）。
	// 所以 forward() 里准备/构造失败、发送前取消都是未封口票，交给上面的 Release 精确退还。
	statusCode, fwdErr := ra.forward(span)

	// 上游交互到 forward() 返回就结束了。此后的本地工作（collectResponse 里的同步
	// 会话写库、日志落盘、渠道记账、故障转移决策）不是这次上游请求的耗时，不能
	// 算进 use_time / wait_time 和 attempt.Duration：在这里钉死一个结束时刻（见
	// RelayMetrics.markUpstreamEnd），后面全部用它。
	endedAt := time.Now()
	ra.metrics.markUpstreamEnd(endedAt)
	usedAt := endedAt.Unix()

	if fwdErr == nil {
		// ====== 成功 ======
		// 计时先收口，再跑尾巴（Track 1，2026-12）：collectResponse 会同步写会话表，
		// 那段本地耗时不属于上游请求。所以先把这次尝试的审计 span 结束——
		// endAttemptSpan 用 forward() 返回处捕获的结束时刻算 Duration
		// （metrics.attemptEndAt），而不是调用它时的墙钟。
		// 收口的顺序是硬要求：span.End 之后再用 setter 会被静默丢掉，所以
		// SetOutputIncompleteReason（以及 endAttemptSpan 内的 SetCacheSummary）
		// 必须继续排在它前面。
		// 纯观测: 流式分支若已记下输出不完整, 带到审计 span 上; 状态/消息/返回值一律不变。
		span.SetOutputIncompleteReason(ra.outputIncompleteReason)
		ra.endAttemptSpan(span, dbmodel.AttemptSuccess, statusCode, "")
		ra.commitSuccessfulResponseObservation()
		// 失败/取消/被跳过的尝试不走这条分支，所以不计入 RPM。无论渠道有没有配
		// RPMLimit 都记：渠道页要显示「本分钟 N」实时值，口径与 sub2api 的
		// current_rpm 一致（那边也是所有转发成功都计数）；限流判定只在配了上限时读它。
		// 渠道测试/模型检测也计（用户 2026-11-27 拍板，fix-1127）：测试走的就是
		// 真实转发链路、花的是渠道真实名额，「层层约束」口径下与正常请求同一计数点。
		costDelta := ra.metrics.Stats.InputCost + ra.metrics.Stats.OutputCost
		op.ChannelKeyRecordUse(ra.usedKey, statusCode, usedAt, costDelta)
		// 熔断/健康成功必须与观察到的 Key 代际在同一提交边界内：旧代迟到的 2xx
		// 不能清掉新代刚建立的合法保护，也不能覆盖新代的粘性记录。
		successApplied := balancer.RecordObservedSuccess(ra.channel.ID, ra.usedKey.ID, runtimeModel, ra.metrics.RequestEndpoint, ra.routingCapabilityKey(), balancer.AttemptRuntimeMetrics{
			Duration:     span.Duration(),
			FirstToken:   firstTokenDurationSince(ra.metrics.FirstTokenTime, span.StartedAt()),
			OutputTokens: ra.metrics.Stats.OutputToken,
			Stream:       internalRequestPrefersStream(ra.internalRequest),
		}, ra.apiKeyID, ra.clientSessionKey, ra.usedKey)
		// TPM 第一档：观测到的输出 tokens 进渠道滑动窗口（feat/rpm-tpm）。
		// 渠道 TPM 是渠道级真实消耗，旧 Key 的迟到 2xx 也真的在渠道上产生了
		// 输出 token，所以必须在代际守卫之外记账；健康/保护/粘性仍只由
		// successApplied（观察到的凭据代际仍是当前代际）决定，绝不污染新 Key。
		balancer.RecordChannelTPMOutput(ra.channel.ID, ra.metrics.Stats.OutputToken)
		if successApplied {
			// 会话保持：更新粘性记录（仅当该请求参与 sticky；轮询模式纯优化型会话不写，保证轮转）
			if ra.stickyEnabled {
				balancer.SetStickyWithSessionKeyGeneration(ra.apiKeyID, ra.requestModel, ra.iter.StickySessionKey(ra.clientSessionKey), ra.channel.ID, ra.usedKey.ID, channelKeyCredentialGeneration(ra.channel, ra.usedKey))
			}
		}

		ra.metrics.ParamOverride = paramOverrideValue(ra.channel.ParamOverride)

		return attemptResult{Success: true, StatusCode: statusCode}
	}

	// ====== 失败 ======
	// 第三道钟: 这次失败若是"整次请求预算到点"造成的取消, 换成具名错误, 让日志/指标/调用端
	// 错误都指向真实原因; 调用端自己的取消照旧保留原有归因。
	if errors.Is(fwdErr, errRescuePlanRevoked) {
		ra.endAttemptSpan(span, dbmodel.AttemptSkipped, 0, errRescuePlanRevoked.strategy)
		return attemptResult{Err: errRescuePlanRevoked, Fatal: true}
	}
	fwdErr = ra.classifyTotalTimeout(fwdErr)
	recordStatusCode := attemptStatusCode(statusCode, fwdErr)
	committed := ra.wroteMeaningfulDownstream
	decision := judgeFailureEvidence(fwdErr, recordStatusCode, ra.upstreamResponded, committed)
	if sc := creativeScope(relayAttemptGin(ra)); sc != nil {
		sc.observe(decision, fwdErr, committed)
	}
	// 同用户同内容重发（next-1130 第 2 件）：这一次若被上游按结构化政策拒绝，抢在失败
	// 响应发客户端之前同步落表（原请求仍走下面的既有救援/安全出口，本调用不改终态）。
	// 判定只认解析出来的 envelope 里精确的政策码，普通 4xx/5xx/客户端中断都不写。
	notePolicyReplayDenial(ra.relayRequest, fwdErr, recordStatusCode, ra.channel.ID)
	dispatched := ra.metrics != nil && !ra.metrics.attemptDispatchAt.IsZero()
	localNoDispatch := localUndispatchedClientError(fwdErr, recordStatusCode, ra.upstreamResponded, dispatched)
	keyCurrent := observedChannelKeyCurrent(ra.usedKey)
	if !localNoDispatch && !committed {
		ra.metrics.recordKeyFailure(ra.usedKey, recordStatusCode, usedAt, fwdErr, decision)
	}
	if !localNoDispatch {
		effects := localCircuitEffects(ra.channel, decision, recordStatusCode, fwdErr)
		applyErrorDecisionEffects(effects, ra.channel.ID, ra.usedKey.ID, runtimeModel, ra.metrics.RequestEndpoint, ra.routingCapabilityKey(), ra.usedKey, ra.channel.DisableCircuitBreaker)
	}
	span.SetOutputIncompleteReason(ra.outputIncompleteReason)
	ra.endAttemptSpan(span, dbmodel.AttemptFailed, recordStatusCode, attemptAuditMessage(ra.upstreamResponded, recordStatusCode, fwdErr, attemptAuditSecrets(ra.channel, ra.usedKey.ChannelKey)...))
	ra.rememberArchiveAttemptIfDispatched(dispatched || (ra.metrics != nil && ra.metrics.attemptDispatchUnobserved))

	// Built-in channel-health counting keeps the existing status whitelist. Operator
	// rules may explicitly upgrade a normally non-channel failure (for example a
	// provider-specific 400) to record_failure; the unified judge owns that override.
	breakerCounted := !localNoDispatch && decision.CountFailure && (shouldRecordBreakerFailure(recordStatusCode, fwdErr) || strings.HasPrefix(decision.RuleID, "custom."))
	if breakerCounted && ra.channel.ResolveCircuitMode() != dbmodel.CircuitModeDirect {
		recordObservedProtection(ra.channel, ra.usedKey.ID, ra.apiKeyID, ra.clientSessionKey, runtimeModel,
			ra.metrics.RequestEndpoint, ra.routingCapabilityKey(), recordStatusCode, fwdErr, span.Duration(), ra.usedKey)
		if keyCurrent && ra.iter != nil && ra.iter.IsStickyChannel(ra.channel.ID) {
			balancer.ClearStickyWithSessionKey(ra.apiKeyID, ra.requestModel, ra.iter.StickySessionKey(ra.clientSessionKey))
			log.Infof("cleared sticky route for api key %d model %s after channel %s failure", ra.apiKeyID, ra.requestModel, ra.channel.Name)
		}
	} else {
		log.Infof("skip circuit breaker failure count for channel %s model %s: %v", ra.channel.Name, runtimeModel, loggedFailureMessage(fwdErr, attemptAuditSecrets(ra.channel, ra.usedKey.ChannelKey)))
	}

	ra.metrics.ParamOverride = paramOverrideValue(ra.channel.ParamOverride)

	// committed reflects whether real content already reached the client. It gates
	// whole-stream failover, NOT ra.c.Writer.Written(): the deferred-commit path may
	// have flushed only ignorable SSE comment heartbeats (Written()==true) while the
	// message envelope was still buffered — that stream can still fail over cleanly.
	// Only once meaningful content is flushed do we lose the ability to switch
	// channels and must instead surface the failure as an in-band error event.
	ra.settleCommittedFailure(committed, fwdErr, localNoDispatch, ra.usedKey, recordStatusCode, usedAt)
	return attemptResult{
		Success:    false,
		Written:    committed,
		Err:        fmt.Errorf("channel %s failed: %w", ra.channel.Name, fwdErr),
		StatusCode: recordStatusCode,
		// An encrypted-reasoning refusal is worth one more try on another channel even
		// when it arrived as a mid-stream error event rather than a 4xx, because the
		// rejection is deterministic per ciphertext: a different channel may accept it.
		// The !committed guard is not negotiable — once real content reached the client a
		// replay would duplicate output, so the refusal is only remembered, never retried.
		Retryable:      !committed && decision.Retry != errorjudge.RetryNone,
		RetryDirection: decision.Retry,
		Fatal:          isDeterministicClientRejection(fwdErr) || decision.Category == errorjudge.CategoryContentPolicy || decision.Category == errorjudge.CategoryClientError,
		RetryAfter:     upstreamRetryAfter(fwdErr),
		// A03：本轮是否拿到「额度永久耗尽」的明确判定（不是普通 429）。
		// 只用于本请求内不再重打这把 Key，不改 CandidateRotation 的换 Key/换渠道语义。
		KeyQuotaExhausted: isExhaustedQuotaWithoutRetryWindow(upstreamErrorOf(fwdErr)),
	}
}

// isRetryableResponsesStreamRejection widens the mid-stream retry set to encrypted-reasoning
// refusals. isRetryableUpstreamStreamError only recognises "upstream stream ended without
// internal response", so a 200+SSE invalid_encrypted_content event previously never
// qualified for failover even when nothing had been sent to the client yet. Callers must
// still combine this with !wroteMeaningfulDownstream.
func isRetryableResponsesStreamRejection(err error) bool {
	if err == nil {
		return false
	}
	return isResponsesEncryptedContentError(err.Error())
}

func shouldTryNextChannelKey(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests
}

func shouldRecordBreakerFailure(_ int, err error) bool {
	if err == nil || errors.Is(err, errRunningRequestRescue) {
		return false
	}
	var frameErr *upstreamStreamFrameError
	if errors.As(err, &frameErr) {
		// SSE 带内错误帧：分类权交内部裁判（Fusion 三轮中危 4）——政策拒绝/无效请求
		// CountFailure=false 不进熔断，上游真故障照进。通用哨兵（无诊断）按失败计。
		return judgeFailureEvidence(err, 0, true, false).CountFailure
	}
	var failedTerm *upstreamStreamFailedTerminalError
	if errors.As(err, &failedTerm) {
		return judgeFailureEvidence(err, 0, true, false).CountFailure
	}
	if isClientAbortError(err) {
		return false
	}
	if isCandidateRotationUpstreamError(upstreamErrorOf(err)) {
		// Quota/balance/model-availability refusals belong to this key+model, not to
		// the request shape. RecordRuntimeFailure / RecordFailureWithStatusScoped are
		// scoped to channel+key+model, so counting here only cools this credential's
		// copy of the model and never the channel's sibling models. Without this
		// bypass the model_not_found body's generic invalid_request_error marker would
		// veto the record and the per-model circuit could never learn the mismatch.
		return true
	}
	if isRetryableUpstreamStreamError(err) {
		// Transient empty-stream failures are retried by the automatic rescue loop (paced and
		// bounded per channel), not in place,
		// so counting each retry toward the breaker / runtime health would trip a
		// healthy channel ~3x sooner and skew capacity ranking. Let the retry +
		// final request error surface it instead of poisoning channel health.
		return false
	}
	if isContextWindowError(err) {
		// Deterministic client error (prompt exceeds the model's context window):
		// counting it would trip the channel's breaker on perfectly healthy capacity
		// and block later well-sized requests. Never charge it to channel health.
		return false
	}
	if isRequestInvalidUpstreamError(err) {
		// Deterministic request-shape rejection (invalid_request_error /
		// INVALID_ARGUMENT / FAILED_PRECONDITION / body-deserialize failure): the
		// upstream refused THIS request's shape, not because the channel is unhealthy.
		// Charging it to the breaker benches a perfectly good channel for a
		// client/gateway-shape mismatch and shrinks the failover pool — exactly how a
		// strict channel (ele-deepseek) got benched by a malformed parallel-tool-call
		// request, starving the round-robin that should have routed around it. Failover
		// still tries a more lenient channel; the strict one stays available for
		// well-formed requests. Mirrors CLIProxyAPI's isRequestInvalidError.
		return false
	}
	return true
}
