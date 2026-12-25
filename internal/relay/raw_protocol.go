package relay

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	resp "github.com/zhizhishu/moxia/internal/httperror"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

type RawProtocolOptions struct {
	Endpoint        string
	Name            string
	DefaultModel    string
	BinaryResponse  bool
	NonBilling      bool
	ResponseLogNote string
	// OmitAbsentModel：客户端 JSON 正文里**没有** model 字段时，上游正文也不补。
	//
	// 为什么需要：xAI 语音 REST（POST /v1/tts）的正文是 {text, voice_id, language…}，
	// 协议里根本没有 model（模型由端点本身决定）。raw 默认会把路由用的模型名写进
	// 正文，对这类上游就是往请求里凭空塞一个它不认识的字段。客户端自己带了 model
	// 时仍照旧改写（model_mapping 照常生效）。零值 = 改动前行为，存量端点字节不变。
	OmitAbsentModel bool
	// RejectStream：客户端 stream=true 时直接 400（OpenAI Decisions API 不支持流式）。
	RejectStream bool
	// PerCallBilling：成功但响应里没有任何 token 用量时，按模型价格行的 per_call
	// 计一次费（与 /v1/videos、异步图片同一口径）。零值 = 改动前行为。
	PerCallBilling bool
	// Set from the original form: absent model parts are never added on the wire.
	hasMultipartModel bool
}

