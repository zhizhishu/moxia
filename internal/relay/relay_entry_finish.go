package relay

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

// finishRelayRequest 是本请求的唯一终局出口：先算出「对客户端真正可见的那一份终态」，
// 再写 wire，最后按**真实写结果**落日志/实时状态。三者读的是同一份不可变结果——不允许
// 先标「已发终帧」再写（B10），也不允许日志说成功而 wire 上是空体。
func (h *relayHandlerPhases) finishRelayRequest() {
	finalErr := h.lastErr
	if finalErr != nil && h.adminCanceledRequest() && isClientAbortError(finalErr) {
		// 客户端没走，是我们自己（管理员/控制面）取消的：不能对外说「客户端已取消」。
		// 在续的调用方必须拿到一个统一失败终态（B07）。
		finalErr = errAdminCanceled
	}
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
		// 必须看到那个真实状态码 —— 用 504 moxia_rescue_timeout 盖掉它, 等于把"上游在限流"这
		// 件事藏成一个笼统的网关超时。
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
		stashInternalTestError(h.c, finalErr, append(h.allAttempts, h.iter.Attempts()...), h.metrics.failureSecrets...)
	}
	requestID := formatRelayRequestID(h.metrics.LogID)
	status, errType, code, message := relayErrorResponseFor(finalErr, clientErrorScope{
		RequestModel: h.requestModel, Secrets: h.attemptSecrets, Terms: h.attemptTerms,
		// 统一报错把本请求持久日志 ID 当 request id：响应头、错误文案、日志行三处同一个值。
		RequestID: requestID,
	})
	if gateExhausted {
		status, errType, code, message = http.StatusTooManyRequests, channelRateLimitedType, channelRateLimitedCode, channelRateLimitedMessage
	}
	// 把 wire 上真实下发的公开投影钉给日志/实时页：普通用户日志、导出、实时终态都只读这一份。
	h.metrics.setPublicError(status, code)
	// 「已保活后流内报错」：救援心跳已经把响应头提交成 200，业务内容却一个字都没有。
	// 管理员日志必须能区分这个终态——真实失败就是真实失败，200 不能读成成功。
	// 标记只认**真实写成功**（B10）：写失败单独记一条，不假装客户端已经收到终帧。
	heartbeatOnly := h.c.Writer.Written() && !h.req.wroteBusinessData && h.req.precontentHeartbeatCommitted.Load()
	// 头未提交时先写 request-id 响应头；已提交时写不进去，调用方仍能从错误文案里拿到同一个 ID。
	writePublicRequestIDHeader(h.c, requestID)
	if h.c.Writer.Written() {
		// Deferred-commit kept the stream warm with heartbeats while we failed over
		// across every channel, so HTTP 200 is already committed and no content ever
		// reached the client. resp.ErrorWithCode cannot set a status on an
		// already-committed response, so deliver the failure in-band.
		frameWritten := h.writeCommittedInbandError(status, errType, code, message)
		if heartbeatOnly {
			if frameWritten {
				h.metrics.markHeartbeatInbandError()
			} else {
				// 终帧没写出去（连接已断/写错误）：如实记录，不把它算成「已发流内错误」。
				h.metrics.heartbeatInbandWriteFailed = true
			}
		}
		h.metrics.Save(h.originalRequest.Context(), false, finalErr, h.allAttempts)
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
	h.metrics.Save(h.originalRequest.Context(), false, finalErr, h.allAttempts)
}

// writeCommittedInbandError 在「响应头已经提交」的响应上按入站协议写一次终态失败帧，
// 并返回真实的写结果。非流式 JSON（被换行保活提交过）只能追加 JSON 错误体，绝不能把
// SSE 帧拼进去；Gemini 原生流写原生错误形状，不套 Chat 信封（B04/B06）。
func (h *relayHandlerPhases) writeCommittedInbandError(status int, errType, code, message string) bool {
	if h.req.wroteNonStreamJSONKeepalive || h.c.GetBool(nonStreamJSONKeepaliveContextKey) {
		// application/json head was committed by blank-line keepalives: append a JSON
		// error body (valid after the leading insignificant whitespace) rather than
		// splicing an SSE event into a JSON stream.
		return writeNonStreamJSONError(h.c, code, message)
	}
	switch h.inboundType {
	case inbound.InboundTypeOpenAIResponse:
		return writeResponsesFailedSSE(h.c, h.requestModel, code, message)
	case inbound.InboundTypeAnthropic:
		// Anthropic 流内错误必须是 event: error + {"type":"error","error":{...}}：
		// 统一报错在 Anthropic 协议里就是 overloaded_error。
		return writeAnthropicErrorSSE(h.c, anthropicErrorTypeFor(status, errType), message)
	case inbound.InboundTypeGemini:
		// Gemini 原生流：只认同一种错误形状（上游自己也是这个），不能写成 Chat 形状。
		return writeGeminiErrorSSE(h.c, status, message)
	default:
		if errType == "api_error" {
			errType = "" // Keep the Chat upstream_error envelope for generic failures.
		}
		return writeChatErrorSSE(h.c, code, message, errType)
	}
}
