package relay

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// Handler 处理入站请求并转发到上游服务
func Handler(inboundType inbound.InboundType, c *gin.Context) {
	handlerImpl(inboundType, c, nil)
}

// HandlerForChannelTest 是渠道测试/模型检测的**进程内**入口（用户 2026-11-26 拍板，
// 学 new-api controller/channel-test.go 的 testChannel）：内部构造请求上下文、直接
// 指定被测渠道，走与正常转发同一套适配器/转换/发送代码。与 HTTP 入口的差异全部
// 是「不碰用户侧」：
//   - 不经过 API Key 鉴权（合成上下文根本没有 key，身份全零值）；
//   - 不走路由选渠道：候选只有 testChannel 这一个（完整 Channel 值，保住「测试接口」
//     派生副本），不跳渠道、无兜底分组、无救援回合；
//   - 不占用户额度、不受用户/分组限额（计费闸门整段跳过，费用仍照记进转发日志）；
//   - 不注入提示词规则（检测题目必须原样到达上游）；
//   - 渠道 RPM 照计（fix-1127 用户拍板「层层约束」：测试花的是渠道真实名额，
//     与正常请求同一计数点，见 balancer/channel_gate.go 口径）；
//   - 渠道停用不拦（测一条停用渠道是合法操作）；
//   - 转发日志标记 request_source=model_test。
//
// 它不出现在任何 HTTP 路径上，只有进程内 Go 代码（modeltest）能调。
func HandlerForChannelTest(inboundType inbound.InboundType, c *gin.Context, testChannel dbmodel.Channel) {
	handlerImpl(inboundType, c, &testChannel)
}