func RawProtocolHandler(options RawProtocolOptions, c *gin.Context) {
	options = normalizeRawProtocolOptions(options)
	ctx := c.Request.Context()

	apiKeyID := c.GetInt("api_key_id")
	userID := c.GetInt("user_id")

	bc, err := bodycache.New(c.Request.Body)
	if err != nil {
		var tooLarge *bodycache.BodyTooLargeError
		if errors.As(err, &tooLarge) {
			resp.Error(c, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() {
		if cerr := bc.Close(); cerr != nil {
			log.Warnf("failed to close raw protocol body cache: %v", cerr)
		}
	}()

	contentType := c.GetHeader("Content-Type")
	isMultipart := strings.Contains(strings.ToLower(contentType), "multipart/form-data")
	// 同用户同内容重发本地拦截（next-1130 第 2 件）：正文已读进可重读缓存，指纹取完整
	// 有序内容。拿不到完整内容就是 nil，沿原路径。
	policyReplay := loadPolicyReplayPlanFromBodyCache(userID, apiKeyID, contentType, bc)

	var (
		requestModel string
		stream       bool
		boundary     string
		jsonPayload  map[string]any
	)
	if isMultipart {
		_, params, perr := mime.ParseMediaType(contentType)
		if perr != nil {
			resp.Error(c, http.StatusBadRequest, "invalid multipart content-type")
			return
		}
		boundary = strings.TrimSpace(params["boundary"])
		if boundary == "" {
			resp.Error(c, http.StatusBadRequest, "invalid multipart boundary")
			return
		}
		m, s, perr := parseMultipartModelAndStreamWithDefault(bc, boundary, options.DefaultModel, &options.hasMultipartModel)
		if perr != nil {
			resp.Error(c, http.StatusBadRequest, perr.Error())
			return
		}
		requestModel = m
		stream = s
	} else {
		payload, m, s, perr := parseJSONModelAndStreamWithDefault(bc, options.DefaultModel)
		if perr != nil {
			resp.Error(c, http.StatusBadRequest, perr.Error())
			return
		}
		jsonPayload = payload
		requestModel = m
		stream = s
	}

	if stream && options.RejectStream {
		resp.Error(c, http.StatusBadRequest, "streaming is not supported on this endpoint")
		return
	}

	supportedModels := strings.TrimSpace(c.GetString("supported_models"))
	if !op.IsModelSupported(supportedModels, requestModel) {
		resp.Error(c, http.StatusBadRequest, "model not supported")
		return
	}

	routeResult, status, message, err := selectRouteGroup(c, apiKeyID, requestModel)
	if err != nil || status != 0 {
		if message == "" && err != nil {
			message = err.Error()
		}
		resp.Error(c, status, message)
		return
	}
	scope := originalDispatchScope(c, apiKeyID, userID, requestModel, routeResult, nil)
	// 风控审查（next-1129b）：raw 协议是主链之外的独立转发入口（audio / embeddings /
	// responses-compact / tts 等都在这里），全局/指定渠道范围必须同样覆盖。候选确定后读一次
	// 设置并绑上这次请求的方案（bindPlan，不二次选档）；真正的判定在每个候选渠道的发包前。
	auditPlan := loadRequestAuditPlan(ctx, apiKeyID).bindPlan(c, routeResult.AccessPlan)
	group, dedicatedLocked := rawDedicatedTier(options, routeResult.Group, false)
	group = enrichGroupForSmartRouting(ctx, group, stream)
	clientSession := deriveClientSessionInfo(c.Request.Header, nil)
	if clientSession.Key == "" && jsonPayload != nil {
		clientSession = deriveRawProtocolClientSessionInfo(jsonPayload)
	}
	clientSessionKey := clientSession.Key

	stickyEnabled := routeStickyEnabled(group.Mode, clientSession.Source)
	iter := balancer.NewIteratorWithSession(group, apiKeyID, requestModel, clientSessionKey, stickyEnabled)
	compactPreviousResponseID := ""
	if isResponsesCompactRawProtocol(options) {
		compactPreviousResponseID = rawProtocolPreviousResponseID(jsonPayload)
		prioritizeRawProtocolResponsesOwner(ctx, iter, compactPreviousResponseID, apiKeyID, userID)
	}
	if iter.Len() == 0 {
		resp.Error(c, http.StatusServiceUnavailable, "no available channel")
		return
	}

	metrics := newRawProtocolRelayMetrics(apiKeyID, userID, c.GetString("request_ip"), requestModel, options.Name, c.Request.URL.Path)
	c.Set(requestLogIDContextKey, metrics.LogID)
	metrics.quota, err = admitRelayUserQuota(c, requestModel)
	if err != nil {
		resp.Error(c, relayUserQuotaErrorStatus(err), err.Error())
		return
	}
	defer metrics.quota.close()
	metrics.RequestUserAgent = c.Request.UserAgent()
	metrics.SetAccessPlan(routeResult.AccessPlan, routeResult.AccessRouteRule, routeResult.AccessRouteUsed)
	metrics.SetClientSession(clientSession)
	metrics.RequestContent = metrics.upstreamBodyLog.contentWithImages(func(capture *imageCapture) string {
		return buildRawProtocolRequestContentWith(isMultipart, bc, jsonPayload, options.Name, capture)
	})
	// 调试模式：挂记录器（只读观察，关着时 ctx 原样）并记下这次选路。
	ctx = metrics.enableDebugCapture(ctx, c.Request.Header)
	metrics.debug.route("primary", group, iter, stickyEnabled)

	var (
		lastErr          error
		allAttempts      []model.ChannelAttempt
		attemptTerms     []string
		attemptSecrets   []string // 实际用过渠道的 key/base URL 原文，供回下游报错精确打码
		triedReturnGroup bool
		// 渠道级硬限流闸门（见 balancer/channel_gate.go）整轮排队状态：gateSkippedCount/
		// gateSkipReason 汇总被拒事实，gateSkippedChannels 收集被拒渠道（含上限配置）供
		// 整轮排队探测，gateRequeued 保证整轮排队只发生一次。语义与 relay.go Handler 一致。
		gateSkippedCount    int
		gateSkipReason      string
		gateSkippedChannels []balancer.GateCandidate
		gateRequeued        bool
	)

runIterator:
	for iter.Next() {
		select {
		case <-ctx.Done():
			log.Infof("request context canceled, stopping raw protocol retry")
			metrics.Save(ctx, false, context.Canceled, append(allAttempts, iter.Attempts()...))
			return
		default:
		}

		item := iter.Item()

		channel, err := op.ChannelGet(item.ChannelID, ctx)
		if err != nil {
			log.Warnf("failed to get channel %d: %v", item.ChannelID, err)
			iter.Skip(item.ChannelID, 0, fmt.Sprintf("channel_%d", item.ChannelID), fmt.Sprintf("channel not found: %v", err))
			lastErr = err
			continue
		}
		if !channel.Enabled {
			iter.Skip(channel.ID, 0, channel.Name, "channel disabled")
			continue
		}
		if dedicated, _ := rawDedicatedType(options); dedicatedLocked && channel.Type != dedicated {
			iter.Skip(channel.ID, 0, channel.Name, "dedicated channel type changed")
			continue
		}
		if channel.Type == outbound.OutboundTypeCustomOpenAIChat {
			iter.Skip(channel.ID, 0, channel.Name, CustomChannelNoFullURLReason)
			continue
		}
		if !rawProtocolAllowsChannel(options, channel.Type) {
			reason := fmt.Sprintf("unsupported channel type for raw protocol: %d", channel.Type)
			if isSystemoneRawProtocol(options) && channel.Type == outbound.OutboundTypeOpenAIEmbedding {
				reason = fmt.Sprintf("unsupported channel type for systemone: %d", channel.Type)
			}
			iter.Skip(channel.ID, 0, channel.Name, reason)
			continue
		}

		item.ModelName = wireModelForItem(channel, item)
		iter.RemapCurrentModel(item.ModelName)
		attemptTerms = appendAttemptTerms(attemptTerms, channel, requestModel, item.ModelName)

		availableKeys := channel.GetAvailableChannelKeys()
		if len(availableKeys) == 0 {
			iter.Skip(channel.ID, 0, channel.Name, "no available key")
			continue
		}
		preferredKeyID := 0
		if ownerKeyID := responsesOwnerKeyForChannel(ctx, compactPreviousResponseID, channel.ID, apiKeyID, userID); ownerKeyID > 0 {
			preferredKeyID = ownerKeyID
		} else if stickyKeyID := iter.StickyKeyIDForCurrentChannel(channel.ID); stickyKeyID > 0 {
			preferredKeyID = stickyKeyID
		}
		availableKeys = balancer.PrioritizeChannelKeysByHealth(availableKeys, channel.ID, item.ModelName, preferredKeyID)

		for keyIndex, usedKey := range availableKeys {
			attemptSecrets = append(attemptSecrets, attemptSecretValues(channel, usedKey.ChannelKey)...)
			if !channel.DisableCircuitBreaker && iter.SkipCircuitBreak(channel.ID, usedKey.ID, channel.Name) {
				continue
			}

			// 同用户同内容重发（next-1130 第 2 件）：这份内容还在上游政策拒绝的拦截期内，
			// 本地直接收尾（不占闸门、不发业务字节、不问决策模型）。
			if policyReplay.blockPolicyReplayPlain(c) {
				return
			}

			// 风控审查（next-1129b）：候选渠道已确定、还没占闸门名额/封口、没发包。
			// 范围外不读 body；命中 block 直接结束，不再换渠道。
			readAuditBody := auditSampleFromBodyCache(bc, boundary)
			if auditPlan.blocksChannel(ctx, channel.ID, func() requestaudit.RequestInput {
				input := readAuditBody()
				switch options.Endpoint {
				case "/audio/transcriptions", "/audio/translations", "/stt":
					input.MultipartAudioFile = true
				}
				return input
			}) {
				writeRequestAuditBlockedPlain(c, auditPlan)
				return
			}

			log.Infof("raw protocol %s request model %s, mode: %d, forwarding to channel: %s model: %s (attempt %d/%d, key %d/%d, sticky=%t, stream=%t)",
				options.Name, requestModel, group.Mode, channel.Name, item.ModelName,
				iter.Index()+1, iter.Len(), keyIndex+1, len(availableKeys), iter.IsSticky(), stream)

			// 渠道级硬限流闸门（见 balancer/channel_gate.go）：真正发往上游之前，先原子地占住本渠道的
			// 「并发位 + RPM 名额」。占不到就不是失败，是「此刻发不出去」——不碰熔断/健康分/失败统计，
			// 只记一条 skipped 审计。闸门只按渠道计数，同渠道剩下的 key 命中的是同一道闸，直接换渠道。
			// maxWait=0：占不到位立即退，整轮排队在收尾统一做（绝不在单个候选内各等 3s）。
			releaseGate, gateReason := balancer.AdmitChannelGate(ctx, channel.ID, channel.MaxConcurrent, channel.RPMLimit, channel.TPMLimit, estInputTokensForBodyBytes(bc.Size()), 0, func() bool { return ctx.Err() != nil })
			if gateReason != "" {
				if releaseGate != nil {
					releaseGate.Release()
				}
				iter.Skip(channel.ID, 0, channel.Name, gateReason)
				gateSkippedCount++
				gateSkipReason = gateReason
				gateSkippedChannels = appendGateCandidates(gateSkippedChannels, []balancer.GateCandidate{{
					ChannelID:      channel.ID,
					MaxConcurrent:  channel.MaxConcurrent,
					RPMLimit:       channel.RPMLimit,
					QueueSize:      channel.QueueSize,
					QueueTimeoutMs: channel.QueueTimeoutMs,
				}})
				break
			}

			span := iter.StartAttempt(channel.ID, usedKey.ID, channel.Name)
			recordAttemptProxy(span, channel)
			metrics.targetUpstream(channel, usedKey.ID, usedKey.ChannelKey)
			forwardCompactCursor := true
			if isResponsesCompactRawProtocol(options) && strings.TrimSpace(compactPreviousResponseID) != "" {
				forwardCompactCursor = shouldForwardRawProtocolResponsesCursor(ctx, iter, compactPreviousResponseID, channel.ID, usedKey.ID, clientSession.Source, apiKeyID, userID)
			}
			statusCode, written, usage, upstreamCT, upstreamResponseID, fwdErr := func() (int, bool, *imagesUsage, string, string, error) {
				ctx := standaloneAttemptContext(ctx, c, scope, usedKey, group.PlanRoute, triedReturnGroup, iter.Index() != 0 || keyIndex != 0 || gateRequeued)
				// The send boundary seals the ticket; earlier failures refund the reservation.
				if releaseGate != nil {
					defer releaseGate.Release()
				}
				return rawProtocolAttemptWithGate(ctx, options, c, bc, isMultipart, boundary, jsonPayload, stream, channel, usedKey.ChannelKey, group.FirstTokenTimeOut, metrics, item.ModelName, clientSessionKey, forwardCompactCursor, usedKey.ID, releaseGate)
			}()
			if errors.Is(fwdErr, errRescuePlanRevoked) {
				span.End(model.AttemptSkipped, 0, errRescuePlanRevoked.strategy)
				denied := writeStandaloneDenial(c, requestModel)
				metrics.setPublicError(publicFailureStatus, publicFailureCode)
				metrics.Save(ctx, false, denied, append(allAttempts, iter.Attempts()...))
				return
			}
			usedAt := time.Now().Unix()

			if fwdErr == nil {
				metrics.ActualModel = item.ModelName
				if usage != nil && !options.NonBilling {
					if isDecisionsRawProtocol(options) {
						// OpenAI Decisions API（gpt-6-luna）：输出免费，只按输入计费
						// （官方价目 output $0）。价格本身不写死、仍走模型价目表——
						// 这里只是把输出 token 清零，等效于输出单价为零时的结果。
						usage.OutputTokens = 0
						usage.CompletionTokens = 0
					}
					metrics.SetUsage(item.ModelName, *usage)
				}
				if options.PerCallBilling && !options.NonBilling && !rawProtocolUsagePositive(usage) {
					applyRawProtocolPerCallCost(metrics, item.ModelName)
				}
				metrics.ResponseContent = buildRawProtocolResponseContent(options, stream, upstreamCT, usage)
				if isResponsesCompactRawProtocol(options) && strings.TrimSpace(upstreamResponseID) != "" {
					rootHash := responsesConversationRootForRequest(ctx, compactPreviousResponseID, apiKeyID, userID)
					if rootHash == "" {
						rootHash = op.ResponseSessionIDHash(strings.TrimSpace(upstreamResponseID))
					}
					generation := channelKeyCredentialGeneration(channel, usedKey)
					recordResponsesSessionWithGeneration(ctx, upstreamResponseID, channel.ID, usedKey.ID, generation, apiKeyID, userID, rootHash, responseSessionSourceResponses, true)
				}

				costDelta := metrics.Stats.InputCost + metrics.Stats.OutputCost
				op.ChannelKeyRecordUse(usedKey, statusCode, usedAt, costDelta)

				span.End(model.AttemptSuccess, statusCode, "")
				balancer.RecordRuntimeSuccess(channel.ID, usedKey.ID, item.ModelName, balancer.AttemptRuntimeMetrics{
					Duration:     span.Duration(),
					FirstToken:   firstTokenDurationSince(metrics.FirstToken, span.StartedAt()),
					OutputTokens: metrics.Stats.OutputToken,
					Stream:       stream,
				})
				balancer.RecordSuccess(channel.ID, usedKey.ID, item.ModelName)
				if stickyEnabled {
					balancer.SetStickyWithSessionKeyGeneration(apiKeyID, requestModel, iter.StickySessionKey(clientSessionKey), channel.ID, usedKey.ID, channelKeyCredentialGeneration(channel, usedKey))
				}

				metrics.Save(ctx, true, nil, append(allAttempts, iter.Attempts()...))
				return
			}

			recordStatusCode := attemptStatusCode(statusCode, fwdErr)
			// 同用户同内容重发（next-1130 第 2 件）：结构化上游政策拒绝抢在失败响应/换家
			// 之前落表；普通 4xx/5xx 与客户端中断都不写。
			policyReplay.noteDenial(fwdErr, recordStatusCode, channel.ID, requestModel, policyReplaySample(auditSampleFromBodyCache(bc)))
			op.ChannelKeyRecordUse(usedKey, recordStatusCode, usedAt, 0)
			span.End(model.AttemptFailed, recordStatusCode, auditErrorMessage(fwdErr, attemptAuditSecrets(channel, usedKey.ChannelKey)...))
			breakerCounted := shouldRecordBreakerFailure(recordStatusCode, fwdErr) && !rawUnsupportedOnGeneric(options, channel.Type, statusCode)
			if !channel.DisableCircuitBreaker && breakerCounted {
				retryAfter, _ := retryAfterFromError(fwdErr)
				balancer.RecordRuntimeFailure(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, span.Duration(), retryAfter)
				balancer.RecordFailureWithStatus(channel.ID, usedKey.ID, item.ModelName, recordStatusCode)
				applyCircuitErrorRules(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, fwdErr)
			}

			// Gate on `written` (this attempt actually streamed real content), NOT
			// c.Writer.Written(): a pre-first-byte keepalive may have flushed only ignorable
			// ":\n\n" comments (Written()==true) without committing any real content, and
			// those must not block failover to the next channel/key — the any channel relies
			// on retrying through its bad windows. The exhausted-all-channels path below
			// handles the "committed only comments, then every channel failed" case.
			if isPassthroughIdentityError(fwdErr) {
				writeRawIdentityFailure(c, metrics)
				metrics.Save(ctx, false, fwdErr, append(allAttempts, iter.Attempts()...))
				return
			}
			if written {
				// 同收尾路径的口径（Fusion 三轮）：上游自己的 response.failed 终态/已打码的
				// 安全错误帧已经给过客户端一帧，这里只补失败记账，绝不再写第二帧。
				terminalAlreadyDelivered := errors.Is(fwdErr, errImagesUpstreamErrorFrame)
				if !terminalAlreadyDelivered {
					var failedTerm *upstreamStreamFailedTerminalError
					terminalAlreadyDelivered = errors.As(fwdErr, &failedTerm)
				}
				if !terminalAlreadyDelivered && isResponsesInboundPath(c.Request.URL.Path) {
					if message := responsesStreamFailureMessage(fwdErr); message != "" {
						writeResponsesFailedSSE(c, requestModel, "upstream_error", message)
					}
				}
				metrics.Save(ctx, false, fwdErr, append(allAttempts, iter.Attempts()...))
				return
			}

			lastErr = fmt.Errorf("channel %s failed: %w", channel.Name, fwdErr)
			if !shouldTryNextChannelKey(recordStatusCode) {
				break
			}
		}
	}

	allAttempts = append(allAttempts, iter.Attempts()...)
	if shouldReturnToOriginalGroup(routeResult, triedReturnGroup) {
		triedReturnGroup = true
		fallbackGroup, err := op.GroupGetEnabledMap(requestModel, ctx)
		if err != nil {
			lastErr = err
		} else {
			fallbackGroup, dedicatedLocked = rawDedicatedTier(options, fallbackGroup, dedicatedLocked)
			fallbackGroup = enrichGroupForSmartRouting(ctx, fallbackGroup, stream)
			stickyEnabled = routeStickyEnabled(fallbackGroup.Mode, clientSession.Source)
			fallbackIter := balancer.NewIteratorWithSession(fallbackGroup, apiKeyID, requestModel, clientSessionKey, stickyEnabled)
			fallbackIter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
			if isResponsesCompactRawProtocol(options) {
				prioritizeRawProtocolResponsesOwner(ctx, fallbackIter, compactPreviousResponseID, apiKeyID, userID)
			}
			metrics.debug.route("fallback", fallbackGroup, fallbackIter, stickyEnabled)
			if fallbackIter.Len() > 0 {
				group = fallbackGroup
				iter = fallbackIter
				goto runIterator
			}
		}
	}

	// 渠道级硬限流闸门：一整轮候选跑完仍全被拒、且本请求还没排过队时，先排队——预算取
	// 候选渠道里最大的 QueueTimeoutMs（ChannelGateQueueBudget，QueueSize=0 则不排），每
	// 25ms 探一遍被跳过的渠道是否有任一空位；有就重跑一轮候选（只重跑一次）。等不到或
	// 客户端断开，走下面的 429 终态（与 relay.go Handler 的 channel_rate_limited 同口径）。
	if !gateRequeued && lastErr == nil && gateSkippedCount > 0 && !c.Writer.Written() {
		gateRequeued = true
		if balancer.ChannelGateWaitAnyOpen(ctx, gateSkippedChannels, balancer.ChannelGateQueueBudget(gateSkippedChannels), func() bool { return ctx.Err() != nil }) {
			group, dedicatedLocked = rawDedicatedTier(options, group, dedicatedLocked)
			iter = balancer.NewIteratorWithSession(group, apiKeyID, requestModel, clientSessionKey, stickyEnabled)
			iter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
			if isResponsesCompactRawProtocol(options) {
				prioritizeRawProtocolResponsesOwner(ctx, iter, compactPreviousResponseID, apiKeyID, userID)
			}
			metrics.debug.route("gate-requeue", group, iter, stickyEnabled)
			goto runIterator
		}
	}

	finalErr := lastErr
	// 整轮候选全被闸门拒（一次真实发送都没有）：终态同 relay.go——429 channel_rate_limited。
	gateExhausted := lastErr == nil && gateSkippedCount > 0 && !c.Writer.Written()
	if finalErr == nil {
		if gateExhausted {
			finalErr = newChannelGateExhaustedError(gateSkipReason)
		} else {
			finalErr = routeSelectionErrorFromAttempts(allAttempts)
		}
	}
	metrics.Save(ctx, false, finalErr, allAttempts)
	status, _, code, message := relayErrorResponseFor(finalErr, clientErrorScope{RequestModel: requestModel, Secrets: attemptSecrets, Terms: attemptTerms})
	if gateExhausted {
		status, code, message = http.StatusTooManyRequests, channelRateLimitedCode, channelRateLimitedMessage
		c.Header("Retry-After", strconv.Itoa(channelRateLimitedRetryAfterSeconds))
	}
	if c.Writer.Written() {
		// A pre-first-byte keepalive committed the SSE stream (only ignorable ":\n\n"
		// comments, never real content) while we failed over across every channel. The
		// status line is locked, so resp.ErrorWithCode cannot set a status and would splice
		// JSON into the stream; deliver the failure as an in-band SSE error event instead.
		//
		// 两种终态已经在流里给过客户端一帧，绝不再补第二帧（Fusion 三轮）：
		//   - errImagesUpstreamErrorFrame：proxySSE 已写过一帧打码后的安全错误；
		//   - upstreamStreamFailedTerminalError：上游自己的 response.failed 终态帧已透传，
		//     这里只做失败记账。
		if errors.Is(finalErr, errImagesUpstreamErrorFrame) {
			return
		}
		var failedTerm *upstreamStreamFailedTerminalError
		if errors.As(finalErr, &failedTerm) {
			return
		}
		if isResponsesInboundPath(c.Request.URL.Path) {
			if m := responsesStreamFailureMessage(finalErr); m != "" {
				writeResponsesFailedSSE(c, requestModel, code, m)
			} else {
				writeResponsesFailedSSE(c, requestModel, code, message)
			}
		}
		return
	}
	resp.ErrorWithCode(c, status, code, message)
}
