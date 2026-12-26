package relay

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/retryafter"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// forward 转发请求到上游服务
func (ra *relayAttempt) forward(span *balancer.AttemptSpan) (status int, err error) {
	ctx := ra.c.Request.Context()
	// 第三道钟的统一兜底(见 request_total_timeout.go): 把这次尝试的上游工作绑在整次请求的绝对
	// 死线上。流式路径有自己的计时器(好在到点时分辨"已交付/未交付"), 这里保证没有计时器的路径
	// (例如纯粹的流式响应体读取) 同样不会被拖到客户端自己放弃。
	ctx = ra.boundUpstreamLifetime(ctx)
	// 生成中途实时刹停（reply_guard_hook.go）：未启用/范围外原样返回 ctx 与 nil，零包裹零分配；
	// 命中即 cancel 掐断上游，已体面收尾的这一笔按成功终态返回，绝不换渠重发、不记熔断。
	ctx, replyGuard := ra.attachReplyGuard(ctx)
	defer func() { status, err = replyGuard.finish(status, err) }()
	ra.responsesDowngradedToChat = false
	originalInternalRequest := cloneInternalRequestForRetry(ra.internalRequest)
	// A responses request bound for a chat channel that carries an unresolvable
	// previous_response_id is refused here (invalid_request_error) rather than
	// forwarded with its context silently stripped; see bridgeResponsesHistoryForChat.
	if err := ra.applyTransformOptions(); err != nil {
		return http.StatusBadRequest, err
	}

	outAdapter := ra.outAdapter
	fallbackTried := false
	responsesCursorRecoveryTried := false
	responsesEncryptedContentRecoveryTried := false
	dropResponsesSessionCursor := false
	dropResponsesEncryptedContent := false
	forceNonStreamUpstream := ra.shouldPreferAnthropicNonStreamUpstream()
	streamAsNonStreamTried := forceNonStreamUpstream
	upstreamPaths := make([]string, 0, 2)
	if forceNonStreamUpstream {
		log.Infof("anthropic stream request for channel %s model %s will use non-stream upstream and re-emit SSE", ra.channel.Name, ra.internalRequest.Model)
	}

	var recordAttemptPath func(string)
	if span != nil {
		recordAttemptPath = func(upstreamPath string) {
			if upstreamPath != "" && (len(upstreamPaths) == 0 || upstreamPaths[len(upstreamPaths)-1] != upstreamPath) {
				upstreamPaths = append(upstreamPaths, upstreamPath)
			}
			span.SetUpstreamPath(strings.Join(upstreamPaths, " -> "))
		}
	}

retryWithAdapter:
	prepared, err := ra.prepareOutboundAttempt(ctx, outAdapter, &outboundRetryOptions{
		dropResponsesSessionCursor:    dropResponsesSessionCursor,
		dropResponsesEncryptedContent: dropResponsesEncryptedContent,
		forceNonStreamUpstream:        forceNonStreamUpstream,
	}, recordAttemptPath)
	if err != nil {
		return 0, err
	}
	if prepared.bridgeImages {
		// 图片桥（image_generation_bridge.go / gemini_images_bridge.go）：票跟着这次 attempt
		// （ra.gateTicket），封口由**桥内自己的真实 Do**在 URL/body/头/HTTP client 构造成功、紧贴
		// httpClient.Do 之前完成（OpenAI 图片桥与 Gemini 图片桥各一处 sealGateAdmissionBeforeSend）。
		//
		// 所以这里不再提前封口：桥内 payload/URL/body/client 任一构造失败都还没有字节出门，票保持
		// 未封口，收尾 Release 会按 seq 退还 RPM/TPM 预占；真的派发（含上游 4xx/5xx/超时）才计一次。
		// 桥内取回结果（ensureResponsesImageResultsBase64 的图片下载）与格式转换都属于**这一次**
		// 上游生成，不另取票、不另记一次渠道尝试，也绝不把结果 URL 当成渠道标识。
		// chat→images 桥在 image_generation_bridge.go 里自己发包，本层看不到它的发包时刻:
		// 声明不观测，记账继续用 span 自己的计时（宁可少收紧，不能把真发包记成 0）。
		ra.metrics.markAttemptDispatchUnobserved()
		return ra.forwardImageGenerationViaImages(ctx, func(upstreamPath string) {
			if upstreamPath != "" && recordAttemptPath != nil {
				recordAttemptPath(upstreamPath)
			}
		})
	}
	originalStream := prepared.originalStream
	forwardedPreviousResponseID := prepared.forwardedPreviousResponseID
	forceResponsesStreamUpstream := prepared.forceResponsesStreamUpstream
	forceAnthropicStreamUpstream := prepared.forceAnthropicStreamUpstream
	outboundRequest := prepared.request

	// 发送请求
	// keepalive 注入的是 SSE 心跳，只有【下游客户端】收流式时才可注入（否则污染非流式响应）。
	// 下游是否流式取决于客户端原始请求 originalStream，而非上游 force* 标志：
	// force*StreamUpstream 为真但客户端要非流式时走 handleStreamResponseAsNonStream（下游非流式），
	// 绝不能注入；originalStream 同时覆盖 handleStreamResponse 与 forceNonStreamUpstream
	// （非流上游→SSE 下游重放）两条真正的下游流式路径。
	willStream := originalStream != nil && *originalStream
	var stopFirstByteKeepalive func()
	if willStream {
		stopFirstByteKeepalive = ra.startFirstByteKeepalive(ctx)
	}
	// 诊断计时与渠道等待时间的记账起点已在共用发包出口打点（sendRequest ->
	// dispatchUpstream：RequestSentTime + markAttemptDispatch）。普通链与竞速 contender
	// 共用那一处，这里不再重复记，免得两套口径。
	response, err := ra.sendRequestObserved(outboundRequest)
	if stopFirstByteKeepalive != nil {
		stopFirstByteKeepalive()
	}
	if err != nil {
		return 0, fmt.Errorf("failed to send request: %w", err)
	}
	// The upstream answered, so this attempt's request really was executed there (and
	// may already be billed). Recorded so a later failure on this attempt can say so in
	// the audit log; it does not change whether the relay fails over.
	ra.upstreamResponded = true
	if ra.metrics != nil {
		ra.metrics.ResponseHeaderTime = time.Now()
	}
	defer response.Body.Close()

	// 收上游回复之后顺手抄下响应头类别（只看头名，不看值，见
	// dbmodel.ClassifyUpstreamHeaderFamilies）。位置必须在状态码判断之前，
	// 但只认 2xx：非 2xx 的头是网关/CDN 回的错误页，不代表模型后端。
	// 纯观测：只读 response.Header，不改任何出站/下行字节。
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		ra.upstreamEnvelope.HeaderFamilies = dbmodel.ClassifyUpstreamHeaderFamilies(response.Header)
	}

	// 检查响应状态
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// 🔴 必须走带预算的读取：LimitReader 只限字节数不限时间，上游发完头就沉默时
		// 这里的裸 ReadAll 会把整个 relay 协程挂死（连带 defer 的 UserReleaseQuota
		// 不执行 → 用户在途额度永久占用）。见 error_body_read.go。
		body, err := readErrorBodyFromResponse(response)
		ra.debugErrorBody(body, err)
		if err != nil {
			return response.StatusCode, fmt.Errorf("failed to read response body: %w", err)
		}
		upErr := newUpstreamError(response.StatusCode, body)
		if parsed := retryafter.Parse(retryafter.Input{StatusCode: response.StatusCode, Header: response.Header, Body: body, ChannelType: int(ra.channel.Type)}); parsed.Wait > 0 {
			upErr.retryAfter = parsed.Wait
			upErr.hasRetryAfter = true
		}
		log.Warnf("upstream returned non-2xx: status=%d, code=%s, strategy=%s", upErr.StatusCode(), upErr.ErrorCode(), upErr.Strategy())
		if !responsesCursorRecoveryTried && forwardedPreviousResponseID != nil && (ra.shouldRecoverOpenAIResponsesPreviousResponseNotFound(response.StatusCode, upErr) || ra.shouldRecoverSynthesizedCodexResponsesCursor(response.StatusCode, upErr)) {
			responsesCursorRecoveryTried = true
			dropResponsesSessionCursor = true
			_ = response.Body.Close()
			log.Infof("openai responses upstream could not find previous_response_id on channel %s; retrying same key once without cursor", ra.channel.Name)
			ra.debugNote("同一 Key 去掉 previous_response_id 再发一次")
			goto retryWithAdapter
		}
		if !responsesEncryptedContentRecoveryTried && ra.shouldRecoverOpenAIResponsesInvalidEncryptedContent(response.StatusCode, upErr) {
			responsesEncryptedContentRecoveryTried = true
			// Remember WHICH ciphertexts this upstream refused before the blunt strip below
			// discards them: the strip fixes only this attempt, while the memory is what
			// keeps the next turn from resending the same poisoned item.
			ra.rememberRejectedResponsesEncryptedContent()
			dropResponsesEncryptedContent = true
			_ = response.Body.Close()
			log.Infof("openai responses upstream rejected encrypted reasoning content on channel %s; retrying same key once without encrypted content", ra.channel.Name)
			ra.debugNote("同一 Key 去掉加密推理内容再发一次")
			goto retryWithAdapter
		}
		if !streamAsNonStreamTried && ra.shouldFallbackAnthropicStreamToNonStream(response.StatusCode) {
			streamAsNonStreamTried = true
			forceNonStreamUpstream = true
			_ = response.Body.Close()
			log.Infof("anthropic stream upstream returned status %d on channel %s; retrying same key as non-stream and re-emitting SSE", response.StatusCode, ra.channel.Name)
			ra.debugNote("同一 Key 改用非流式再发一次")
			goto retryWithAdapter
		}
		if !fallbackTried && ra.shouldFallbackOpenAIResponsesToChat(response.StatusCode, upErr) {
			chatAdapter := outbound.Get(outbound.OutboundTypeOpenAIChat)
			if chatAdapter != nil {
				fallbackTried = true
				outAdapter = chatAdapter
				// The retry is handled by the Chat adapter; expose that as the attempt's
				// active adapter so the terminal-observation guard evaluates the adapter
				// that actually produced the response (the old Responses adapter never
				// saw this wire, which skipped legitimate transcript recording).
				ra.outAdapter = chatAdapter
				ra.internalRequest = cloneInternalRequestForRetry(originalInternalRequest)
				_ = response.Body.Close()
				// Restore the original attempt's wire name, never map its RHS again.
				ra.applyModelMapping()
				// The downgrade forwards over chat/completions, which keeps no server-side
				// response state. Run the chat history bridge on the swapped wire so a
				// previous_response_id turn is rebuilt from the local transcript (or refused
				// with invalid_request_error) instead of silently forwarded context-stripped.
				ra.responsesDowngradedToChat = true
				if bridgeErr := ra.bridgeResponsesHistoryForChat(); bridgeErr != nil {
					return http.StatusBadRequest, bridgeErr
				}
				log.Infof("openai responses upstream returned compatibility status %d on channel %s; retrying same key via chat completions", response.StatusCode, ra.channel.Name)
				ra.debugNote("同一 Key 改走 chat/completions 再发一次")
				goto retryWithAdapter
			}
		}
		return response.StatusCode, upErr
	}

	// 处理响应
	if forceNonStreamUpstream {
		if err := ra.handleNonStreamResponseAsStream(ctx, response, outAdapter); err != nil {
			return response.StatusCode, ra.finishCommittedFailureMetricsOnly(err)
		}
		return response.StatusCode, nil
	}
	if (forceResponsesStreamUpstream || forceAnthropicStreamUpstream) && (originalStream == nil || !*originalStream) {
		if err := ra.handleStreamResponseAsNonStream(ctx, response, outAdapter, 0); err != nil {
			return response.StatusCode, ra.finishCommittedFailureMetricsOnly(err)
		}
		return response.StatusCode, nil
	}
	if forceResponsesStreamUpstream || forceAnthropicStreamUpstream || (ra.internalRequest.Stream != nil && *ra.internalRequest.Stream) {
		if err := ra.handleStreamResponse(ctx, response, outAdapter); err != nil {
			return response.StatusCode, ra.finishCommittedFailureMetricsOnly(err)
		}
		return response.StatusCode, nil
	}
	if err := ra.handleResponse(ctx, response, outAdapter); err != nil {
		return response.StatusCode, ra.finishCommittedFailureMetricsOnly(err)
	}
	return response.StatusCode, nil
}

