package relay

import (
	"net/http"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// maxLoserRetryAfter returns the largest Retry-After among real (non-cancel) loser errors.
func maxLoserRetryAfter(results []racerResult) time.Duration {
	var max time.Duration
	for _, res := range results {
		if res.err == nil || res.canceled {
			continue
		}
		if d, ok := retryAfterFromError(res.err); ok && d > max {
			max = d
		}
	}
	return max
}

// recordLoserRPMSuccess 给「上游已成功返回、只是被竞速取消」的 2xx 输家补计渠道 RPM。
//
// 请求已经真实打到上游并拿到 2xx，上游看到的是一次成功请求，不补计的话竞速渠道的
// RPM 计数会比上游真实看到的低。只有真正拿到 2xx 响应对象（res.response != nil 且
// 状态码 2xx）的输家才计；赢家从不进 loserResults，不会重复计。
func recordLoserRPMSuccess(results []racerResult) {
	for _, res := range results {
		if res.channel == nil || res.response == nil {
			continue
		}
		if res.statusCode < http.StatusOK || res.statusCode >= http.StatusMultipleChoices {
			continue
		}
	}
}

// End appends to the iterator on its owning goroutine. Use the measured
// duration rather than the time spent recording the race result.
func endRaceAttempt(iter *balancer.Iterator, span *balancer.AttemptSpan, status dbmodel.AttemptStatus, statusCode int, msg string, duration time.Duration) {
	span.End(status, statusCode, msg)
	attempts := iter.Attempts()
	attempts[len(attempts)-1].Duration = int(duration.Milliseconds())
}

func recordLoserResults(
	parentReq *relayRequest,
	endpoint string,
	results []racerResult,
	bestFailStatus *int,
) error {
	var lastErr error
	for _, res := range results {
		if res.channel == nil {
			continue
		}
		span := parentReq.iter.StartRaceAttempt(res.channel.ID, res.key.ID, res.channel.Name)
		span.SetModelName(res.runtimeModel)
		span.SetRouteScope(endpoint, res.capabilityKey)
		// 输家的摘要只来自它自己的 metrics 副本，与赢家/兄弟互不可见。
		span.SetCacheSummary(res.preparedAttempt.takeOutboundCacheSummary())
		recordAttemptProxy(span, res.channel)
		if len(res.upstreamPaths) > 0 {
			span.SetUpstreamPath(strings.Join(res.upstreamPaths, " -> "))
		}

		usedAt := time.Now().Unix()

		// A canceled loser (another racer already won) is NOT a real upstream failure: no
		// key use, no breaker, no stats — only the raced_out audit span, which is also
		// excluded from total_attempts (see retryAttemptCount: a race loss is not a retry).
		if res.err == errRescuePlanRevoked {
			span.End(dbmodel.AttemptSkipped, 0, errRescuePlanRevoked.strategy)
			lastErr = res.err
			continue
		}
		if res.canceled {
			endRaceAttempt(parentReq.iter, span, dbmodel.AttemptFailed, res.statusCode, dbmodel.AttemptMsgRacedOut, res.duration)
			continue
		}

		// 渠道级硬限流闸门拒了：一个字节都没发出去，所以同样不是上游失败 —— 不记 key
		// 使用、不碰熔断器/健康分、不计渠道失败统计，也不设 lastErr（否则一整波都被
		// 闸门挡住会被当成“上游全挂”去救）。只留一条 skipped 审计，把维度说清。
		if res.gateSkipped {
			span.End(dbmodel.AttemptSkipped, 0, res.gateReason)
			continue
		}

		// Real failure for loser/failed racer
		recStatus := attemptStatusCode(res.statusCode, res.err)
		dispatched := res.preparedAttempt != nil && res.preparedAttempt.metrics != nil &&
			!res.preparedAttempt.metrics.attemptDispatchAt.IsZero()
		upstreamResponded := res.preparedAttempt != nil && res.preparedAttempt.upstreamResponded
		localNoDispatch := localUndispatchedClientError(res.err, recStatus, upstreamResponded, dispatched)
		if bestFailStatus != nil {
			// Prioritize 429 over other 4xx/5xx for retry/next-key decisions
			if recStatus == http.StatusTooManyRequests {
				*bestFailStatus = http.StatusTooManyRequests
			} else if *bestFailStatus != http.StatusTooManyRequests && recStatus > 0 {
				*bestFailStatus = recStatus
			}
		}
		decision := judgeFailureEvidence(res.err, recStatus, upstreamResponded, false)
		if !localNoDispatch {
			parentReq.metrics.recordKeyFailure(res.key, recStatus, usedAt, res.err, decision)
		}
		endRaceAttempt(parentReq.iter, span, dbmodel.AttemptFailed, recStatus, auditErrorMessage(res.err, attemptAuditSecrets(res.channel, res.key.ChannelKey)...), res.duration)
		// A03：这一路 racer 拿到「额度永久耗尽」按它自己渠道的熔断档位记账（direct 不记）。
		// 只聚合这一波的真实结局：被赢得取消的输家（canceled）不算失败。
		parentReq.metrics.burnKeyIfQuotaExhausted(res.channel, res.key.ID, res.err)

		breakerCounted := !localNoDispatch && !upstreamAuthStatus(res.err) && shouldRecordBreakerFailure(recStatus, res.err)
		if breakerCounted {
			recordObservedProtection(res.channel, res.key.ID, parentReq.apiKeyID, parentReq.clientSessionKey, res.runtimeModel, endpoint, res.capabilityKey, recStatus, res.err, res.duration, res.key)
		}
		if breakerCounted && !res.channel.DisableCircuitBreaker {
			applyCircuitErrorRulesForObservedKey(res.channel.ID, res.key, res.runtimeModel, recStatus, res.err, endpoint, res.capabilityKey)
		}
		if res.err != nil && !terminalAuthRefusal(lastErr) {
			lastErr = res.err
		}
	}
	return lastErr
}

func (ra *relayAttempt) executeWinnerResponse(response *http.Response, outAdapter model.Outbound) (err error) {
	defer response.Body.Close()
	if guard := ra.activeReplyGuard(); guard != nil {
		rg := ra.installReplyGuard(guard, func() { _ = response.Body.Close() })
		defer func() { _, err = rg.finish(http.StatusOK, err) }()
	}
	ctx := ra.c.Request.Context()

	forceNonStreamUpstream := ra.shouldPreferAnthropicNonStreamUpstream()
	forceResponsesStreamUpstream := ra.shouldForceOpenAIResponsesStreamUpstream(outAdapter) && !forceNonStreamUpstream
	forceAnthropicStreamUpstream := ra.shouldForceAnthropicStreamUpstream() && !forceNonStreamUpstream

	if forceNonStreamUpstream {
		return ra.handleNonStreamResponseAsStream(ctx, response, outAdapter)
	}
	originalStream := ra.internalRequest.Stream
	if (forceResponsesStreamUpstream || forceAnthropicStreamUpstream) && (originalStream == nil || !*originalStream) {
		return ra.handleStreamResponseAsNonStream(ctx, response, outAdapter, 0)
	}
	if forceResponsesStreamUpstream || forceAnthropicStreamUpstream || (ra.internalRequest.Stream != nil && *ra.internalRequest.Stream) {
		return ra.handleStreamResponse(ctx, response, outAdapter)
	}
	return ra.handleResponse(ctx, response, outAdapter)
}
