package relay

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

func (h *relayHandlerPhases) finishRelayRequest() {
	finalErr := h.lastErr
	// 渠道级硬限流闸门的终态（见 balancer.AdmitChannelGate）：整轮候选都被闸门拒、
	// 一次真实发送都没有（lastErr 因此还是 nil）。这不是上游失败也不是网关故障，
	// 而是「渠道此刻满」，终态必须是 429 channel_rate_limited + Retry-After，
	// 否则调用方会把“排不上队”读成“上游坏了”，反而更猛烈地重试。
	gateExhausted := h.lastErr == nil && h.gateSkippedCount > 0 && !h.req.wroteBusinessData
	// R18 belt-and-suspenders: a rescue timeout may only override the final error when
	// no business data reached the client. Every current Written exit returns before this
	// line, so the override is unreachable for committed bodies today; the gate keeps any
	// future path from ever relabeling a delivered response as rescue_timeout.
	// gateExhausted 同样优先：救援超时标签盖不掉一条“一次都没发出去”的限流终态。
	if stopErr := rescueStopError(h.interventionCtx, h.originalRequest.Context(), h.rescueFired); stopErr != nil && !h.req.wroteBusinessData && !carriesUpstreamStatus(h.lastErr) && !gateExhausted {
		var stopLocal *localRelayError
		if errors.As(stopErr, &stopLocal) && stopLocal != nil {
			if wait := recoveryWaitFromError(finalErr); wait > stopLocal.retryAfter {
				stopLocal.retryAfter = wait
			}
		}
		// 救援超时标签只许覆盖"没有真实上游错误可报"的情况。每一次尝试都回了 429/5xx 时, 调用方
		// 必须看到那个真实状态码 —— 用 504 moxia_rescue_timeout 盖掉它, 等于把"上游在限流"
		// 这件事藏成一个笼统的网关超时。
		finalErr = stopErr
	}
	if finalErr == nil {
		if gateExhausted {
			// 给指标/日志一个可读的真实原因；面对调用方的状态码与文案在下面写出口统一换成
			// 429 + channel_rate_limited（不能让它落到 routeSelectionErrorFromAttempts 的
			// 「选路失败 / 没渠道」语气上）。
			finalErr = fmt.Errorf("channel gate: all candidates busy (%s), no upstream attempt was sent", h.gateSkipReason)
		} else {
			finalErr = routeSelectionErrorFromAttempts(h.allAttempts)
		}
	}
	if h.stopInterventionKeepalive != nil {
		h.stopInterventionKeepalive()
		h.stopInterventionKeepalive = nil
	}
	if h.metrics.internalTest {
		stashInternalTestError(h.c, finalErr, append(h.allAttempts, h.iter.Attempts()...))
	}
	h.metrics.Save(h.originalRequest.Context(), false, finalErr, h.allAttempts)
	status, errType, code, message := relayErrorResponseFor(finalErr, clientErrorScope{
		RequestModel: h.requestModel, Secrets: h.attemptSecrets, Terms: h.attemptTerms,
	})
	if gateExhausted {
		status, errType, code, message = http.StatusTooManyRequests, channelRateLimitedType, channelRateLimitedCode, channelRateLimitedMessage
	}
	if h.c.Writer.Written() {
		// Deferred-commit kept the stream warm with heartbeats while we failed over
		// across every channel, so HTTP 200 is already committed and no content ever
		// reached the client. resp.ErrorWithCode cannot set a status on an
		// already-committed response, so deliver the failure in-band.
		if h.req.wroteNonStreamJSONKeepalive {
			// application/json head was committed by blank-line keepalives: append a JSON
			// error body (valid after the leading insignificant whitespace) rather than
			// splicing an SSE event into a JSON stream.
			writeNonStreamJSONError(h.c, code, message)
			return
		}
		switch h.inboundType {
		case inbound.InboundTypeOpenAIResponse:
			writeResponsesFailedSSE(h.c, h.requestModel, code, message)
		case inbound.InboundTypeAnthropic:
			writeAnthropicErrorSSE(h.c, errType, message)
		default:
			if errType == "api_error" {
				errType = "" // Keep the Chat upstream_error envelope for generic failures.
			}
			writeChatErrorSSE(h.c, code, message, errType)
		}
		return
	}
	if gateExhausted {
		// 头部还没提交，才写得出节奏提示（写入后写头是无效的）。写在这里而不是靠
		// writeFinalRetryAfterHint，是因为后者的 429 提示源自上游 Retry-After，
		// 本终态根本没有上游，固定 1s 就是我们的口径。
		h.c.Header("Retry-After", strconv.Itoa(channelRateLimitedRetryAfterSeconds))
	}
	writeFinalRetryAfterHint(h.c, status, finalErr, h.iter.Attempts())
	writeRelayErrorPreStream(h.c, h.inboundType, status, errType, code, message)
}