func handlerImpl(inboundType inbound.InboundType, c *gin.Context, testChannel *dbmodel.Channel) {
	// 解析请求。解析失败的审计在 parseRequest 内部的两个静默点补（读体失败/入站转换
	// 失败）；Validate/空请求那类错误 parseRequest 自己已落行，这里不再补，避免双写。
	internalRequest, inAdapter, err := parseRequest(inboundType, c)
	if err != nil {
		return
	}
	supportedModels := c.GetString("supported_models")
	anthropicAliases := prepareAnthropicModelCompatibility(inboundType, internalRequest)
	if !isSupportedRequestModel(supportedModels, internalRequest.Model, anthropicAliases) {
		// 同一个"上游未被触达"的窗口：白名单拒绝过去也只写 400、不落日志。先落库再写响应，
		// 响应体与改动前逐字节一致（savePreRoutingFailureRelayLog 不碰 c.Writer）。
		savePreRoutingFailureRelayLog(c.Request.Context(), c, inboundType, internalRequest, preRoutingModelNotSupported, dbmodel.RelayLogErrorCodeModelNotSupported, http.StatusBadRequest, "model not supported")
		writeRelayErrorPreStream(c, inboundType, http.StatusBadRequest, "invalid_request_error", "model_not_supported", "model not supported")
		return
	}

	requestModel := internalRequest.Model
	apiKeyID := c.GetInt("api_key_id")
	userID := c.GetInt("user_id")

	// 发上游前决策模型风控审查（feat/request-audit / next-1129b）：设置读一次就是本请求的
	// 审查快照（范围三档：关闭 / 全局 / 指定渠道）。判断点不在选路前，而是在下面每个
	// **实际候选业务渠道确定之后、发包之前**——业务渠道 ID 才决定这一笔要不要审，所以
	// 救援从未指定渠道换到指定渠道时会在这里首次触发审查。内部测试请求（渠道测试/模型
	// 检测）不审查：检测题目必须原样到达上游。
	var requestAudit *requestAuditPlan
	if internalTestChannelNil(testChannel) {
		requestAudit = loadRequestAuditPlan(c.Request.Context(), apiKeyID)
	}
	// 同用户同内容重发本地拦截（next-1130 第 2 件）：入站内容已经读完，指纹取客户端原样
	// 正文的**完整有序内容**（不是 24KB 审查取样）。拿不到完整内容就 nil，沿原路径。
	// 内部测试请求（渠道测试/模型检测）不拦：检测题目必须原样到达上游。
	var policyReplay *policyReplayPlan
	if internalTestChannelNil(testChannel) {
		policyReplay = loadPolicyReplayPlan(userID, apiKeyID, c.GetHeader("Content-Type"), internalRequest.RawRequest)
	}
	clientSession := deriveManagedClientSessionInfo(c.Request.Header, internalRequest)
	clientSessionKey := clientSession.Key

	// 渠道测试/模型检测（HandlerForChannelTest 进程内入口）：候选只有被测的那
	// 一个渠道，不走常规选路、无兜底。值是完整 Channel（含「测试接口」下拉派生
	// 出的 Type 副本），不能按 ID 回缓存查；HTTP 入口永远拿不到它（参数为 nil）。
	internalTestChannel := testChannel

	// 获取通道分组（status/message 只在非测试分支里有意义，err 是 parseRequest
	// 传下来的错误变量，这里沿用不再重新声明）
	var routeResult routeGroupResult
	var status int
	var message string
	if internalTestChannel != nil {
		routeResult = routeGroupResult{
			Group: dbmodel.Group{
				Name: requestModel,
				Items: []dbmodel.GroupItem{{
					ChannelID:     internalTestChannel.ID,
					ModelName:     requestModel,
					Priority:      internalTestChannel.Priority,
					Weight:        1,
					RoutingWeight: 1,
				}},
			},
		}
		// 红队实验（进程内）可以给这次检测显式标记一个模拟方案：只把 ID 挂到 routeResult 上，
		// 让下面的提示词规则读取与脱敏范围判定按这个方案走。没标记 = 行为一字不变；
		// 标记只在内测入口被读（testChannel 非 nil），公共 HTTP 入口永远拿不到它。
		if planID := InternalTestSimulatedPlanID(c); planID > 0 {
			routeResult.AccessPlan = &dbmodel.AccessPlan{ID: planID}
		}
	} else {
		routeResult, status, message, err = selectRouteGroup(c, apiKeyID, requestModel, anthropicAliases...)
		if err != nil || status != 0 {
			if message == "" && err != nil {
				message = err.Error()
			}
			saveRouteSelectionFailureRelayLog(c.Request.Context(), c, inboundType, internalRequest, routeSelectionUnconfigured, status, message)
			writeRelayErrorPreStream(c, inboundType, status, "api_error", "", message)
			return
		}
	}
	requestAudit = requestAudit.bindPlan(c, routeResult.AccessPlan) // 方案维度范围：只补设这一次，不二次选档
	preferStreamRouting := internalRequestPrefersStream(internalRequest)
	group := enrichGroupForSmartRouting(c.Request.Context(), routeResult.Group, preferStreamRouting)
	// 内部渠道测试里只有 Creative（带标记）会改写超时口径：首字死线归零、整次上限放宽到
	// 不早于调用方死线。没有标记的请求（普通测试与真实用户流量）拿到的是原样分组；
	// 判定还要求 internalTestChannel 非空，HTTP 入口永远进不来。
	if internalTestFirstTokenBypass(c, internalTestChannel) {
		group = internalTestGroupTimings(c, group)
	}

	// 创建迭代器（策略排序 + 粘性优先）。stickyEnabled 按「分组模式 + 会话来源」分级：
	// 轮询/负载均衡模式下纯优化型会话(prompt_cache_key / oct 自造指纹)不 sticky、走真轮询，
	// previous_response_id / 线程会话等需正确性的来源仍 sticky。填充优先模式全程 sticky。
	stickyEnabled := routeStickyEnabled(group.Mode, clientSession.Source)
	iter := balancer.NewIteratorWithSession(group, apiKeyID, requestModel, clientSessionKey, stickyEnabled)
	iter.PrioritizeChannels(nativeProtocolChannelIDs(c.Request.Context(), inboundType, group.Items))
	prioritizeResponsesSessionOwner(c.Request.Context(), iter, internalRequest, apiKeyID, userID)
	if iter.Len() == 0 {
		saveRouteSelectionFailureRelayLog(c.Request.Context(), c, inboundType, internalRequest, routeSelectionNoCandidates, http.StatusServiceUnavailable, "no available channel")
		writeRelayErrorPreStream(c, inboundType, http.StatusServiceUnavailable, "api_error", "no_available_channel", "no available channel")
		return
	}

	// 初始化 Metrics
	metrics := NewRelayMetrics(apiKeyID, userID, c.GetString("request_ip"), requestModel, internalRequest)
	if internalTestChannel == nil {
		metrics.quota, err = admitRelayUserQuota(c, requestModel)
		if err != nil {
			writeRelayErrorPreStream(c, inboundType, relayUserQuotaErrorStatus(err), "api_error", "user_quota", err.Error())
			return
		}
	} else {
		// 内部测试请求不占用户额度、不受用户/分组限额：检测没有任何用户资产，
		// 计费闸门（quota admission + 落账扣减）整段跳过；费用照记在转发
		// 日志里（metrics.saveLog 不受影响）。metrics.quota 保持 nil，close() 为空操作。
		metrics.internalTest = true
		metrics.suppressRelayLog = c.GetBool(suppressRelayLogContextKey)
		defer stashInternalResponse(c, metrics)
	}
	defer metrics.quota.close()

	// 提示词规则（feat/prompt-rules）：每请求只读一次，读到的这份就是本请求的规则快照，
	// 串行候选与竞速候选（buildGroupRaceContenders）共用它，不再逐候选回表。
	// 只有 chat 请求会被注入提示词（prompt.Apply 用的是同一个 IsChatRequest 判据），
	// 嵌入/图片请求旧代码从没注入过，所以这里不读规则表：省掉一次必然无用的 DB 查询。
	// 这只影响读取时机，不参与请求分类、选路、救援或熔断判定。
	// 读取失败只记日志并当作「没有规则」照常转发：不给客户端报错、不 500 中止，也绝不
	// 回落旧四层字段（与旧 globalPromptOverride 读不到设置 = 什么都不加同语义；旧算法
	// 只活在 prompt_override_test.go 的 oracle 里）。
	var promptRules []dbmodel.PromptRule
	if internalRequest.IsChatRequest() && (internalTestChannel == nil || routeResult.AccessPlan != nil) {
		// 内部测试请求默认不注入提示词规则：渠道检测的题目必须原样到达上游
		// （旧行为：modeltest 探针从不过 prompt.Apply；行为探针还专门要扣除
		// 注入文字才能评分，见 ProbeSender.InjectedFamilies 的注释）。唯一的例外是
		// 红队实验显式标记了模拟方案——那种检测要验证的正是方案规则本身，不读规则表
		// 就什么都测不到（标记只在内测入口生效，见 MarkInternalTestSimulatedPlan）。
		promptRules = loadPromptRulesOrNone(c.Request.Context(), "handler")
	}

	// 客户端识别: 原样快照调用端 User-Agent(落库时 512 截断)。纯观测字段——
	// 出站 UA 仍由 header 默认值统一覆盖, 这里只回答"谁在调用"。
	metrics.RequestUserAgent = c.Request.UserAgent()
	requestEndpoint := endpointNameForInbound(inboundType, c.Request.URL.Path)
	metrics.SetRequestEndpoint(requestEndpoint, c.Request.URL.Path)
	metrics.SetAccessPlan(routeResult.AccessPlan, routeResult.AccessRouteRule, routeResult.AccessRouteUsed)
	metrics.SetClientSession(clientSession)
	// 调试模式：记入站请求头（凭据隐藏）和这次选路的原因。关闭时两行都是空操作。
	metrics.enableDebugCapture(c.Request.Header)
	metrics.debugRoute("primary", group, iter, stickyEnabled)

	// 派生可被管理员或内部终止的请求上下文
	clientRequest := c.Request
	relayCtx, relayCancel := context.WithCancel(clientRequest.Context())
	originalRequest := clientRequest.WithContext(relayCtx)
	c.Request = originalRequest

	// 创建实时请求状态，立即推送 "running" 给 SSE 订阅者。用户/Key 的名字从鉴权中间件放好的
	// 上下文里取（只有名字、没有原始 Key）：和 ID 在同一把锁内一次写入，首次广播就带名字。
	requestState := newRequestStateWithNames(requestModel, requestEndpoint, userID, apiKeyID,
		requestOwnerNames{User: c.GetString("user_name"), APIKey: c.GetString("api_key_name"), UserAgent: c.Request.UserAgent()}, relayCancel)

	base := captureAttemptBase(internalRequest)

	// Episode gate (见 rescue_episode.go): 在正式遍历开始前，仅凭「原始入站请求」判定这一轮
	// 用户消息是否允许跑机器救援。身份可识别时必得一个可观测的 lease；已被压制(同名消息已耗尽
	// 且尚未恢复)或已有并发同名轮次时 Allowed=false——该请求仍会照常转发每一个正常候选，只是
	// 不再自动救援/自动停机；只有它自己完整成功才会在下面 defer 里解除压制。
	var rescueLease *rescueEpisodeLease
	if internalTestChannel == nil {
		// 内部测试请求不参与救援回合：episode 允许/压制状态对一次「钉死渠道」
		// 的检测没有意义，也不能让它触发任何换家重发。
		rescueLease = acquireRescueEpisode(apiKeyID, userID, requestEndpoint, requestModel, c.Request.Header, internalRequest)
	}

	h := newHandlerRelayPhases(
		c, inboundType, inAdapter, internalRequest, metrics,
		apiKeyID, userID, requestModel, clientSessionKey, clientSession,
		stickyEnabled, iter, requestState, group, policyReplay,
		internalTestChannel, anthropicAliases, preferStreamRouting, routeResult, originalRequest,
		base, rescueLease, requestEndpoint, requestAudit, promptRules,
	)
	h.initRoutingTrace()
	defer h.finishRoutingTraceOnExit()
	// The attempt context is disposable; the client/rescue deadline remains its parent.
	h.beginControlledAttempt = func() func() {
		parent := h.c.Request
		attemptCtx, cancel := context.WithCancel(parent.Context())
		// R10: an attempt started BEFORE the intervention hold exists (a pre-hold candidate
		// on a later key) would otherwise be a plain WithCancel child of the client context
		// with no server-side clock — the rescue deadline timer is not armed yet and cannot
		// cancel it, and the sweep guard only runs between attempts. Pre-hold attempts are
		// therefore bounded by a stoppable cancel timer at recoveryStartedAt+autoRescueCap
		// so the ONE automatic-recovery window holds for the whole request. Attempts inside
		// the hold already sit under interventionCtx (its timer fires at the deadline, and
		// armRescueDeadline re-arms it tighten-only on every hold re-entry); the pre-hold
		// cancel timer is stopped by releaseRescueDeadline, so a recovered delivery that
		// commits mid-attempt survives past the cap.
		var stopAttemptDeadline func()
		if !h.recoveryStartedAt.IsZero() && h.interventionCtx == nil {
			// 停机前的候选(started before the intervention hold exists)同样受「这一次救援窗口」约束:
			// 配置预算裁剪 min(配置预算, autoRescueCap)，且此处无 operator(停机之前压根没有 operator)。
			// 否则配置了短预算的请求会先白等满 300s 才进 hold。
			preholdDeadline := rescueWindowDeadline(h.recoveryStartedAt, intervention.NoBreakerRetryBudget(), true, 0, false, 0)
			stopAttemptDeadline = h.req.armAttemptDeadlineCancel(preholdDeadline, cancel)
		}
		h.c.Request = parent.WithContext(attemptCtx)
		h.requestState.bindAttemptCancel(cancel, internalRequestPrefersStream(h.internalRequest))
		return func() {
			h.requestState.bindAttemptCancel(nil, false)
			h.c.Request = parent
			if stopAttemptDeadline != nil {
				stopAttemptDeadline()
			}
			cancel()
		}
	}
	// paceRetryWait honours the upstream's Retry-After before another round of attempts
	// starts. retryAfterFloor is the largest Retry-After seen since the last paced wait: a
	// sweep may mix targets, and a 429 that asked for 2s must not be re-hit just because the
	// attempt after it (a 500 that asked for nothing) overwrote the record. Cross-channel
	// failover WITHIN one sweep is deliberately NOT paced — a different channel is not the
	// throttled one, and switching instantly is the whole point of having a pool. Returns
	// false when the wait was cut short by a cancel (client gone / rescue deadline), leaving
	// the caller's liveness checks to terminate cleanly.
	h.paceRetryWait = func(ctx context.Context) bool {
		if h.retryAfterFloor <= 0 {
			return true
		}
		wait := h.retryAfterFloor
		h.retryAfterFloor = 0
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	defer func() {
		if h.stopInterventionKeepalive != nil {
			h.stopInterventionKeepalive()
		}
		if h.interventionRegistered && h.pendingInterventionID != "" {
			intervention.Cancel(h.pendingInterventionID)
		}
		// Inspect the request context before cleanup cancellation changes it.
		// Rescue cleanup is not an operator/client cancellation.
		// 请求结束时标记最终状态（先判断终态）
		if h.requestSucceeded {
			h.requestState.markSuccess()
		} else if relayCtx.Err() != nil {
			h.requestState.markCanceled()
		} else if h.lastErr != nil {
			h.requestState.markFailed(h.lastErr.Error())
		} else {
			h.requestState.markFailed("request ended without a successful upstream response")
		}
		h.req.releaseRescueDeadline()
		if h.interventionCancel != nil {
			h.interventionCancel()
		}
		h.c.Request = clientRequest
		relayCancel()
	}()

	// startRecovery pins the ONE automatic-recovery window at the first rescuable failure,
	// but ONLY when a machine rescue is actually available for this turn: the episode lease
	// must allow it, the rescue budget must be on, and either the ordinary switch is on or a
	// no-breaker channel was already seen. A bypassed / suppressed turn therefore never starts
	// the clock, so its normal candidates are not bounded by the 300s window. The first
	// successful pin also marks that a machine rescue ran — so a pre-hold budget expiry (no
	// hold ever entered) still suppresses the episode.
	h.startRecovery = func(current time.Time, err error) time.Time {
		if !current.IsZero() {
			return current
		}
		if h.rescueLease == nil || !h.rescueLease.Allowed {
			return current
		}
		if intervention.NoBreakerRetryBudget() <= 0 {
			return current
		}
		if !intervention.Enabled() && !h.sawNoBreakerChannel {
			return current
		}
		pinned := markRecoveryStart(current, err)
		if !pinned.IsZero() {
			h.machineRescueRan = true
		}
		return pinned
	}

	// 请求彻底结束后一次性上报 episode 结果。完整成功(有真实 choices.message/delta 内容，
	// 而不是裸 200 / 仅 usage)才恢复该 episode；否则只要跑过机器救援且既没成功、又不是客户端
	// 主动取消，就压制它。区分靠真正的客户端上下文 clientRequest 而非 relayCtx：
	//   * 客户 cancel      -> clientRequest 已取消  -> 不压制（用户自己重发应重新救援）
	//   * operator 主动中止 -> 只取消 interventionCtx -> 算耗尽，压制
	//   * 机器死线 / 停机  -> 只取消 interventionCtx -> 算耗尽，压制
	//   * operator 走 request-state 的 relayCancel -> relayCtx 取消但 clientRequest 未取消 -> 算耗尽，压制
	// lease 为 nil(身份不可识别)时 Finish 是 nil-safe 的空操作。
	defer func() {
		clientCanceled := clientRequest.Context().Err() != nil
		rescueExhausted := h.machineRescueRan && !h.requestSucceeded && !clientCanceled
		// raceResponseHasContent（另一工兵提供）只看 choices.message/delta，不含 usage：
		// 裸 200/仅统计用量不算「恢复」，只有真正交付了内容才算。
		h.rescueLease.Finish(h.requestSucceeded && raceResponseHasContent(h.metrics.InternalResponse), rescueExhausted)
	}()

runIterator:
	if h.runCandidateSweep() {
		return
	}
	if h.runFallbackRequeue() {
		goto runIterator
	}
	finalErr := h.lastErr
	if finalErr == nil {
		finalErr = routeSelectionErrorFromAttempts(h.allAttempts)
	}
	// 自动救援是所有「可恢复失败」的默认行为（硬规定：429/5xx/超时/半截流 全部要救，守
	// Retry-After、退避重试、换渠道，直到成功或预算用完）：只要还没向客户端提交任何业务内容，
	// 就一直重打。默认配置下它就是开着的（relay_intervention_enabled 默认 true），管理员仍
	// 可用该开关让普通渠道快速失败——这正是该设置原本的语义，不另造第二个开关；无熔断渠道
	// 例外，它们按预算自救（relay_no_breaker_retry_budget_seconds 就是这笔预算，
	// rescueWindowDeadline 仍把它钳在 autoRescueCap 以内）。它也刻意不挂调用端是否要流式——
	// 非流式调用端一样享受救援，只是不发 SSE 心跳（心跳会把 JSON 响应体弄脏）；这正是矩阵里
	// 6×429 被秒回 502 的根因：非流式请求根本进不了救援循环。
	rescueBudget := intervention.NoBreakerRetryBudget()
	rescuable := isRescueableHeldRequest(h.req, h.fatalClientErr, finalErr)
	// 假成功防线: 只要这次失败还救得回来, 就别再发"预内容心跳"。心跳会把响应提交成 HTTP 200,
	// 提交之后再怎么救, 收尾只能写带内错误帧 —— 调用方看到的就是 "200 + 空内容", 比报错更糟。
	// 不提交, 耗尽时才能如实回上游的真实状态码 (429/5xx 透传)。
	if rescuable && !h.req.wroteBusinessData {
		h.req.suppressPreContentKeepalive.Store(true)
	}
	// episode lease 门控所有「隐式」救援分支: 被压制(同名消息已耗尽未恢复)或并发同轮的请求
	// 不得自动重试/自动停机; budget=0 则整个机器救援关闭。显式 operator 动作
	// (operatorRescueRequested)仍然保留。无论是否救援，请求仍会转发每一个正常候选。
	rescueAllowed := h.rescueLease != nil && h.rescueLease.Allowed
	autoRescue := rescuable && rescueAllowed && (intervention.Enabled() || h.sawNoBreakerChannel) && rescueBudget > 0
	manualIntervention := (shouldHoldForOperator(h.req, h.fatalClientErr, finalErr) && rescueAllowed && rescueBudget > 0) ||
		(h.operatorRescueRequested && isRescueableHeldRequest(h.req, h.fatalClientErr, finalErr))
	// Re-entry previously continued rescue blindly even when the latest attempt produced a
	// deterministic (non-rescuable / context-window / malformed-body) error or the rescue
	// budget already died — that looped forever or held a request whose error could never be
	// rescued. Continue ONLY while the current final error is still eligible AND the rescue
	// budget/context is still alive.
	rescueBudgetAlive := h.interventionCtx == nil || h.interventionCtx.Err() == nil
	clientAlive := h.originalRequest.Context().Err() == nil
	if clientAlive && rescueBudgetAlive && (autoRescue || manualIntervention) {
		h.machineRescueRan = true
		// Heartbeats keep a STREAM client's connection "working" while the rescue retries;
		// a non-stream client's body must stay pure JSON, so it gets none (it simply waits,
		// bounded by its own client timeout and by the rescue window).
		if h.stopInterventionKeepalive == nil && internalRequestPrefersStream(h.req.internalRequest) {
			// 无熔断救援固定 1s 轮次，且心跳协程在每轮尝试开始前就被停掉（防并发写
			// gin.Writer）：2s 默认延迟在轮内永远死胎，救援期间客户端全程静默——正是
			// 该心跳特性要防的事。钳到半轮，保证每轮退避期间必发一拍。
			holdDelay := currentInterventionKeepaliveDelay()
			if h.sawNoBreakerChannel {
				if halfRound := time.Second / 2; holdDelay > halfRound {
					holdDelay = halfRound
				}
			}
			h.stopInterventionKeepalive = startDownstreamKeepaliveWithDelayUnless(h.c.Request.Context(), h.c, holdDelay, func() bool { return h.req.suppressPreContentKeepalive.Load() && !h.req.wroteBusinessData })
		}
		if h.interventionCtx == nil {
			// ONE automatic-recovery window, measured from the first rescuable failure and
			// capped at autoRescueCap. The legacy operator hold timeout is IGNORED here — it can
			// neither tighten nor extend the shared automatic window. A deadline already in the
			// past opens an immediately-expired window so the loop terminates cleanly with
			// moxia_rescue_timeout.
			start := h.recoveryStartedAt
			if start.IsZero() {
				start = time.Now()
				h.recoveryStartedAt = start
			}
			h.interventionCtx, h.interventionCancel = context.WithCancel(h.c.Request.Context())
			defer h.interventionCancel()
			// Route every subsequent upstream attempt through the rescue context so an
			// in-flight attempt honors the rescue deadline / operator abort instead of
			// ignoring it and letting the Pending Resolve wait until the attempt returns.
			// forward()/race paths all read c.Request.Context(), so a single swap here
			// propagates to all retry attempts without touching the wire (header/body shape
			// is unchanged — only the request's context object changes). The raw client
			// request is retained and restored on exit so the defer's state-marking check
			// still sees the true client context.
			h.c.Request = h.c.Request.WithContext(h.interventionCtx)
		}
		// R12: the window is re-derived on EVERY hold entry, not only when the rescue
		// context is first created — a machine rescue retry or an operator channel switch
		// re-enters this block with interventionCtx already set, and a clamp that tightened
		// in the meantime (no-breaker budget / operator hold, both live-read) must apply.
		// armRescueDeadline is tighten-only: a recomputed deadline that is equal or later
		// never extends the current timer, and the R18 release-vs-fire mutex holds for
		// both the first arm and the re-arm.
		rescueBudget = intervention.NoBreakerRetryBudget()
		// 整次请求的绝对时长上限也参与收紧救援等待窗口: 救援环节不能比总钟活得更久, 否则
		// "到点收尾"会被 300s 的等待窗口拖过头(第三道钟见 request_total_timeout.go)。
		rescueRemaining, rescueCeilingActive := h.req.totalBudgetRemainingClamped()
		h.req.armRescueDeadline(
			rescueWindowDeadline(h.recoveryStartedAt, rescueBudget, autoRescue, intervention.Timeout(), rescueCeilingActive, rescueRemaining),
			h.rescueFired,
			h.interventionCancel,
		)

		lastErrStr := ""
		if finalErr != nil {
			lastErrStr = finalErr.Error()
		}

		// Registering for an operator decision is the opt-in half of this block: the switch
		// only controls whether a human can see/steer the held request. The automatic retry
		// loop below runs regardless of it.
		if intervention.Enabled() && !h.interventionRegistered {
			pid, regErr := intervention.Register(&intervention.Pending{
				RequestModel: h.requestModel,
				Endpoint:     requestEndpoint,
				Attempts:     h.allAttempts,
				LastError:    lastErrStr,
				Status:       intervention.StatusAutoRetrying,
				RescueRound:  h.interventionRounds,
				// An operator abort cancels the in-flight upstream attempt right away
				// (Resolve invokes this outside registry locks) instead of waiting for it
				// to return. It is idempotent: context.CancelFunc is safe to call more than
				// once, and this fires after the resolved decision is already delivered.
				CancelInternal: h.interventionCancel,
			})
			if regErr != nil {
				log.Warnf("Intervention registration failed endpoint=%s model=%s: %v", requestEndpoint, h.requestModel, regErr)
			} else {
				h.pendingInterventionID = pid
				h.interventionRegistered = true
				h.requestState.BindInterventionID(pid)
				log.Infof("Intervention held request id=%s endpoint=%s model=%s", h.pendingInterventionID, requestEndpoint, h.requestModel)
			}
		} else if h.interventionRegistered {
			_ = intervention.UpdateAttempts(h.pendingInterventionID, h.allAttempts, lastErrStr)
		}

		if h.runRescueRetry(finalErr, lastErrStr) {
			goto runIterator
		}
	}

	h.finishRelayRequest()
}