// outboundBaseURL 保留方法形态给既有调用点（image_generation_bridge 等）；
// 实现已收拢到 outbound_request.go 的 channelOutboundBaseURL，规则一字不动。
func (ra *relayAttempt) outboundBaseURL() string {
	if ra == nil {
		return ""
	}
	return channelOutboundBaseURL(ra.channel, ra.internalRequest)
}

// outboundAdapterFor 选出本次尝试的出站适配器。
//
// 嵌入流量永远走通用 EmbeddingOutbound：它的报文只有 model/input/dimensions/
// encoding_format/user 五个字段，任何 OpenAI 兼容上游都吃这一套。渠道类型决定的是
// "能接什么"，不决定"嵌入报文长什么样"。一个被勾上 embeddings 能力位的 Responses 渠道
// （type 决定的是 ResponseOutbound）如果不纠正，就会拿嵌入请求序列化成 responses
// body —— 发出去的东西是错的。
//
// 渠道类型本身没有出厂适配器时（outbound.Get 返回 nil）原样返回 nil，让调用点既有的
// "unsupported channel type" 跳过逻辑继续生效。
func outboundAdapterFor(internalRequest *model.InternalLLMRequest, channelType outbound.OutboundType) model.Outbound {
	adapter := outbound.Get(channelType)
	if adapter == nil || internalRequest == nil || !internalRequest.IsEmbeddingRequest() {
		return adapter
	}
	if embeddingAdapter := outbound.Get(outbound.OutboundTypeOpenAIEmbedding); embeddingAdapter != nil {
		return embeddingAdapter
	}
	return adapter
}

