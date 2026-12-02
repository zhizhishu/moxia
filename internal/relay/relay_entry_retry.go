package relay

import (
	"time"

	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/relay/intervention"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

// runRescueRetry returns true for an original runIterator jump.
func (h *relayHandlerPhases) runRescueRetry(finalErr error, lastErrStr string) bool {
		{
			// 救援轮次的固定节奏（见 rescue_retry_pacing.go）：每轮固定 1s，不再按渠道剔除、
			// 不再指数退避/抖动；整段救援只由「一次救援窗口(=首失败起 min(配置预算,300s))」与
			// 整次请求总时长上限收口。同渠道可被反复重试（单渠道也能连续救超过 3 次）。
			for {
				h.interventionRounds++
				// 档内专用（显式持有档）的救援节奏：档外一个候选都不许进，所以下一轮打谁、
				// 什么时候打，只能看档内成员自己的可用时刻（见 plan_rescue_pacing.go）。
				// 成员都在冷却就睡到最早恢复时刻再试；档内成员全都试过、也没有任何一个在
				// 冷却 —— 没有可等可试的对象 —— 就按真实上游失败收尾（救援四条第四条：
				// 窗内等不到就走既有终态），绝不按固定轮次每秒重打同一批：此前正是这一条把
				// 一次档内失败拖成 250s+ 的连发。人工选渠道的 preempt 分支不受影响。
				var planWait time.Duration
				if h.routeResult.PlanMembersOnly {
					pacing := planRescueNext(h.c.Request.Context(), h.routeResult.Group, h.requestEndpoint, h.internalRequest, h.allAttempts)
					if !pacing.retry {
						break
					}
					planWait = pacing.wait
				}
				backoff := rescueRoundBackoff(h.interventionRounds, h.sawNoBreakerChannel)
				backoff = rescueBackoffWithRecoveryWait(backoff, finalErr)
				// 上游明确要求"多久之后再来"时，这个节奏归它：比它更早重试只会再吃一次
				// 429/503，把一次短暂限流拖成自己打自己的循环。这里只把等待拉长到上游
				// 要求的下限；救援窗口仍由 armRescueDeadline 收口——窗口比 Retry-After
				// 短就照旧按窗口结束，不会凭空续命。floor 与本轮 backoff 取大即清零，
				// 下一轮重新只认新一轮上游给的节奏。
				// 普通（有熔断）路由仍遵守上游 Retry-After 下限；无熔断渠道不被 floor 拖慢,
				// 扫完一轮下一轮就是固定 1s。
				if !h.sawNoBreakerChannel && h.retryAfterFloor > backoff {
					backoff = h.retryAfterFloor
				}
				// 档内节奏就是档内成员自己的恢复节奏：等到的时刻比固定轮次早（上游给的是更短的
				// 恢复时间）就按它来，比它晚也按它来——只有「现在就有没试过的成员」的 0 沿用上面
				// 的固定轮次。
				if planWait > 0 {
					backoff = planWait
				}
				h.retryAfterFloor = 0
				// 整次请求的绝对时长上限同样约束救援节奏(与第三道钟共用同一预算，不另算一套)：
				// 预算用尽就退出循环，剩下的等待绝不越过上限；剩余额度不足一轮退避时按剩余额度等。
				if remaining, active := h.req.totalBudgetRemaining(); active {
					if remaining <= 0 {
						log.Warnf("relay request total timeout (%s) reached during automatic rescue, stopping the retry loop", h.req.totalBudget)
						break
					}
					if backoff > remaining {
						backoff = remaining
					}
				}
				nextRetry := time.Now().Add(backoff)
				if h.interventionRegistered {
					_ = intervention.UpdateStatus(h.pendingInterventionID, intervention.StatusAutoRetrying, h.interventionRounds, &nextRetry)
				}

				resolution, isPreempted, waitErr := waitRescueRound(h.interventionCtx, h.pendingInterventionID, h.interventionRegistered, backoff)
				if waitErr != nil {
					log.Infof("Intervention finished id=%s err=%v", h.pendingInterventionID, waitErr)
					break
				}

				if isPreempted {
					if resolution.Action == intervention.ActionAbort {
						// ActionAbort has already canceled the in-flight upstream attempt via
						// Pending.CancelInternal (delivered by Resolve right after the decision);
						// surface the terminal failure below. Nothing more to wait for.
						break
					}
					h.req.interventionKeyID = resolution.KeyID
					interventionGroup := singleChannelGroup(resolution, h.requestModel)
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
						return true
					}
					// If the chosen channel had 0 items, remain in intervention loop
					continue
				}

				// Machine-first automatic rescue retry: select fresh route group
				freshRouteResult, freshStatus, _, freshErr := selectRouteGroup(h.c, h.apiKeyID, h.requestModel, h.anthropicAliases...)
				if freshErr != nil || freshStatus != 0 {
					continue
				}
				freshGroup := enrichGroupForSmartRouting(h.c.Request.Context(), freshRouteResult.Group, h.preferStreamRouting)
				// 不再剔除"连续失败"渠道：固定 1s 轮次下同一个渠道可以反复重试，单渠道也能
				// 连续失败 6 次后成功。循环只由救援窗口 / 总钟预算 / 取消收口。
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
					return true
				}
			}
		}
	return false
}
