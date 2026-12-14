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
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/relay/errorjudge"
	"github.com/zhizhishu/moxia/internal/requestsource"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

const imagesUpstreamErrorBodyLimit = 16 * 1024

// streamKeepaliveComment 是注入到 Images SSE 透传流的 keepalive 心跳。Images 走
// OpenAI 兼容流，与主路径 handleStreamResponse 的 OpenAI 心跳一致使用 SSE 注释行
// (":\n\n")：合法、被客户端忽略、不污染数据流、也不参与 usage/id 扫描。
var streamKeepaliveComment = []byte(":\n\n")

// ImagesHandler 是 OpenAI Images API 的统一 relay 入口。
// endpoint 形如：/images/generations、/images/edits、/images/variations（不含 /v1 前缀）。
func ImagesHandler(endpoint string, c *gin.Context) {
	ctx := c.Request.Context()

	apiKeyID := c.GetInt("api_key_id")
	userID := c.GetInt("user_id")

	// 缓存请求体，支持多次重试重放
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
			log.Warnf("failed to close images body cache: %v", cerr)
		}
	}()

	contentType := c.GetHeader("Content-Type")
	isMultipart := strings.Contains(strings.ToLower(contentType), "multipart/form-data")
	// 同用户同内容重发本地拦截（next-1130 第 2 件）：正文已读进可重读缓存，指纹取完整
	// 有序内容（multipart 哈希文件字节与对应字段）。拿不到完整内容就是 nil，沿原路径。
	policyReplay := loadPolicyReplayPlanFromBodyCache(userID, apiKeyID, contentType, bc)

	// 解析 requestModel 与 stream（严格模式：model 必填）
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
		m, s, perr := parseMultipartModelAndStream(bc, boundary)
		if perr != nil {
			resp.Error(c, http.StatusBadRequest, perr.Error())
			return
		}
		requestModel = m
		stream = s
	} else {
		payload, m, s, perr := parseJSONModelAndStream(bc)
		if perr != nil {
			resp.Error(c, http.StatusBadRequest, perr.Error())
			return
		}
		jsonPayload = payload
		requestModel = m
		stream = s
	}

	// supported_models 校验（复用 APIKeyAuth 注入）
	supportedModels := strings.TrimSpace(c.GetString("supported_models"))
	if !op.IsModelSupported(supportedModels, requestModel) {
		resp.Error(c, http.StatusBadRequest, "model not supported")
		return
	}

	// 渠道测试（内部调用）：context 被显式钉了渠道就只转发这一个渠道，跳过分组选路。
	// 生产请求不会带这个标记（见 images_test_entry.go 文件头），所以下面的选路照旧。
	if testChannel, pinned := imagesChannelTestPinFor(c); pinned {
		forwardImagesChannelTest(c, endpoint, testChannel, requestModel, stream, isMultipart, bc, boundary, jsonPayload)
		return
	}

	// 获取通道分组
	routeResult, status, message, err := selectRouteGroup(c, apiKeyID, requestModel)
	if err != nil || status != 0 {
		if message == "" && err != nil {
			message = err.Error()
		}
		resp.Error(c, status, message)
		return
	}

	// 风控审查（next-1129b）：OpenAI Images 是主链之外的独立转发入口，全局/指定渠道
	// 范围必须同样覆盖。候选确定后读一次设置并绑上这次请求的方案（bindPlan，不二次选档）。
	auditPlan := loadRequestAuditPlan(ctx, apiKeyID).bindPlan(c, routeResult.AccessPlan)
	group := enrichGroupForSmartRouting(ctx, routeResult.Group, stream)
	// Image generation is stateless per request, so session stickiness is derived from
	// explicit client session headers only. Unlike raw_protocol we intentionally do NOT
	// add a raw-body fingerprint fallback here: a body hash would just give every
	// one-shot image request its own throwaway sticky slot with no continuity benefit,
	// so header-less image traffic keeps the api-key+model affinity (warmer channels).
	clientSession := deriveClientSessionInfo(c.Request.Header, nil)
	clientSessionKey := clientSession.Key

	// 创建迭代器（策略排序 + 粘性优先）
	stickyEnabled := routeStickyEnabled(group.Mode, clientSession.Source)
	iter := balancer.NewIteratorWithSession(group, apiKeyID, requestModel, clientSessionKey, stickyEnabled)
	if iter.Len() == 0 {
		resp.Error(c, http.StatusServiceUnavailable, "no available channel")
		return
	}

	// 初始化 Metrics（Images 独立，避免 b64_json 内存膨胀）
	metrics := newImagesRelayMetrics(apiKeyID, userID, c.GetString("request_ip"), requestModel, imageEndpointName(endpoint), c.Request.URL.Path)
	metrics.RequestSource = requestsource.FromContext(ctx)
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
		return buildImagesRequestContentForLogWith(isMultipart, bc, jsonPayload, capture)
	})
	// 调试模式：挂记录器（只读观察，关着时 ctx 原样）并记下这次选路。
	ctx = metrics.enableDebugCapture(ctx, c.Request.Header)
	metrics.debug.route("primary", group, iter, stickyEnabled)

	var (
		lastErr          error
		allAttempts      []model.ChannelAttempt
		attemptSecrets   []string // 实际用过渠道的 key/base URL 原文，供回下游报错精确打码
		triedReturnGroup bool
		// 渠道级硬限流闸门（见 balancer/channel_gate.go）整轮排队状态：gateSkippedCount/
		// gateSkipReason 汇总被拒事实，gateSkippedChannels 收集被拒渠道（含上限配置）供
		// 整轮排队探测，gateRequeued 保证整轮排队只发生一次。语义与 relay.go Handler 一致。
		gateSkippedCount    int
		gateSkipReason      string
		gateSkippedChannels []balancer.GateCandidate
		gateRequeued        bool
		// 首字超时未提交时的「同渠道重试」状态（next-1129b 第 2 件）。主链的同渠道重试由
		// 自动救援循环承担（它每轮重打候选，单渠道也能连续救），图片链没有救援循环，所以
		// 候选（含回退池）全跑完之后按同一口径在当前渠道再补一次：
		//   - firstTokenRetryItem：上一次「首字超时 + 没提交」失败的候选（原始分组条目）；
		//   - firstTokenRetryPending：最后一次失败是否就是要按这个口径重试的失败；
		//   - firstTokenRetried：只能补一次，绝不因为慢上游把请求拖成无限重试。
		firstTokenRetryItem    model.GroupItem
		firstTokenRetryPending bool
		firstTokenRetried      bool
	)