// applyModelMapping also handles raw templates (single-channel racing and
// probes). Once frozen, the same wire name survives retries and downgrades.
func (ra *relayAttempt) applyModelMapping() {
	if ra == nil || ra.relayRequest == nil || ra.internalRequest == nil {
		return
	}
	if ra.wireModel == "" {
		ra.wireModel = ra.internalRequest.Model
		if ra.channel != nil {
			if wire, ok := dbmodel.ModelMappingLookup(ra.channel.ModelMapping, ra.wireModel); ok {
				ra.wireModel, ra.modelMapped = wire, true
			}
		}
	}
	ra.internalRequest.Model = ra.wireModel
}

func (ra *relayAttempt) applyTransformOptions() error {
	return ra.applyTransformOptionsWithInboundSetter(true)
}

func (ra *relayAttempt) applyTransformOptionsWithInboundSetter(updateInboundSetter bool) error {
	return ra.applyChannelOutboundShaping(updateInboundSetter)
}

func (ra *relayAttempt) routingCapabilityKey() string {
	if ra == nil {
		return ""
	}
	return routingCapabilityKey(ra.internalRequest, ra.channel)
}

func routingCapabilityKey(req *model.InternalLLMRequest, channel *dbmodel.Channel) string {
	if req == nil {
		return ""
	}
	capabilities := make([]string, 0, 3)
	if req.Stream != nil && *req.Stream {
		capabilities = append(capabilities, "stream")
	}
	if channel != nil && channel.AnthropicContext1M {
		capabilities = append(capabilities, "anthropic_context_1m")
	} else if model.AnthropicRequestWantsOneMillionBeta(req) {
		capabilities = append(capabilities, "anthropic_context_1m")
	}
	if req.IsEmbeddingRequest() {
		capabilities = append(capabilities, "embedding")
	}
	return strings.Join(capabilities, "+")
}

