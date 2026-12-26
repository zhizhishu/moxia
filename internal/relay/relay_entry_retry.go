package relay

import (
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/intervention"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// runRescueRetry returns true for an original runIterator jump.
//
// 三档（direct / gentle / standard）共用 rescue_scheduler.go 这一个调度器：可恢复失败一律
// 继续重试，直到成功或救援窗口/总钟用完；单成员（档内只有一条渠道一把 key）也反复重试
// 同一目标。节奏只由调度器算：名义 500ms 起指数到 8s 封顶 + 有界非负抖动，上游
// Retry-After 在收到时换算成绝对 not-before 时刻参与取 max（不再有「无熔断才守 floor」的
// 例外，也不再用 now 把同一段等待重新起算）；Retry-After 落在窗口截止之后就不再派发。
// 人工救援 preempt 分支的行为保持不变：admin 在实时页点「救援」的人工动作不受自动总闸约束，
// 自动救援则在开关/预算被关掉后立刻停手（三档统一）。
func (h *relayHandlerPhases) runRescueRetry(finalErr error, lastErrStr string) bool {
	// 上游 Retry-After 在候选扫描拿到结果时就已换算成绝对 not-before 存进调度器
	// （noteUpstreamRetryAfter）：这里只读剩余量，切轮/重选组/重入都不再以 now 重新起算。
	for {
		now := time.Now()
		input := rescueScheduleInput{
			Now:               now,
			LocalRecovery:     localRecoveryWait(finalErr),
			ClientGone:        h.originalRequest.Context().Err() != nil,
			BusinessCommitted: h.req.wroteBusinessData,
			Unrecoverable:     h.fatalClientErr != nil || !isEligibleForInterventionRescue(finalErr),
			AdminDisabled:     !h.operatorRescueRequested && !rescueAdminAllowed(intervention.NoBreakerRetryBudget()),
		}
		// 档内专用（显式持有档）：档外一个候选都不许进，下一轮打谁只能看档内成员
		// （见 plan_rescue_pacing.go）。它只报「谁可发/最早何时恢复」，节奏仍由调度器定。
		if h.originRoute.PlanMembersOnly {
			pacing := planRescueNext(h.c.Request.Context(), h.routeResult.Group, h.requestEndpoint, h.internalRequest, h.allAttempts, h.metrics)
			input.PlanMembersOnly = true
			input.PlanRetryable = pacing.retry
			input.PlanImmediate = pacing.immediate
			if pacing.wait > input.LocalRecovery {
				input.LocalRecovery = pacing.wait
			}
		}
		if input.PlanImmediate {
			// 档内还有没试过、现在就能发的成员：立刻换人（档内健康成员接管不多等一轮）。
			input.LocalRecovery = 0
		}
		decision := h.rescueScheduler.next(input)
		if !decision.Dispatch {
			log.Infof("automatic rescue stopped model=%s reason=%s rounds=%d", h.requestModel, decision.StopReason, h.rescueScheduler.rounds)
			break
		}
		// 救援确认：确实要等了。对已协商为 SSE 的请求同步提交 200 + request-id + 注释心跳，
		// 让 Anthropic/OpenAI 客户端在等头超时之前就看到响应头（头一提交，客户端就不会在救援
		// 中途超时并重复发同一请求）。非流式请求一个字节都不提前写。首拍写失败说明客户端已经
		// 断开：立刻停止救援（不再等、不再派发），而不是对着死连接空转（A12/B05）。
		if !h.ensureRescueCommitKeepalive() {
			h.lastErr = errRescueClientGone
			log.Infof("rescue first heartbeat write failed endpoint=%s model=%s: stopping rescue", h.requestEndpoint, h.requestModel)
			return false
		}
		// 等待已经覆盖上游 not-before：清掉绝对下限，下一轮不重复支付同一段等待。
		h.rescueScheduler.clearUpstreamFloor()
		nextRetry := now.Add(decision.Wait)
		if h.interventionRegistered {
			_ = intervention.UpdateStatus(h.pendingInterventionID, intervention.StatusAutoRetrying, h.interventionRounds, &nextRetry)
		}

		resolution, isPreempted, waitErr := waitRescueRound(h.interventionCtx, h.pendingInterventionID, h.interventionRegistered, decision.Wait)
		if waitErr != nil {
			log.Infof("Intervention finished id=%s err=%v", h.pendingInterventionID, waitErr)
			break
		}

		if !(isPreempted && resolution.Action == intervention.ActionAbort) && !h.dispatchPrincipalCurrent() {
			return false
		}
		if isPreempted {
			if resolution.Action == intervention.ActionAbort {
				// ActionAbort has already canceled the in-flight upstream attempt via
				// Pending.CancelInternal (delivered by Resolve right after the decision);
				// surface the terminal failure below. Nothing more to wait for.
				break
			}
			// A01/A02 发送前闸门：决议时已经校验过一次，但「决议后、发包前」管理员可能
			// 撤权/改档，所以用**当前**授权再算一遍；不合法就按统一错误终止救援，
			// 绝不用前端传来的渠道/模型直接发上游。
			verified, verifyErr := h.verifyManualRescue(resolution)
			if verifyErr != nil {
				h.lastErr = verifyErr
				h.fatalClientErr = verifyErr
				log.Infof("manual rescue rejected id=%s model=%s channel=%d: %v", h.pendingInterventionID, h.requestModel, resolution.ChannelID, verifyErr)
				break
			}
			h.req.interventionKeyID = verified.KeyID
			interventionGroup := singleChannelGroup(verified, h.requestModel)
			interventionGroup = enrichGroupForSmartRouting(h.c.Request.Context(), interventionGroup, h.preferStreamRouting)
			interventionIter := balancer.NewIteratorWithSession(interventionGroup, h.apiKeyID, h.requestModel, "", false)
			interventionIter.SeedCount(len(h.allAttempts)) // pack-1128 D: 接力迭代器序号连续
			interventionIter.PrioritizeChannels(nativeProtocolChannelIDs(h.c.Request.Context(), h.inboundType, interventionGroup.Items))
			h.metrics.debugRoute("manual", interventionGroup, interventionIter, false)
			if interventionIter.Len() > 0 {
				// 停止旧心跳协程，避免并发写 gin.Writer
				if h.stopInterventionKeepalive != nil {
					h.stopInterventionKeepalive()
					h.stopInterventionKeepalive = nil
				}
				h.group = interventionGroup
				h.iter = interventionIter
				h.req.stickyEnabled = false
				h.triedReturnGroup = false
				h.base.restore(h.internalRequest, h.requestModel)
				// 这一轮是否真的发出上游请求由候选扫描决定：迭代器非空不等于派发（A13/C13）。
				h.rescueDispatchPending = true
				return true
			}
			// If the chosen channel had 0 items, remain in intervention loop
			continue
		}

		// 等满窗口的那一档（成员恢复时刻落在窗口之外）：到点就直接收尾，绝不在窗口外
		// 补发一次。人工 preempt 在上面已经处理完，不受这条约束。
		if !h.rescueScheduler.dispatchable(time.Now()) {
			log.Infof("automatic rescue window closed before the next dispatch model=%s rounds=%d", h.requestModel, h.rescueScheduler.rounds)
			break
		}

		// Machine-first automatic rescue retry: select fresh route group.
		// 重选带上请求起始的方案身份（A02）：显式持有的档先复核「仍持有」再在档内重算，
		// 撤权/降档直接作为终止条件，不把请求降级成全站候选。
		freshRouteResult, freshStatus, _, freshErr := selectRouteGroupScoped(h.c, h.apiKeyID, h.requestModel, h.originRoute, h.anthropicAliases...)
		if freshErr != nil {
			if errors.Is(freshErr, errRescuePlanRevoked) {
				h.lastErr = errRescuePlanRevoked
				h.fatalClientErr = errRescuePlanRevoked
				log.Infof("automatic rescue stopped: origin access plan revoked model=%s rounds=%d", h.requestModel, h.rescueScheduler.rounds)
				break
			}
			continue
		}
		if freshStatus != 0 {
			if !h.hasCurrentDispatchTarget() {
				return false
			}
			continue
		}
		freshGroup := enrichGroupForSmartRouting(h.c.Request.Context(), freshRouteResult.Group, h.preferStreamRouting)
		// 不再剔除"连续失败"渠道：同一渠道可以反复重试（单渠道也能连续失败多次后成功），
		// 节奏只由调度器的名义退避收口，绝不按秒重打。
		freshSticky := routeStickyEnabled(freshGroup.Mode, h.clientSession.Source)
		freshIter := balancer.NewIteratorWithSession(freshGroup, h.apiKeyID, h.requestModel, h.clientSessionKey, freshSticky)
		freshIter.SeedCount(len(h.allAttempts)) // pack-1128 D: 接力迭代器序号连续
		freshIter.PrioritizeChannels(nativeProtocolChannelIDs(h.c.Request.Context(), h.inboundType, freshGroup.Items))
		prioritizeResponsesSessionOwner(h.c.Request.Context(), freshIter, h.internalRequest, h.apiKeyID, h.userID)
		h.metrics.debugRoute("rescue", freshGroup, freshIter, freshSticky)
		if freshIter.Len() > 0 {
			// 停止旧心跳协程，避免并发写 gin.Writer
			if h.stopInterventionKeepalive != nil {
				h.stopInterventionKeepalive()
				h.stopInterventionKeepalive = nil
			}
			h.group = freshGroup
			h.iter = freshIter
			h.routeResult = freshRouteResult
			h.req.stickyEnabled = freshSticky
			h.req.interventionKeyID = 0
			h.triedReturnGroup = false
			h.base.restore(h.internalRequest, h.requestModel)
			_ = intervention.UpdateAttempts(h.pendingInterventionID, h.allAttempts, lastErrStr)
			// 同上：迭代器非空只代表「可以试试」，真正派发在候选扫描里记账。
			h.rescueDispatchPending = true
			return true
		}
	}
	return false
}

// ensureRescueCommitKeepalive 在救援确认「确实要等」的那一刻**同步**提交首拍：响应头 +
// request-id + 一个可忽略的 SSE 注释，随后按 relay_stream_keepalive_interval_seconds 续拍。
// 返回 false 表示首拍写失败——客户端已断开，调用方必须停止救援。
//
// 为什么必须同步：首拍一旦落到协程里，「救援已确认」到「客户端真的收到注释」之间就有窗口，
// 慢候选/长回退会把这一拍无限推迟，客户端仍可能在等到注释之前超时并重复发同一请求。
// 只对已协商为流式 SSE 的请求生效：非流式请求的 body 必须是纯 JSON，提前写任何字节都会把
// 「本来还能如实返回的 503」变成 200 + 脏 body。已在运行时是空操作——同一时刻只允许一条写
// gin.Writer 的路径，绝不开第二个心跳协程。
func (h *relayHandlerPhases) ensureRescueCommitKeepalive() bool {
	if h == nil || h.c == nil || h.req == nil {
		return true
	}
	if !internalRequestPrefersStream(h.req.internalRequest) {
		return true
	}
	if h.stopInterventionKeepalive != nil {
		return true
	}
	if currentStreamKeepaliveInterval() <= 0 {
		// 管理员关掉了下游心跳：首拍也不写（响应头保持未提交，最终失败还能如实回 503）。
		return true
	}
	if err := writeRescueFirstBeat(h.c, &h.req.precontentHeartbeatCommitted); err != nil {
		log.Warnf("rescue first heartbeat write failed: %v", err)
		return false
	}
	h.stopInterventionKeepalive = startRescueCommitKeepalive(h.c.Request.Context(), h.c, &h.req.precontentHeartbeatCommitted)
	return true
}

// noteRescueDispatch 在救援循环领进来的这一轮**真的发出上游请求**之后记一轮救援：
// 等待、建迭代器、候选全被本地准入跳过都不计轮（A13/C13）。日志/实时页/干预面板共用
// 这一个计数，所以只能有一个记账点。
func (h *relayHandlerPhases) noteRescueDispatch() {
	if h == nil || !h.rescueDispatchPending {
		return
	}
	h.rescueDispatchPending = false
	h.rescueScheduler.noteDispatch()
	h.interventionRounds = h.rescueScheduler.rounds
	h.requestState.noteRescueRoundStarted()
}