runIterator:
	for iter.Next() {
		select {
		case <-ctx.Done():
			log.Infof("request context canceled, stopping retry")
			metrics.Save(ctx, false, context.Canceled, append(allAttempts, iter.Attempts()...))
			return
		default:
		}

		item := iter.Item()
		// candidateItem 保留改写前的分组条目（ModelName 还是客户端别名），供「无候选就在当前
		// 渠道重试」重建单候选迭代器：重跑时照样按渠道映射改写，与第一轮逐字节一致。
		candidateItem := item

		// 获取通道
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

		// Images can either be OpenAI-compatible pass-through (OpenAI/Custom/xAI-style
		// routers) or Gemini native adaptation (generateContent / Imagen predict).
		if !isImagesEndpointCompatibleChannelType(channel.Type) {
			iter.Skip(channel.ID, 0, channel.Name, fmt.Sprintf("unsupported channel type: %d", channel.Type))
			continue
		}
		if channel.Type == outbound.OutboundTypeCustomOpenAIChat {
			if _, ok := customChannelAbsoluteURL(channel.OpenAIImagesPath); !ok {
				iter.Skip(channel.ID, 0, channel.Name, CustomChannelNoFullURLReason)
				continue
			}
		}

		// The fallback group keeps the client-facing alias on the candidate; this handler
		// forwards item.ModelName (and keys the breaker/metrics) directly, so rewrite it to
		// the upstream model now so Grok/Gemini detection and usage logs see the real model.
		if mapped, ok := channel.ModelMapping[item.ModelName]; ok && mapped != "" {
			item.ModelName = mapped
			iter.RemapCurrentModel(mapped)
		}

		availableKeys := channel.GetAvailableChannelKeys()
		if len(availableKeys) == 0 {
			iter.Skip(channel.ID, 0, channel.Name, "no available key")
			continue
		}
		if stickyKeyID := iter.StickyKeyIDForCurrentChannel(channel.ID); stickyKeyID > 0 {
			availableKeys = balancer.PrioritizeChannelKeysByHealth(availableKeys, channel.ID, item.ModelName, stickyKeyID)
		} else {
			availableKeys = balancer.PrioritizeChannelKeysByHealth(availableKeys, channel.ID, item.ModelName, 0)
		}

		for keyIndex, usedKey := range availableKeys {
			attemptSecrets = append(attemptSecrets, attemptSecretValues(channel, usedKey.ChannelKey)...)
			// 熔断检查（熔断 key 使用 actualModel=item.ModelName）
			if !channel.DisableCircuitBreaker && iter.SkipCircuitBreak(channel.ID, usedKey.ID, channel.Name) {
				continue
			}

			// 同用户同内容重发（next-1130 第 2 件）：这份内容还在上游政策拒绝的拦截期内，
			// 本地直接收尾（不占闸门、不发业务字节、不问决策模型）。
			if policyReplay.blockPolicyReplayPlain(c) {
				return
			}

			// 风控审查在发包前执行；范围外不读正文，multipart 随原边界结构化提取。
			if auditPlan.blocksChannel(ctx, channel.ID, auditSampleFromBodyCache(bc, boundary)) {
				writeRequestAuditBlockedPlain(c, auditPlan)
				return
			}

			log.Infof("images request model %s, mode: %d, forwarding to channel: %s model: %s (attempt %d/%d, key %d/%d, sticky=%t, stream=%t)",
				requestModel, group.Mode, channel.Name, item.ModelName,
				iter.Index()+1, iter.Len(), keyIndex+1, len(availableKeys), iter.IsSticky(), stream)

			// 渠道级硬限流闸门（见 balancer/channel_gate.go）：真正发往上游之前，先原子地占住本渠道的
			// 「并发位 + RPM 名额」。占不到就不是失败，是「此刻发不出去」——不碰熔断/健康分/失败统计，
			// 只记一条 skipped 审计。闸门只按渠道计数，所以同渠道剩下的 key 命中的是同一道闸，直接换渠道。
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
			metrics.debug.target(channel, usedKey.ID)

			// 尝试一次转发
			var (
				statusCode int
				committed  bool // 真内容已写给下游（committed 分界，见 imagesAttempt 注释）
				usage      *imagesUsage
				upstreamCT string
				fwdErr     error
			)
			func() {
				finishRuntimeAttempt := balancer.BeginRuntimeAttempt(channel.ID, usedKey.ID, item.ModelName)
				defer finishRuntimeAttempt()
				// 并发位与在途位分开释放（两者都幂等）：成功/失败/panic 都会经这里。
				// 流式响应是把上游读完才返回的，所以并发位最长跟着响应 body 的生命周期走。
				// 票本身交给下面的实际发送函数（imagesAttempt / geminiImagesAttempt）：本地 URL/body/
				// 头/HTTP client 构造失败时票保持未封口，这个 defer 的 Release 会把 RPM/TPM 预占退还。
				if releaseGate != nil {
					defer releaseGate.Release()
				}
				if channel.Type == outbound.OutboundTypeGemini {
					statusCode, committed, usage, upstreamCT, fwdErr = geminiImagesAttempt(ctx, endpoint, c, isMultipart, bc, boundary, jsonPayload, stream, channel, usedKey.ChannelKey, metrics, item.ModelName, releaseGate)
				} else {
					statusCode, committed, usage, upstreamCT, fwdErr = imagesAttempt(ctx, endpoint, c, bc, isMultipart, boundary, jsonPayload, stream, channel, usedKey.ChannelKey, group.FirstTokenTimeOut, metrics, item.ModelName, releaseGate)
				}
			}()

			usedAt := time.Now().Unix()

			if fwdErr == nil {
				// 日志张数跟随**实际可举证交付**（P2-6），不是请求 n。
				metrics.ImageCount = metrics.DeliveredImages()
				// ====== 成功 ======
				metrics.ActualModel = item.ModelName
				if usage != nil {
					metrics.SetUsageFromImages(item.ModelName, *usage)
				}
				// 计费口径与异步生图同一份（见 images_billing.go）：配了按张价就按张收，
				// 张数取可举证的实际交付数；一张也举证不了就零元，绝不退回请求 n（P2-6）。
				metrics.ApplyDeliveredImagePricing(item.ModelName)
				metrics.ResponseContent = buildImagesResponseContentForLog(stream, upstreamCT, usage)

				costDelta := metrics.Stats.InputCost + metrics.Stats.OutputCost
				op.ChannelKeyRecordUse(usedKey, statusCode, usedAt, costDelta)

				span.End(model.AttemptSuccess, statusCode, "")
				balancer.RecordRuntimeSuccess(channel.ID, usedKey.ID, item.ModelName, balancer.AttemptRuntimeMetrics{
					Duration:     span.Duration(),
					FirstToken:   firstTokenDurationSince(metrics.FirstToken, span.StartedAt()),
					OutputTokens: metrics.Stats.OutputToken,
					Stream:       stream,
				})

				// 熔断器：记录成功
				balancer.RecordSuccess(channel.ID, usedKey.ID, item.ModelName)
				// 会话保持：更新粘性记录
				if stickyEnabled {
					balancer.SetStickyWithSessionKey(apiKeyID, requestModel, iter.StickySessionKey(clientSessionKey), channel.ID, usedKey.ID)
				}

				metrics.Save(ctx, true, nil, append(allAttempts, iter.Attempts()...))
				return
			}

			// ====== 失败 ======
			recordStatusCode := attemptStatusCode(statusCode, fwdErr)
			// 同用户同内容重发（next-1130 第 2 件）：结构化上游政策拒绝抢在失败响应/换家
			// 之前落表；普通 4xx/5xx 与客户端中断都不写。
			policyReplay.noteDenial(fwdErr, recordStatusCode, channel.ID, requestModel, policyReplaySample(auditSampleFromBodyCache(bc)))
			op.ChannelKeyRecordUse(usedKey, recordStatusCode, usedAt, 0)
			span.End(model.AttemptFailed, recordStatusCode, auditErrorMessage(fwdErr))

			// 统一裁判：图片链不再自己拍「失败怎么处理」，改为走与主链 attempt 失败分支同一个
			// 入口（relay.go：judgeFailureEvidence）。两个证据位必须与主链同口径：
			//   - upstreamAnswered：上游回过 HTTP 响应（statusCode != 0），对齐 ra.upstreamResponded；
			//   - DownstreamCommitted = committed：**真内容**已经写给下游才算提交（见 imagesAttempt
			//     返回值 committed 的说明），既不是「上游回过字节」，也不算注入的 keepalive 注释。
			//     原口径 `written || c.Writer.Written()` 会把「只吐过心跳」当成已提交，于是
			//     upstream.first_token_timeout_uncommitted 在图片路径上永远不成立，
			//     「未提交首字超时 → 换候选」开关在图片端点失效（SWE-2 中危）。
			decision := judgeFailureEvidence(fwdErr, recordStatusCode, statusCode != 0, committed)

			// 熔断/健康分口径跟随裁判（同主链）：先看裁判的 CountFailure，再用既有渠道健康
			// 白名单收窄（客户端中断、确定性 4xx、半截流不过账），额外放行运维自定义规则。
			// 「慢≠坏」：首字超时判定 CountFailure=false，慢渠道不再被图片请求拉进熔断。
			//
			// 口径边界（别读成「与主链一字不差」）：这里只消费裁判的 CountFailure / ShouldRetry /
			// RuleID。applyErrorDecisionEffects 的强处置（EffectDisableKey 硬停 Key、
			// EffectDisableChannel 停渠道）与 channel.DisableCircuitBreaker 这个按渠道的豁免
			// 在图片链**没有**接上——今天仍是 base 的行为。要接属于产品取舍（一次图片错误
			// 就硬停渠道/Key 的影响面），不在这一包里顺手改。
			breakerCounted := decision.CountFailure && (shouldRecordBreakerFailure(recordStatusCode, fwdErr) || strings.HasPrefix(decision.RuleID, "custom."))
			if !channel.DisableCircuitBreaker && breakerCounted {
				retryAfter, _ := retryAfterFromError(fwdErr)
				balancer.RecordRuntimeFailure(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, span.Duration(), retryAfter)
			}
			// 熔断器：记录失败
			if !channel.DisableCircuitBreaker && breakerCounted {
				balancer.RecordFailureWithStatus(channel.ID, usedKey.ID, item.ModelName, recordStatusCode)
				applyCircuitErrorRules(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, fwdErr)
			}

			if isPassthroughIdentityError(fwdErr) {
				// D-IMG-P1-5：已交付的完整图照收，错误另记（与下面已提交分支同口径）。
				metrics.BillDeliveredOnFailure(item.ModelName, usage)
				metrics.Save(ctx, false, fwdErr, append(allAttempts, iter.Attempts()...))
				if !c.Writer.Written() {
					resp.Error(c, http.StatusBadGateway, "invalid upstream response")
				} else if stream {
					// 下游已经是 200 + text/event-stream（心跳或前导字节写过）：JSON 错误体
					// 塞不进状态行，客户端只会把它当坏帧。改写成带内安全错误帧。
					writeImagesStreamFailure(c, fwdErr)
				}
				return
			}
			// 已提交：真内容已经到客户端，换家会重复输出/重复计费 → 不换渠道。
			if committed {
				// D-IMG-P1-5：上游先交付过完整图再断流 → 按实际交付结算，错误另记。
				metrics.BillDeliveredOnFailure(item.ModelName, usage)
				metrics.Save(ctx, false, fwdErr, append(allAttempts, iter.Attempts()...))
				// 内容撒不回、也不能换家，但流必须有终态：否则客户端只能等到超时。
				// 与主链 writeCommittedStreamFailure 同一口径：固定安全文案、不带渠道/上游身份。
				// 非流式响应体已经写出字节时不能补 SSE 帧（那会把 JSON 体弄坏），所以只限 stream。
				if stream {
					writeImagesStreamFailure(c, fwdErr)
				}
				return
			}

			// 记下「未提交首字超时」这次失败：候选（含回退池）全跑完后要在当前渠道补一轮（见
			// 下方 firstTokenRetryPending 收尾）。其它失败不补——这里只把裁判的消费接上，
			// 不改图片链原有的一次性候选遍历口径。
			if decision.RuleID == errorjudge.RuleFirstTokenTimeoutUncommitted && decision.ShouldRetry() {
				firstTokenRetryItem = candidateItem
				firstTokenRetryPending = true
			} else {
				firstTokenRetryPending = false
			}

			lastErr = fmt.Errorf("channel %s failed: %w", channel.Name, fwdErr)
			// 重试方向由裁判定（开关开：首字超时未提交 → 继续跑候选；开关关：维持改动前的
			// fallback.ambiguous → 不重试）；429 保留既有的同渠道换 Key 口径。
			if !decision.ShouldRetry() && !shouldTryNextChannelKey(recordStatusCode) {
				break
			}
		}
	}

	// 所有通道都失败
	allAttempts = append(allAttempts, iter.Attempts()...)
	if shouldReturnToOriginalGroup(routeResult, triedReturnGroup) {
		triedReturnGroup = true
		fallbackGroup, err := op.GroupGetEnabledMap(requestModel, ctx)
		if err != nil {
			lastErr = err
		} else {
			fallbackGroup = enrichGroupForSmartRouting(ctx, fallbackGroup, stream)
			stickyEnabled = routeStickyEnabled(fallbackGroup.Mode, clientSession.Source)
			fallbackIter := balancer.NewIteratorWithSession(fallbackGroup, apiKeyID, requestModel, clientSessionKey, stickyEnabled)
			fallbackIter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
			metrics.debug.route("fallback", fallbackGroup, fallbackIter, stickyEnabled)
			if fallbackIter.Len() > 0 {
				group = fallbackGroup
				iter = fallbackIter
				goto runIterator
			}
		}
	}

	// 未提交的首字超时 + 候选（含回退池）已跑完：按主链口径在当前渠道再试一次（只补一轮）。
	// 主链的「同渠道重试」由自动救援循环承担（每轮重打候选，单渠道也能连续救）；图片链没有
	// 救援循环，所以这里补一轮：不改 300s 救援窗口、不改四条救援规则、不加无限重试。
	// 不能拿 c.Writer.Written() 当闸门：注入过 keepalive 心跳也算写过字节，而「只吐过心跳」
	// 恰恰就是未提交的那半边（SSE 注释行客户端直接忽略，在同一响应里继续写内容不会重复输出）。
	// 位置在 allAttempts 汇聚之后：不然本轮 attempt 记录会从日志/指标里丢掉。
	if firstTokenRetryPending && !firstTokenRetried && ctx.Err() == nil {
		firstTokenRetried = true
		firstTokenRetryPending = false
		sameChannelGroup := group
		sameChannelGroup.Items = []model.GroupItem{firstTokenRetryItem}
		iter = balancer.NewIteratorWithSession(sameChannelGroup, apiKeyID, requestModel, clientSessionKey, false)
		iter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
		metrics.debug.route("first-token-retry", sameChannelGroup, iter, false)
		goto runIterator
	}

	// 渠道级硬限流闸门：一整轮候选跑完仍全被拒、且本请求还没排过队时，先排队——预算取
	// 候选渠道里最大的 QueueTimeoutMs（ChannelGateQueueBudget，QueueSize=0 则不排），每
	// 25ms 探一遍被跳过的渠道是否有任一空位；有就重跑一轮候选（只重跑一次）。等不到或
	// 客户端断开，走下面的 429 终态（与 relay.go Handler 的 channel_rate_limited 同口径）。
	if !gateRequeued && lastErr == nil && gateSkippedCount > 0 && !c.Writer.Written() {
		gateRequeued = true
		if balancer.ChannelGateWaitAnyOpen(ctx, gateSkippedChannels, balancer.ChannelGateQueueBudget(gateSkippedChannels), func() bool { return ctx.Err() != nil }) {
			iter = balancer.NewIteratorWithSession(group, apiKeyID, requestModel, clientSessionKey, stickyEnabled)
			iter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
			metrics.debug.route("gate-requeue", group, iter, stickyEnabled)
			goto runIterator
		}
	}

	finalErr := lastErr
	// 整轮候选全被闸门拒（一次真实发送都没有）：终态同 relay.go——429 channel_rate_limited，
	// 而不是 routeSelectionErrorFromAttempts 的「没渠道」503。
	gateExhausted := lastErr == nil && gateSkippedCount > 0 && !c.Writer.Written()
	if finalErr == nil {
		if gateExhausted {
			finalErr = fmt.Errorf("channel gate: all candidates busy (%s), no upstream attempt was sent", gateSkipReason)
		} else {
			finalErr = routeSelectionErrorFromAttempts(allAttempts)
		}
	}
	metrics.Save(ctx, false, finalErr, allAttempts)
	// SSE 已经开给客户端（只写过心跳/协议外壳，真内容一行都没发）：终态不能再写 JSON。
	//
	// 报告 M2：这一层已经写出 200 + text/event-stream，resp.ErrorWithCode 的 JSON 错误体
	// 既改不了状态行，也不在 SSE 事件里 —— 客户端看到的是“流凭空断了”。改成写一帧
	// 带内安全错误（同样不带渠道/上游身份）。未开流时下面照旧回 HTTP 错误（状态码语义不变）。
	if stream && c.Writer.Written() {
		writeImagesStreamFailure(c, finalErr)
		return
	}
	status, code, message := relayErrorResponse(finalErr, attemptSecrets...)
	if gateExhausted {
		// 头部未提交时才写得出节奏提示；Retry-After 口径与 relay.go 相同（固定 1s）。
		status, code, message = http.StatusTooManyRequests, channelRateLimitedCode, channelRateLimitedMessage
		c.Header("Retry-After", strconv.Itoa(channelRateLimitedRetryAfterSeconds))
	}
	resp.ErrorWithCode(c, status, code, message)
}