func (ra *relayAttempt) prepareClaudePlainClientShape() {
	if ra == nil || ra.internalRequest == nil {
		return
	}
	plainClient := !isNativeAnthropicClaudeShape(ra.internalRequest)
	model.ApplyClaudeCodeFallbackTools(ra.internalRequest, ra.channel != nil && shouldApplyChannelCloak(ra.channel.Cloak), plainClient)
	if plainClient && (ra.c == nil || !clientIsCLIShaped(ra.c.Request)) {
		ra.applyClaudeDefaultEffort()
	}
}

func isNativeAnthropicClaudeShape(req *model.InternalLLMRequest) bool {
	if req == nil || req.RawAPIFormat != model.APIFormatAnthropicMessage {
		return false
	}
	// Claude Code title / structured-output probes carry output_config and may deliberately
	// send tools: []; preserve them exactly instead of adding fallback agent tools.
	if rawJSONPresentRelay(req.AnthropicOutputConfig) {
		return true
	}
	// Raw thinking/context_management (or ordinary client tools) is not proof: non-CLI
	// clients can legally send those fields too. Only Claude Code's own system markers
	// prove an agent turn that should be preserved byte-shaped instead of synthesized.
	if messagesContainClaudeCodeSystemPrompt(req.Messages) {
		return true
	}
	return false
}

func rawJSONPresentRelay(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func messagesContainClaudeCodeSystemPrompt(messages []model.Message) bool {
	for _, msg := range messages {
		switch strings.ToLower(strings.TrimSpace(msg.Role)) {
		case "system", "developer":
			text := ""
			if msg.Content.Content != nil {
				text = strings.TrimSpace(*msg.Content.Content)
			}
			if strings.HasPrefix(text, "x-anthropic-billing-header:") || strings.Contains(text, "built on Anthropic's Claude Agent SDK") {
				return true
			}
		}
	}
	return false
}
