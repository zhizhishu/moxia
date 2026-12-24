package relay

import (
	"time"

	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// runFallbackRequeue returns true for an original runIterator jump.
func (h *relayHandlerPhases) runFallbackRequeue() bool {
	// 所有通道都失败
	h.allAttempts = append(h.allAttempts, h.iter.Attempts()...)
	if !h.rescueExpired && !h.operatorRescueRequested && h.fatalClientErr == nil && shouldReturnToOriginalPool(h.originRoute, h.routeResult, h.triedReturnGroup) {
		h.triedReturnGroup = true
		fallbackGroup, err := op.GroupGetEnabledMap(h.requestModel, h.c.Request.Context())
		if err != nil {
			h.lastErr = err
		} else {
			fallbackGroup = enrichGroupForSmartRouting(h.c.Request.Context(), fallbackGroup, h.preferStreamRouting)
			// 回退轮不得重打本次请求已经试过的渠道: 池里只剩同一家时, 旧行为会在失败后 1ms
			// 又发一次(同一渠道两份上游执行/两份计费), 而救援循环每轮都把 triedReturnGroup
			// 重置, 于是每一轮都重复这一发——现场实测 8 次上游请求其实是 4 轮 × 2 发。
			// 回退的意义是触达"路由没试过的渠道", 已经试过的先剔掉。
			fallbackGroup, anyFallbackLeft := excludeAttemptedChannels(fallbackGroup, h.allAttempts)
			if !anyFallbackLeft {
				log.Infof("access-route fallback pass has no untried channel left for model %s, skipping it", h.requestModel)
			} else {
				fallbackSticky := routeStickyEnabled(fallbackGroup.Mode, h.clientSession.Source)
				fallbackIter := balancer.NewIteratorWithSession(fallbackGroup, h.apiKeyID, h.requestModel, h.clientSessionKey, fallbackSticky)
				fallbackIter.SeedCount(len(h.allAttempts)) // pack-1128 D: 接力迭代器序号连续
				fallbackIter.PrioritizeChannels(nativeProtocolChannelIDs(h.c.Request.Context(), h.inboundType, fallbackGroup.Items))
				prioritizeResponsesSessionOwner(h.c.Request.Context(), fallbackIter, h.internalRequest, h.apiKeyID, h.userID)
				h.metrics.debugRoute("fallback", fallbackGroup, fallbackIter, fallbackSticky)
				if fallbackIter.Len() > 0 {
					// Spilling to the model pool re-attempts targets that have just failed, so
					// an upstream Retry-After applies here exactly as it does inside the rescue
					// loop: never re-hit a throttled upstream before it said to come back.
					// 不分渠道熔断档位：Retry-After 是三档共同的下限（旧行为对无熔断渠道
					// 跳过这个等待，等于让 direct 在限流面上比上游要求的更急）。
					if h.paceRetryWait(h.c.Request.Context()) {
						h.group = fallbackGroup
						h.iter = fallbackIter
						h.req.stickyEnabled = fallbackSticky
						h.internalRequest.Model = h.requestModel
						return true
					} else if rescueDeadlineExpired(h.recoveryStartedAt, time.Now()) {
						h.rescueExpired = true
					}
				}
			}
		}
	}
	// 渠道级硬限流闸门：一整轮候选跑完仍全被拒（lastErr==nil、gateSkippedCount>0、没写
	// 业务数据）且本请求还没排过队时，只排这一次：预算取候选里最大的 QueueTimeoutMs
	//（ChannelGateQueueBudget，QueueSize=0 则不排），每 25ms 探一遍是否有任一空位，有就
	// 重跑一轮候选。等不到或客户端断开，落到下面的 429 channel_rate_limited 终态。
	if !h.gateRequeued && h.lastErr == nil && h.gateSkippedCount > 0 && !h.req.wroteBusinessData {
		h.gateRequeued = true
		if balancer.ChannelGateWaitAnyOpen(h.originalRequest.Context(), h.gateSkippedChannels, balancer.ChannelGateQueueBudget(h.gateSkippedChannels), func() bool {
			return h.originalRequest.Context().Err() != nil
		}) {
			if !h.dispatchPrincipalCurrent() {
				return false
			}
			requeueSticky := routeStickyEnabled(h.group.Mode, h.clientSession.Source)
			h.iter = balancer.NewIteratorWithSession(h.group, h.apiKeyID, h.requestModel, h.clientSessionKey, requeueSticky)
			h.iter.SeedCount(len(h.allAttempts)) // pack-1128 D: 接力迭代器序号连续
			h.iter.PrioritizeChannels(nativeProtocolChannelIDs(h.c.Request.Context(), h.inboundType, h.group.Items))
			h.req.stickyEnabled = requeueSticky
			h.metrics.debugRoute("gate-requeue", h.group, h.iter, requeueSticky)
			return true
		}
	}
	return false
}
