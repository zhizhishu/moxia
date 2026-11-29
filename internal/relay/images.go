package relay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/helper"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/price"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/relay/bodycache"
	"github.com/zhizhishu/octopus/internal/relay/errorjudge"
	"github.com/zhizhishu/octopus/internal/requestsource"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"github.com/zhizhishu/octopus/internal/utils/safe"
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

	// 风控审查（next-1129b）：OpenAI Images 是主链之外的独立转发入口，全局/指定渠道
	// 范围必须同样覆盖。设置读一次当本请求快照；真正的判定在每个候选渠道的发包前。
	auditPlan := loadRequestAuditPlan(ctx, apiKeyID)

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
		attemptSecrets     []string // 实际用过渠道的 key/base URL 原文，供回下游报错精确打码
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
		firstTokenRetried     bool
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
			if iter.SkipCircuitBreak(channel.ID, usedKey.ID, channel.Name) {
				continue
			}

			// 同用户同内容重发（next-1130 第 2 件）：这份内容还在上游政策拒绝的拦截期内，
			// 本地直接收尾（不占闸门、不发业务字节、不问决策模型）。
			if policyReplay.blockPolicyReplayPlain(c) {
				return
			}

			// 风控审查在发包前执行；范围外不读正文，multipart 随原边界结构化提取。
			if auditPlan.blocksChannel(ctx, channel.ID, auditSampleFromBodyCache(bc, boundary)) {
				writeRequestAuditBlockedPlain(c)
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
				if isMultipart {
					metrics.ImageCount = multipartImageCount(bc, boundary)
				} else {
					metrics.ImageCount = imageRequestCount(jsonPayload)
				}
				// ====== 成功 ======
				metrics.ActualModel = item.ModelName
				if usage != nil {
					metrics.SetUsageFromImages(item.ModelName, *usage)
				}
				// 计费口径与异步生图同一份（见 images_billing.go）：配了按张价就按张收。
				metrics.ApplyImagePricing(item.ModelName, func() int {
					if isMultipart {
						return multipartImageCount(bc, boundary)
					}
					return imageRequestCount(jsonPayload)
				})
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
					balancer.SetStickyWithSessionKey(apiKeyID, requestModel, clientSessionKey, channel.ID, usedKey.ID)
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
			if breakerCounted {
				retryAfter, _ := retryAfterFromError(fwdErr)
				balancer.RecordRuntimeFailure(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, span.Duration(), retryAfter)
			}
			// 熔断器：记录失败
			if breakerCounted {
				balancer.RecordFailureWithStatus(channel.ID, usedKey.ID, item.ModelName, recordStatusCode)
				applyCircuitErrorRules(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, fwdErr)
			}

			if isPassthroughIdentityError(fwdErr) {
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

type imagesUsage struct {
	InputTokens              int                        `json:"input_tokens"`
	OutputTokens             int                        `json:"output_tokens"`
	PromptTokens             int                        `json:"prompt_tokens"`
	CompletionTokens         int                        `json:"completion_tokens"`
	TotalTokens              int                        `json:"total_tokens"`
	PromptTokensDetails      *imagesPromptTokensDetails `json:"prompt_tokens_details,omitempty"`
	CacheCreationInputTokens int                        `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int                        `json:"cache_read_input_tokens,omitempty"`
	InputTokensDetails       *imagesInputTokensDetails  `json:"input_tokens_details,omitempty"`
	OutputTokensDetails      *imagesOutputTokensDetails `json:"output_tokens_details,omitempty"`
	CacheDetails             *imagesGenericCacheDetails `json:"cache_details,omitempty"`
}

type imagesPromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type imagesInputTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type imagesOutputTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

type imagesGenericCacheDetails struct {
	ReadTokens  int `json:"read_tokens"`
	WriteTokens int `json:"write_tokens"`
}

func (u imagesUsage) InputTokenCount() int {
	if u.InputTokens > 0 {
		return u.InputTokens
	}
	return u.PromptTokens
}

func (u imagesUsage) OutputTokenCount() int {
	if u.OutputTokens > 0 {
		return u.OutputTokens
	}
	return u.CompletionTokens
}

func (u imagesUsage) CacheReadTokenCount() int {
	if u.CacheReadInputTokens > 0 {
		return u.CacheReadInputTokens
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens > 0 {
		return u.InputTokensDetails.CachedTokens
	}
	if u.CacheDetails != nil && u.CacheDetails.ReadTokens > 0 {
		return u.CacheDetails.ReadTokens
	}
	return 0
}

func (u imagesUsage) CacheWriteTokenCount() int {
	if u.CacheCreationInputTokens > 0 {
		return u.CacheCreationInputTokens
	}
	if u.CacheDetails != nil && u.CacheDetails.WriteTokens > 0 {
		return u.CacheDetails.WriteTokens
	}
	return 0
}

func (u imagesUsage) HasSeparateCacheInputTokens() bool {
	return u.CacheReadInputTokens > 0 || u.CacheCreationInputTokens > 0
}

func (u imagesUsage) CacheInputTokenCount() int {
	input := u.InputTokenCount()
	cacheTokens := u.CacheReadTokenCount() + u.CacheWriteTokenCount()
	if u.HasSeparateCacheInputTokens() {
		return input + cacheTokens
	}
	if input < cacheTokens {
		return cacheTokens
	}
	return input
}

type imagesRelayMetrics struct {
	quota *relayUserQuota
	passthroughIdentityEvidence
	APIKeyID         int
	UserID           int
	RequestIP        string
	RequestUserAgent string
	RequestModel     string
	RequestEndpoint  string
	RequestPath      string
	RequestSource    *string
	ImageCount       int
	ActualModel      string
	StartTime        time.Time
	FirstToken       time.Time

	Stats model.StatsMetrics

	RequestContent  string
	ResponseContent string
	AccessPlan      *model.AccessPlan
	AccessRouteRule *model.AccessRouteRule
	AccessRouteUsed bool
	BillingSnapshot model.AccessPlanBillingSnapshot
	SessionKey      string
	SessionSource   string
	UsageSeen       bool

	// 真实出站请求体快照（与聊天主路径同一开关、同一套规则，见 upstream_body_log.go）。
	upstreamBodyLog

	// 调试详情记录器：只在「日志模式 = 调试」时非 nil（见 debug_capture.go）。
	debug *debugRecorder
}

// enableDebugCapture 调试模式打开时挂上记录器，并返回带记录器的 ctx
// （发送函数从 req 的 ctx 取）。关着时原样返回 ctx。
func (m *imagesRelayMetrics) enableDebugCapture(ctx context.Context, inbound http.Header) context.Context {
	if m == nil {
		return ctx
	}
	m.debug = newDebugRecorder(m.StartTime, inbound)
	return withDebugRecorder(ctx, m.debug)
}

// bodyLog 返回出站 body 快照的存放处；m 为 nil 时返回 nil（采集函数据此直接跳过）。
func (m *imagesRelayMetrics) bodyLog() *upstreamBodyLog {
	if m == nil {
		return nil
	}
	return &m.upstreamBodyLog
}

func newImagesRelayMetrics(apiKeyID int, userID int, requestIP string, requestModel string, requestEndpoint string, requestPath string) *imagesRelayMetrics {
	return &imagesRelayMetrics{
		APIKeyID:        apiKeyID,
		UserID:          userID,
		RequestIP:       requestIP,
		RequestModel:    requestModel,
		RequestEndpoint: cleanRelayEndpointName(requestEndpoint),
		RequestPath:     strings.TrimSpace(requestPath),
		StartTime:       time.Now(),
	}
}

func imageEndpointName(endpoint string) string {
	name := strings.Trim(strings.TrimSpace(endpoint), "/")
	if strings.HasPrefix(name, "images/") {
		name = strings.TrimPrefix(name, "images/")
	}
	if name == "" {
		return "images"
	}
	return "images_" + strings.ReplaceAll(name, "/", "_")
}

func (m *imagesRelayMetrics) SetFirstTokenTime(t time.Time) {
	if m.FirstToken.IsZero() {
		m.FirstToken = t
	}
}

func (m *imagesRelayMetrics) SetAccessPlan(plan *model.AccessPlan, rule *model.AccessRouteRule, routeUsed bool) {
	m.AccessPlan = plan
	m.AccessRouteRule = rule
	m.AccessRouteUsed = routeUsed
}

func (m *imagesRelayMetrics) SetClientSession(info clientSessionInfo) {
	m.SessionKey = info.Key
	m.SessionSource = info.Source
}

func (m *imagesRelayMetrics) SetUsageFromImages(actualModel string, u imagesUsage) {
	m.ActualModel = actualModel
	m.UsageSeen = true
	m.Stats.InputToken = int64(u.InputTokenCount())
	m.Stats.OutputToken = int64(u.OutputTokenCount())
	m.Stats.CacheHitToken = int64(u.CacheReadTokenCount())
	m.Stats.CacheWriteToken = int64(u.CacheWriteTokenCount())
	m.Stats.CacheInputToken = int64(u.CacheInputTokenCount())

	m.BillingSnapshot = m.buildBillingSnapshot(actualModel, &u)
	m.Stats.InputCost = m.BillingSnapshot.FinalInputCost + m.BillingSnapshot.FinalCacheReadCost + m.BillingSnapshot.FinalCacheWriteCost
	m.Stats.OutputCost = m.BillingSnapshot.FinalOutputCost
}

func (m *imagesRelayMetrics) currentBillingSnapshot(actualModel string) model.AccessPlanBillingSnapshot {
	if m.BillingSnapshot.BillingModelName != "" || m.BillingSnapshot.AccessPlanID != 0 {
		return m.BillingSnapshot
	}
	return m.buildBillingSnapshot(actualModel, nil)
}

func (m *imagesRelayMetrics) buildBillingSnapshot(actualModel string, usage *imagesUsage) model.AccessPlanBillingSnapshot {
	upstreamModel := strings.TrimSpace(actualModel)
	if upstreamModel == "" {
		upstreamModel = m.RequestModel
	}

	snapshot := model.AccessPlanBillingSnapshot{
		DefaultMultiplier: 1,
		ModelMultiplier:   1,
		FinalMultiplier:   1,
	}

	billingSource := model.AccessBillingModelSourceRequest
	if m.AccessPlan != nil {
		snapshot.AccessPlanID = m.AccessPlan.ID
		snapshot.AccessPlanSlug = m.AccessPlan.Slug
		snapshot.AccessPlanName = m.AccessPlan.DisplayName
		if m.AccessPlan.RouteProfile != nil {
			snapshot.RouteProfileID = m.AccessPlan.RouteProfile.ID
			snapshot.RouteProfileName = m.AccessPlan.RouteProfile.Name
		}
		if m.AccessPlan.BillingProfile != nil {
			snapshot.BillingProfileID = m.AccessPlan.BillingProfile.ID
			snapshot.BillingProfileName = m.AccessPlan.BillingProfile.Name
			snapshot.DefaultMultiplier = positiveMultiplier(m.AccessPlan.BillingProfile.DefaultMultiplier)
		}
	}
	if m.AccessRouteRule != nil && m.AccessRouteRule.BillingModelSource != "" {
		billingSource = m.AccessRouteRule.BillingModelSource
	}

	switch billingSource {
	case model.AccessBillingModelSourceRequest:
		snapshot.BillingModelName = m.RequestModel
	case model.AccessBillingModelSourceOverride:
		if m.AccessRouteRule != nil && strings.TrimSpace(m.AccessRouteRule.BillingModelOverride) != "" {
			snapshot.BillingModelName = strings.TrimSpace(m.AccessRouteRule.BillingModelOverride)
		} else {
			snapshot.BillingModelName = upstreamModel
		}
	default:
		snapshot.BillingModelName = upstreamModel
	}
	if snapshot.BillingModelName == "" {
		snapshot.BillingModelName = m.RequestModel
	}
	snapshot.BillingModelSource = billingSource

	if m.AccessPlan != nil && m.AccessPlan.BillingProfile != nil {
		snapshot.ModelMultiplier = billingModelMultiplier(m.AccessPlan.BillingProfile.ModelRules, snapshot.BillingModelName)
	}
	snapshot.FinalMultiplier = snapshot.DefaultMultiplier * snapshot.ModelMultiplier

	modelPrice := price.GetLLMPrice(snapshot.BillingModelName)
	if modelPrice == nil {
		return snapshot
	}
	snapshot.BaseInputPrice = modelPrice.Input
	snapshot.BaseOutputPrice = modelPrice.Output
	snapshot.BaseCacheReadPrice = modelPrice.CacheRead
	snapshot.BaseCacheWritePrice = modelPrice.CacheWrite
	if usage == nil {
		return snapshot
	}
	applyImagesUsageCost(&snapshot, usage)
	return snapshot
}

// applyImagesUsageCost 按快照里的 token 单价与倍率算出这次用量的费用，写回快照。
// 同步路径（现查价）与异步任务结算（提交时冻结的价）共用这一份算法。
func applyImagesUsageCost(snapshot *model.AccessPlanBillingSnapshot, usage *imagesUsage) {
	inputTokens := usage.InputTokenCount()
	cacheReadTokens := usage.CacheReadTokenCount()
	cacheWriteTokens := usage.CacheWriteTokenCount()
	if !usage.HasSeparateCacheInputTokens() {
		if inputTokens < cacheReadTokens+cacheWriteTokens {
			inputTokens = cacheReadTokens + cacheWriteTokens
		}
		inputTokens -= cacheReadTokens
		if inputTokens < 0 {
			inputTokens = 0
		}
	}
	snapshot.FinalInputCost = float64(inputTokens) * snapshot.BaseInputPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalOutputCost = float64(usage.OutputTokenCount()) * snapshot.BaseOutputPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalCacheReadCost = float64(cacheReadTokens) * snapshot.BaseCacheReadPrice * snapshot.FinalMultiplier * 1e-6
	snapshot.FinalCacheWriteCost = float64(cacheWriteTokens) * snapshot.BaseCacheWritePrice * snapshot.FinalMultiplier * 1e-6
}

func (m *imagesRelayMetrics) Save(ctx context.Context, success bool, err error, attempts []model.ChannelAttempt) {
	// 请求次数限制（用户×方案）的成功位在这里结算（M1，next-1130）：图片链（含 M2 的流式
	// 终态）的成/败已经由本函数的 success 定下来，流头已写 200 也不等于成功。
	middleware.RequestLimitSettleTerminal(ctx, success)
	duration := time.Since(m.StartTime)
	persistCtx, cancel := metricsPersistContext()
	defer cancel()

	globalStats := model.StatsMetrics{
		WaitTime:        duration.Milliseconds(),
		InputToken:      m.Stats.InputToken,
		OutputToken:     m.Stats.OutputToken,
		InputCost:       m.Stats.InputCost,
		OutputCost:      m.Stats.OutputCost,
		CacheHitToken:   m.Stats.CacheHitToken,
		CacheWriteToken: m.Stats.CacheWriteToken,
		CacheInputToken: m.Stats.CacheInputToken,
	}
	if success {
		globalStats.RequestSuccess = 1
	} else if !isClientAbortError(err) {
		globalStats.RequestFailed = 1
	}

	channelID, channelName := finalChannel(attempts)
	op.StatsTotalUpdate(globalStats)
	op.StatsHourlyUpdate(globalStats)
	op.StatsDailyUpdate(persistCtx, globalStats)
	op.StatsAPIKeyUpdate(m.APIKeyID, globalStats)
	saveChannelStats(channelID, globalStats, attempts)
	if err := op.UserRecordRelayIP(m.UserID, m.RequestIP, m.StartTime.Unix(), persistCtx); err != nil {
		log.Warnf("failed to record user relay ip: %v", err)
	}
	op.APIKeyRecordUse(m.APIKeyID, m.RequestIP, m.StartTime.Unix())
	quotaCost := 0.0
	if success {
		quotaCost = globalStats.InputCost + globalStats.OutputCost
	}
	if !m.quota.finish(persistCtx, quotaCost, success) && success {
		if err := op.UserRecordUsage(m.UserID, globalStats.InputCost+globalStats.OutputCost, persistCtx); err != nil {
			log.Warnf("failed to record user usage: %v", err)
		}
	}

	errorStatus, errorCode, errorStrategy, _ := relayErrorDetails(err)
	log.Infof("images relay complete: model=%s, channel=%d(%s), success=%t, duration=%dms, input_token=%d, output_token=%d, cache_hit_token=%d, cache_rate=%.2f%%, input_cost=%f, output_cost=%f, total_cost=%f, attempts=%d, error_status=%d, error_code=%s, error_strategy=%s",
		m.RequestModel, channelID, channelName, success, duration.Milliseconds(),
		m.Stats.InputToken, m.Stats.OutputToken, m.Stats.CacheHitToken, cacheHitRate(m.Stats.CacheHitToken, m.Stats.CacheInputToken)*100,
		m.Stats.InputCost, m.Stats.OutputCost, m.Stats.InputCost+m.Stats.OutputCost,
		len(attempts), errorStatus, errorCode, errorStrategy)

	m.saveLog(persistCtx, err, duration, attempts, channelID, channelName)
}

func (m *imagesRelayMetrics) saveLog(ctx context.Context, err error, duration time.Duration, attempts []model.ChannelAttempt, channelID int, channelName string) {
	actualModel := m.ActualModel
	if actualModel == "" {
		actualModel = m.RequestModel
	}
	billingSnapshot := m.currentBillingSnapshot(actualModel)

	relayLog := model.RelayLog{
		UpstreamResponseModel:     m.passthroughIdentityEvidence.Model,
		UpstreamSystemFingerprint: m.passthroughIdentityEvidence.Fingerprint,
		UserID:                    m.UserID,
		APIKeyID:                  m.APIKeyID,
		RequestIP:                 m.RequestIP,
		RequestUserAgent:          truncateUserAgentForLog(m.RequestUserAgent),
		Time:                      m.StartTime.Unix(),
		RequestEndpoint:           m.RequestEndpoint,
		RequestPath:               m.RequestPath,
		RequestSource:             m.RequestSource,
		ImageCount:                m.ImageCount,
		RequestModelName:          m.RequestModel,
		ChannelName:               channelName,
		ChannelId:                 channelID,
		ActualModelName:           actualModel,
		UseTime:                   int(duration.Milliseconds()),
		Attempts:                  attempts,
		TotalAttempts:             len(attempts),
		SessionKey:                m.SessionKey,
		SessionSource:             m.SessionSource,
		RouteStickyHit:            routeStickyHit(attempts),
		RequestContent:            m.RequestContent,
		ResponseContent:           m.ResponseContent,
	}
	m.upstreamBodyLog.applyTo(&relayLog)
	relayLog.DebugInfo = m.debug.build(duration, m.FirstToken)
	applyBillingSnapshotToRelayLog(&relayLog, billingSnapshot)

	if apiKey, getErr := op.APIKeyGet(m.APIKeyID, ctx); getErr == nil {
		relayLog.RequestAPIKeyName = apiKey.Name
	}
	if user, getErr := op.UserGet(m.UserID); getErr == nil {
		relayLog.UserName = user.Username
	}

	// 首字时间
	if !m.FirstToken.IsZero() {
		relayLog.Ftut = int(m.FirstToken.Sub(m.StartTime).Milliseconds())
	}

	// Usage
	relayLog.UsageSource, relayLog.UsageMissingReason = usageAuditFromStats(m.Stats, m.UsageSeen, err, false)
	if m.Stats.InputToken > 0 || m.Stats.OutputToken > 0 {
		relayLog.InputTokens = int(m.Stats.InputToken)
		relayLog.OutputTokens = int(m.Stats.OutputToken)
		relayLog.CacheHitTokens = int(m.Stats.CacheHitToken)
		relayLog.CacheWriteTokens = int(m.Stats.CacheWriteToken)
		relayLog.CacheInputTokens = int(m.Stats.CacheInputToken)
		relayLog.CacheHitRate = cacheHitRate(m.Stats.CacheHitToken, m.Stats.CacheInputToken)
		relayLog.Cost = m.Stats.InputCost + m.Stats.OutputCost
	}

	if err != nil {
		relayLog.Error = errSafeMessage(err)
		if status, code, strategy, ok := relayErrorDetails(err); ok {
			relayLog.ErrorStatus = status
			relayLog.ErrorCode = code
			relayLog.ErrorStrategy = strategy
		}
	}

	if logErr := op.RelayLogAdd(ctx, relayLog); logErr != nil {
		log.Warnf("failed to save relay log: %v", logErr)
	}
}

func buildImagesRequestContentForLog(isMultipart bool, bc *bodycache.BodyCache, jsonPayload map[string]any) string {
	return buildImagesRequestContentForLogWith(isMultipart, bc, jsonPayload, nil)
}

// buildImagesRequestContentForLogWith 先在 JSON 副本上剥内联图片（capture 非空时
// 换成带 id 的占位符），再截到 8KB：先截断会把 base64 从中间切开，8KB 全是乱码，
// 后面的参数一个也看不到。
func buildImagesRequestContentForLogWith(isMultipart bool, bc *bodycache.BodyCache, jsonPayload map[string]any, capture *imageCapture) string {
	if isMultipart {
		// multipart 可能包含图片文件，避免落库
		return fmt.Sprintf(`{"content_type":"multipart/form-data","size_bytes":%d,"note":"multipart request content omitted for storage"}`, bc.Size())
	}
	if jsonPayload == nil {
		return ""
	}
	b, err := json.Marshal(jsonPayload)
	if err != nil {
		return ""
	}
	return truncateString(stripInlineBinaryWith(string(b), capture), 8*1024)
}

func buildImagesResponseContentForLog(stream bool, upstreamCT string, usage *imagesUsage) string {
	if usage == nil {
		return ""
	}
	// 不记录 b64_json，仅记录 usage
	type respForLog struct {
		Stream      bool         `json:"stream"`
		ContentType string       `json:"content_type,omitempty"`
		Usage       *imagesUsage `json:"usage,omitempty"`
		Note        string       `json:"note,omitempty"`
	}
	obj := respForLog{
		Stream:      stream,
		ContentType: upstreamCT,
		Usage:       usage,
		Note:        "image data omitted for storage",
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return ""
	}
	return string(b)
}

func truncateString(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	return s[:max] + "...(truncated)"
}

func parseJSONModelAndStream(bc *bodycache.BodyCache) (payload map[string]any, modelName string, stream bool, err error) {
	r, err := bc.NewReader()
	if err != nil {
		return nil, "", false, err
	}
	defer r.Close()

	body, err := io.ReadAll(r)
	if err != nil {
		return nil, "", false, err
	}
	return parseJSONModelAndStreamBytes(body)
}

// parseJSONModelAndStreamBytes 是 parseJSONModelAndStream 的按字节版本。
//
// 拆出来只为让异步图片任务（relay/images_async.go）能用**同一套**解析规则校验
// 它已经读进内存的 body：异步路径把 body 整段存进 image_tasks.request_body，
// 没有 bodycache 可用。两份实现会漂——所以这里只留一份，另一份只是取字节的外壳。
func parseJSONModelAndStreamBytes(body []byte) (payload map[string]any, modelName string, stream bool, err error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, "", false, errors.New("empty body")
	}

	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, "", false, errors.New("invalid json")
	}

	rawModel, ok := m["model"]
	if !ok {
		return nil, "", false, errors.New("model is required")
	}
	modelStr, ok := rawModel.(string)
	if !ok || strings.TrimSpace(modelStr) == "" {
		return nil, "", false, errors.New("model is required")
	}

	stream = false
	if v, ok := m["stream"]; ok {
		switch vv := v.(type) {
		case bool:
			stream = vv
		case string:
			stream = strings.EqualFold(strings.TrimSpace(vv), "true")
		case float64:
			stream = vv != 0
		}
	}

	return m, strings.TrimSpace(modelStr), stream, nil
}

func parseMultipartModelAndStream(bc *bodycache.BodyCache, boundary string) (modelName string, stream bool, err error) {
	r, err := bc.NewReader()
	if err != nil {
		return "", false, err
	}
	defer r.Close()

	mr := multipart.NewReader(r, boundary)

	stream = false
	for {
		part, err := mr.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", false, err
		}

		name := part.FormName()
		if name == "" {
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
			continue
		}

		switch name {
		case "model":
			b, _ := io.ReadAll(io.LimitReader(part, 1024))
			modelName = strings.TrimSpace(string(b))
		case "stream":
			b, _ := io.ReadAll(io.LimitReader(part, 16))
			stream = strings.EqualFold(strings.TrimSpace(string(b)), "true")
		default:
			_, _ = io.Copy(io.Discard, part)
		}
		_ = part.Close()
	}

	if strings.TrimSpace(modelName) == "" {
		return "", false, errors.New("model is required")
	}
	return modelName, stream, nil
}

// imagesAttempt 转发一次图片请求。
//
// 返回值里的 committed 是 **committed 分界**（next-1129b 第 2 件）：这次尝试是否已经把
// 上游的**真内容**写给下游，也就是统一裁判 errorjudge.Evidence.DownstreamCommitted 的
// 唯一来源。口径与主链 relayAttempt.wroteMeaningfulDownstream 一致：
//   - 流式（proxySSE）：第一行上游 SSE 真的落到 c.Writer 才算；注入的 keepalive 注释
//     (":\n\n") 不算内容（下游 writer 已经写不动等于客户端走了，也不重试）；
//   - 非流式（proxyNonStream）：响应体真的写出去字节才算（这条路径没有心跳）。
//
// 上游回过响应、回过字节都不等于提交：上游可能吐了响应头就沉默（首字超时），那正是
// 「可换候选」的窗口。改动前这里直接返回 c.Writer.Written()，把心跳当成熟成提交，
// 于是图片路径永远换不成候选。
//
// gateTicket 是调用方（images.go 选路循环 / images_test_entry.go 逐 key 测试）为本次
// 尝试占到的渠道闸门票：票由调用方持有并在收尾 Release（并发位），本函数只在本地请求
// 构造成功、紧贴真实 Do 之前封口（Seal==字节出门，此后 RPM/TPM 不退）。所以 base_url/
// marshal/请求构造/HTTP client 任一失败都是零字节出门的未封口票，Release 按 seq 退还预占。
func imagesAttempt(
	ctx context.Context,
	endpoint string,
	c *gin.Context,
	bc *bodycache.BodyCache,
	isMultipart bool,
	boundary string,
	jsonPayload map[string]any,
	stream bool,
	channel *model.Channel,
	channelKey string,
	firstTokenTimeOutSec int,
	metrics *imagesRelayMetrics,
	actualModel string,
	gateTicket *balancer.GateAdmission,
) (statusCode int, committed bool, usage *imagesUsage, upstreamCT string, err error) {
	if metrics != nil {
		bindPassthroughIdentity(c, metrics.RequestModel, &metrics.passthroughIdentityEvidence)
	}
	// 构建 URL。Images 是 OpenAI-compatible API，规范化 base URL 时会清理
	// /v1 后缀；这里必须重新补 canonical /v1/images/*，否则规范化后的
	// https://api.openai.com 会被误打到 /images/*。
	// 渠道的 openai_images_path 非空时，用它替换 "/v1/images" 这段前缀（操作段
	// /generations|/edits|/variations 仍保留）；空 = 与改动前逐字节相同。
	targetURL, err := openAIUpstreamURL(channel, channel.GetOpenAIImagesPath(endpoint))
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to build upstream image url: %w", err)
	}
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to parse upstream image url: %w", err)
	}

	var bodyReader io.Reader
	var contentType string
	var outBoundary string

	if isMultipart {
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		contentType = mw.FormDataContentType()
		outBoundary = mw.Boundary()
		bodyReader = pr

		safe.SafeGo("images-multipart-writer", func() {
			src, err := bc.NewReader()
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			defer src.Close()

			if err := copyMultipartReplaceModel(src, boundary, mw, actualModel); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			// 先关闭 multipart.Writer 写入结束 boundary，再关闭 pipe writer
			if err := mw.Close(); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			_ = pw.Close()
		})
	} else {
		// JSON：仅改写 model 字段，其余保持不变
		// 注意：每次尝试都重新 marshal 生成 body，确保可重试重建
		if jsonPayload == nil {
			return 0, false, nil, "", errors.New("nil json payload")
		}
		if isGrokImagesModel(actualModel) {
			// Grok image generation has no streaming variant; the normalized
			// payload drops "stream", so the local stream flag must follow suit.
			// Otherwise stream=true would route into proxySSE while the upstream
			// replies with application/json, failing with a non-SSE content-type
			// error instead of returning the image via proxyNonStream.
			jsonPayload = normalizeGrokImagesPayload(jsonPayload)
			stream = false
		}
		if isAgnesImagesModel(actualModel) {
			// Agnes is an OpenAI /v1/images/generations variant that expects
			// response_format/image nested inside extra_body. Reshape a standard
			// inbound payload in place; other fields (size/ratio/n/…) are left as
			// the caller sent them. Streaming is untouched.
			normalizeAgnesImagesPayload(jsonPayload)
		}
		jsonPayload["model"] = actualModel
		b, err := json.Marshal(jsonPayload)
		if err != nil {
			return 0, false, nil, "", fmt.Errorf("failed to marshal json: %w", err)
		}
		bodyReader = bytes.NewReader(b)
		contentType = "application/json"
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "", bodyReader)
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to create request: %w", err)
	}
	req.URL = parsedURL
	req.Method = http.MethodPost

	// 真实出站请求体快照（开关关闭时不读 body，零影响）。JSON 按发出去的字节原样记，
	// 内联图片照图片另存规则换成带 id 的占位符；multipart（edits / variations 上传图）
	// 只记摘要，图片存文件、其它二进制只留短占位符。
	if isMultipart {
		captureOutboundMultipartBody(metrics.bodyLog(), bc, boundary, outBoundary, actualModel)
	} else if err := captureOutboundJSONBody(req, metrics.bodyLog()); err != nil {
		return 0, false, nil, "", err
	}

	// Header 透传：复制下游 header，过滤 hop-by-hop 与鉴权相关
	copyHeadersToUpstream(req, c, channel, channelKey, contentType, stream)

	// 发送请求
	httpClient, err := helper.ChannelHttpClient(channel)
	if err != nil {
		return 0, false, nil, "", err
	}

	// 字节出门口：URL/body/头与 HTTP client 都已构造成功，下面只会走到真实 Do。
	// 在此封口后 RPM/TPM 名额不再退还（feat/rpm-tpm 口径：上游 4xx/5xx/超时都算一次）；
	// 上面（含 ChannelHttpClient）任一失败时票仍未封口，调用方的 Release 会退还预占。
	// 响应体由下面的 defer respUp.Body.Close() 关闭，并发位在本次尝试返回（流已读完）后归还。
	sealGateAdmissionBeforeSend(gateTicket, req)
	debugCall := debugBegin(req)
	respUp, err := httpClient.Do(req)
	debugCall.end(req, respUp, err)
	if err != nil {
		return 0, false, nil, "", fmt.Errorf("failed to send request: %w", err)
	}
	defer respUp.Body.Close()

	upstreamCT = respUp.Header.Get("Content-Type")

	// stream=true：逐行解析 event/data/空行边界透传
	if stream {
		if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
			b, _ := io.ReadAll(io.LimitReader(respUp.Body, upstreamErrorBodyLimit))
			debugCall.errorBody(b)
			upErr := newUpstreamError(respUp.StatusCode, b)
			log.Warnf("images upstream returned non-2xx: status=%d, code=%s, strategy=%s", upErr.StatusCode(), upErr.ErrorCode(), upErr.Strategy())
			return respUp.StatusCode, false, nil, upstreamCT, upErr
		}
		commit := &imagesStreamCommit{metrics: metrics}
		// 带上本次尝试实际用到的敏感原文：上游错误事件回下游前要按这两项做精确替换。
		u, _, err := proxySSE(ctx, c, respUp, firstTokenTimeOutSec, commit, false, attemptSecretValues(channel, channelKey)...)
		return respUp.StatusCode, commit.committed, u, upstreamCT, err
	}

	// 非流式：2xx 透传，否则读取限长错误体用于错误信息与重试判定
	if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(respUp.Body, upstreamErrorBodyLimit))
		debugCall.errorBody(b)
		upErr := newUpstreamError(respUp.StatusCode, b)
		log.Warnf("images upstream returned non-2xx: status=%d, code=%s, strategy=%s", upErr.StatusCode(), upErr.ErrorCode(), upErr.Strategy())
		return respUp.StatusCode, false, nil, upstreamCT, upErr
	}

	u, w, err := proxyNonStream(c, respUp)
	// 非流式没有心跳：响应体真的写出字节（w = c.Writer.Written()）就是提交。
	return respUp.StatusCode, w, u, upstreamCT, err
}

func copyHeadersToUpstream(req *http.Request, c *gin.Context, channel *model.Channel, channelKey string, contentType string, stream bool) {
	cliShapedCaller := clientIsCLIShaped(c.Request)
	for k, values := range c.Request.Header {
		if !shouldForwardClientHeaderForCaller(k, cliShapedCaller) {
			continue
		}
		for _, v := range values {
			req.Header.Add(k, v)
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+channelKey)

	if len(channel.CustomHeader) > 0 {
		for _, h := range channel.CustomHeader {
			req.Header.Set(h.HeaderKey, h.HeaderValue)
		}
	}
	// The raw/image/video paths have no applyHeaderDefaults, so without this they
	// went out with Go's default http-client UA (a "this is a Go relay" tell).
	// Apply the same unified non-CLI UA the main relay path uses. IfMissing: an
	// operator CustomHeader UA (set just above) wins, and on the /responses/compact
	// codex sub-path the caller force-overrides this with the codex UA afterwards.
	setHeaderIfMissing(req.Header, "User-Agent", genericUAForChannel(channel))
}

func copyMultipartReplaceModel(src io.Reader, boundary string, dst *multipart.Writer, newModel string) error {
	mr := multipart.NewReader(src, boundary)

	for {
		part, err := mr.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}

		hdr := make(textproto.MIMEHeader, len(part.Header))
		for k, vv := range part.Header {
			cp := make([]string, len(vv))
			copy(cp, vv)
			hdr[k] = cp
		}

		pw, err := dst.CreatePart(hdr)
		if err != nil {
			_ = part.Close()
			return err
		}

		if part.FormName() == "model" && part.FileName() == "" {
			// 丢弃原值，写入替换后的 model（继续复制后续 part）
			_, _ = io.Copy(io.Discard, part)
			_, werr := io.WriteString(pw, newModel)
			_ = part.Close()
			if werr != nil {
				return werr
			}
			continue
		}

		_, err = io.Copy(pw, part)
		_ = part.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// proxyNonStream 将上游非流式响应原样透传到下游，同时尽量提取 usage（避免解析巨大 b64_json）。
func proxyNonStream(c *gin.Context, respUp *http.Response) (*imagesUsage, bool, error) {
	usage, written, _, err := proxyNonStreamWithResponseID(c, respUp)
	return usage, written, err
}

func proxyNonStreamWithResponseID(c *gin.Context, respUp *http.Response) (*imagesUsage, bool, string, error) {
	if identity, enabled := passthroughIdentityFor(c); enabled && identityJSONContentType(respUp.Header.Get("Content-Type")) {
		cached, err := prepareIdentityBody(respUp.Body, identity)
		if err != nil {
			return nil, false, "", err
		}
		defer cached.Close()
		reader, err := cached.NewReader()
		if err != nil {
			return nil, false, "", err
		}
		defer reader.Close()
		copyResponse := *respUp
		copyResponse.Body = reader
		respUp = &copyResponse
	}
	ct := respUp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	c.Header("Content-Type", ct)
	c.Status(respUp.StatusCode)

	scanner := newUsageScanner()
	idScanner := newResponsesIDScanner()

	buf := make([]byte, 32*1024)
	for {
		n, rerr := respUp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			scanner.Feed(chunk)
			idScanner.Feed(chunk)
			if _, werr := c.Writer.Write(chunk); werr != nil {
				return scanner.Usage(), true, idScanner.ID(), werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return scanner.Usage(), c.Writer.Written(), idScanner.ID(), rerr
		}
	}

	return scanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
}

// proxySSE 将上游 SSE 逐行解析 event/data/空行并透传到下游；首事件计为 FirstTokenTime；支持 FirstTokenTimeOut 切换。
type firstTokenMetrics interface {
	SetFirstTokenTime(time.Time)
}

// downstreamCommitReporter 由「需要知道真内容有没有落到下游」的 metrics 实现。
//
// 用途：proxySSE 的返回值 written 就是 c.Writer.Written()（raw protocol 等家族靠它
// + FirstToken 自己算提交口径），而图片链需要的是「真内容已提交」——注入的 keepalive
// 注释 (":\n\n") 会把 Written() 拉成 true 而什么都没提交。靠一个可选接口把「第一行真
// 上游内容写下去」这个事实报给调用方，不改 proxySSEWithOptions 的共享签名（raw protocol /
// videos 等家族零影响）。
type downstreamCommitReporter interface {
	recordDownstreamCommit()
}

// recordDownstreamCommitIfSupported 把「真内容已写给下游」报给实现了该接口的 metrics。
// 心跳注释不走这里（它们不算内容，主链同一口径：opener/心跳不提交）。
func recordDownstreamCommitIfSupported(metrics firstTokenMetrics) {
	if reporter, ok := metrics.(downstreamCommitReporter); ok && reporter != nil {
		reporter.recordDownstreamCommit()
	}
}

// imagesStreamCommit 是图片流式尝试的两件事的合并接收方：
//   - SetFirstTokenTime：首字时间（日志 Ftut / 运行时健康），转给 imagesRelayMetrics；
//   - recordDownstreamCommit：真内容已经写给下游（本次尝试的 DownstreamCommitted）。
type imagesStreamCommit struct {
	metrics   *imagesRelayMetrics
	committed bool
}

func (s *imagesStreamCommit) SetFirstTokenTime(t time.Time) {
	if s == nil || s.metrics == nil {
		return
	}
	s.metrics.SetFirstTokenTime(t)
}

func (s *imagesStreamCommit) recordDownstreamCommit() {
	if s == nil {
		return
	}
	s.committed = true
}

func proxySSE(ctx context.Context, c *gin.Context, respUp *http.Response, firstTokenTimeOutSec int, metrics firstTokenMetrics, scanAllData bool, clientSafeSecrets ...string) (*imagesUsage, bool, error) {
	usage, written, _, err := proxySSEWithOptions(ctx, c, respUp, firstTokenTimeOutSec, metrics, proxySSEOptions{
		ScanAllData: scanAllData,
		// 图片链的两条客户端口径（raw / videos 等家族不跟着改，见选项自己的说明）：
		//   - event: 外壳在事件确认前不写下游（换候选不留半个 opener）；
		//   - 上游错误事件只把 clientSafeUpstreamMessage 打码后的一句写给客户端。
		HoldEventShell:            true,
		RedactUpstreamErrorEvents: true,
		ClientSafeSecrets:         clientSafeSecrets,
	})
	return usage, written, err
}

type proxySSEOptions struct {
	ScanAllData             bool
	CaptureResponsesID      bool
	StopOnResponsesTerminal bool
	// HoldEventShell 让 event: 这类**协议外壳**扣在本地，等这个事件被 data 行确认后再一起写下游
	// （报告 M2 及其返工 2）：换候选时整组丢弃，不留「半个 opener」。
	//
	// 为什么只对图片链开：图片是会跨候选重试的路径，上游先发 event: 再沉默时，直接
	// flush 的 event: 会留在下游，换家后新候选的 data 就套上了前一个家的事件名（半个
	// opener 串家）。raw / videos 等家族维持逐行 flush 的原有行为，不在这一包里改口径。
	HoldEventShell bool
	// RedactUpstreamErrorEvents 把上游 SSE 里的错误帧与普通数据分开处理：客户端只看到
	// clientSafeUpstreamMessage 打码后的一句安全文案，原始诊断只进内部日志（报告 M2）。
	//
	// 打开后按**完整帧**判定（报告 M2 返工 3）：帧内所有 data: 行按 SSE 规则连起来再判，
	// 所以「无事件名、被拆成多行的 JSON 错误」「顶层 type:error」都认得；判定前整帧扣在
	// 本地，一旦确认是上游错误就只写一帧安全错误并结束这条流（不再继续读到 EOF 记成功）。
	RedactUpstreamErrorEvents bool
	// ClientSafeSecrets 是本次尝试实际用到的敏感原文（渠道 key、base URL 原文与 host），
	// 供 clientSafeUpstreamMessage 做精确替换。
	ClientSafeSecrets []string
}

// errImagesUpstreamErrorFrame：上游在 SSE 里发来了错误帧，已经给客户端写过**一帧**安全错误，
// 这条流到此为止（报告 M2 返工 3）。
//
// 主链把它当普通失败收口：不计成功、不计费、不记成功数窗口（与其它失败路径同一口径），
// 只是 writeImagesStreamFailure 认得它、不再补第二帧 —— 否则客户端会收到两帧错误。
var errImagesUpstreamErrorFrame = errors.New("upstream sent an SSE error event; the stream ended with one safe error frame")

// upstreamStreamFrameError 在哨兵之外带上游错误帧的原始诊断（Fusion 三轮中危 4）：
// 健康记账/内部裁判要按**原始分类**判定（政策拒绝不进熔断），通用哨兵把结构丢光了。
// errors.Is 仍命中 errImagesUpstreamErrorFrame（writeImagesStreamFailure 的认出不变）。
type upstreamStreamFrameError struct {
	diagnostic string
	// payload 是错误帧的完整原文（Fusion 三轮高危 2/中危 4）：内部裁判按原始
	// type/code/message 分类，提取过的 diagnostic 只剩一句 message、结构全丢。
	payload string
}

func (e *upstreamStreamFrameError) Error() string { return errImagesUpstreamErrorFrame.Error() }
func (e *upstreamStreamFrameError) Unwrap() error { return errImagesUpstreamErrorFrame }

// errUpstreamStreamFailedTerminal：responses 家族上游以 response.failed 终态正常收尾。
// 客户端已经看过完整帧（终态事件必须透传），但这次请求**不是成功**——成功/失败记账
// 要按失败（Fusion 三轮验收 TestRawCompactFailedTerminalDoesNotRecordSuccess）。
type upstreamStreamFailedTerminalError struct {
	payload string
}

func (e *upstreamStreamFailedTerminalError) Error() string {
	return "upstream stream ended with a failed terminal state"
}

// writeImagesStreamFailure 在**已经开给客户端**的图片 SSE 流上写一帧带内安全错误。
//
// 为什么不能沿用 resp.ErrorWithCode：图片流一旦被心跳或前导字节打开，状态行与响应头
// 早就发出去了（200 + text/event-stream），此时再写 JSON 错误体，客户端的 SSE 解析器
// 只会把它当坏帧——用户看到的是“流凭空断了”（报告 M2）。这里按主链已提交失败的同一
// 口径收尾：固定安全文案，不带任何渠道/上游身份。
//
// 客户端自己先断了（写失败）时什么都不写：那条路径的“错误”就是写不动本身。
func writeImagesStreamFailure(c *gin.Context, fwdErr error) {
	if c == nil || c.Writer == nil {
		return
	}
	if isClientAbortError(fwdErr) {
		return
	}
	if errors.Is(fwdErr, errImagesUpstreamErrorFrame) {
		// 上游错误帧那条路径已经写过一帧安全错误并主动结束了这条流：这里再补一帧就成了两帧。
		return
	}
	message := chatStreamFailureMessage(fwdErr)
	if strings.TrimSpace(message) == "" {
		message = "upstream stream failed"
	}
	payload, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"code":    "upstream_error",
		},
	})
	if err != nil {
		return
	}
	if _, werr := c.Writer.Write(append(append([]byte("data: "), payload...), '\n', '\n')); werr != nil {
		_ = c.Error(werr)
		return
	}
	c.Writer.Flush()
}

// imagesSSEErrorPayload 判断一条上游 data: 载荷是不是**上游错误事件**，并取出它的诊断文案。
//
// 认得的形状：event: error（上游用事件名分开表达）、载荷带非空 error 字段（OpenAI /
// Gemini 兼容的 {"error":{"message":…}}）。诊断文案优先取 error.message，其次 error.status /
// error.type / 顶层 message / 顶层 type；什么都没有就回整段载荷（调用方会截断进日志）。
//
// 普通生图事件（image_generation.partial_image / completed…）一律返回 false，原样透传。
func imagesSSEErrorPayload(eventName string, payload []byte) (string, bool) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
		return "", false
	}
	namedError := strings.EqualFold(strings.TrimSpace(eventName), "error")
	var envelope struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Type    string          `json:"type"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		if namedError || imagesSSELooksLikeErrorText(trimmed) {
			return string(trimmed), true
		}
		return "", false
	}
	errorField := bytes.TrimSpace(envelope.Error)
	hasErrorField := len(errorField) > 0 && !bytes.Equal(errorField, []byte("null"))
	// 顶层 type:error（Anthropic 风格的 {"type":"error","message":…}）也是上游错误帧：
	// 它可能连 error 字段都没有，旧口径只认 event:error 和非空 error 字段，会把它当普通
	// 数据透传下去（报告 M2 返工 3）。
	typedError := strings.EqualFold(strings.TrimSpace(envelope.Type), "error")
	if !namedError && !hasErrorField && !typedError {
		return "", false
	}
	if hasErrorField {
		var object struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Status  string `json:"status"`
		}
		if json.Unmarshal(errorField, &object) == nil {
			for _, candidate := range []string{object.Message, object.Status, object.Type} {
				if value := strings.TrimSpace(candidate); value != "" {
					return value, true
				}
			}
		} else {
			var text string
			if json.Unmarshal(errorField, &text) == nil && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text), true
			}
		}
	}
	for _, candidate := range []string{envelope.Message, envelope.Type} {
		if value := strings.TrimSpace(candidate); value != "" {
			return value, true
		}
	}
	return string(trimmed), true
}

// imagesSSELooksLikeErrorText 是「整帧 JSON 解不开」时的兜底（报告 M2 返工 3）。
//
// 上游把一帧的 data 行拆成多行时，按 SSE 规则 join 回来的 JSON 可能在 token 中间多出一个
// 换行而解析不了；但错误信封的开头通常还是完整的。把空白压掉后按错误信封的几个固定
// 片段认一遍（{"error":null} 这类不算错误）。只用来判「这帧是不是错误」，诊断文案仍取
// 整帧原文。
func imagesSSELooksLikeErrorText(payload []byte) bool {
	compacted := make([]byte, 0, len(payload))
	for _, b := range payload {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		}
		compacted = append(compacted, b)
	}
	for _, marker := range [][]byte{
		[]byte(`{"error":{`), []byte(`{"error":"`),
		[]byte(`,"error":{`), []byte(`,"error":"`),
		[]byte(`{"type":"error"`), []byte(`,"type":"error"`),
	} {
		if bytes.Contains(compacted, marker) {
			return true
		}
	}
	return false
}

// imagesSSEFrame 是图片链按**完整 SSE 帧**判定上游错误的缓冲（报告 M2 返工 2/3）。
//
// SSE 的一帧 = 上一处空行之后到下一个空行（帧边界）之间的所有行；data: 行可以有多条，
// 按规范用 "\n" 连起来才是这一帧的载荷。所以「event: 行 + 它后面的注释行/空行」与
// 「被拆成多行的错误 JSON」都只有到帧边界才看得全：逐行判定的旧写法既认不出拆开的
// 错误帧，又因为先把 event: / 半截 data 写了出去而收不回来（换候选时会留下半个 opener）。
type imagesSSEFrame struct {
	lines [][]byte
	data  [][]byte
	event string
	size  int
}

// imagesSSEFrameFlushBytes 是整帧缓冲的上限：正常一帧远小于它（一个 event + 一条 data）。
// 上游若一直不发帧边界（空行），攒到上限就先写出去，绝不无限占内存。
// Fusion 四轮中危 2：整帧上限与读取器行上限同源（maxSSEEventSize，默认 32 MiB，
// 合法大图片事件可达 10MB+，1 MiB 会误杀）。
// 终审中危：必须函数直读生效值——包级副本在 init() 应用环境变量覆盖之前就拍下了默认值，
// 配 64 MiB 时读取器 64、整帧仍 32。
func imagesSSEFrameFlushBytes() int { return maxSSEEventSize }

// add 收一行原始 SSE 行（含行尾换行，原样保留），并按 SSE 规则更新帧内事件名与载荷。
func (f *imagesSSEFrame) add(trimmed, line []byte) {
	f.lines = append(f.lines, line)
	f.size += len(line)
	switch {
	case bytes.HasPrefix(trimmed, []byte("event:")):
		f.event = strings.TrimSpace(string(trimmed[len("event:"):]))
	case bytes.HasPrefix(trimmed, []byte("data:")):
		f.data = append(f.data, bytes.TrimSpace(trimmed[len("data:"):]))
	}
}

func (f *imagesSSEFrame) empty() bool     { return len(f.lines) == 0 }
func (f *imagesSSEFrame) payload() []byte { return bytes.Join(f.data, []byte("\n")) }

// pendingEvent：这一帧只有 event: 外壳（及它后面的注释行/空行），还没有一条 data 行
// 确认它 —— 报告 M2 返工 2 定义的「未完成事件」。这类组在候选被换掉之前不写下游
// （由 flushFrame 扣进 pendingShell）：候选被放弃就整组丢掉，候选活下来就随后面那一帧
// 一起原样透传（报告 M2 返工 3：扣的只是被放弃候选的半 opener）。
//
// 注意帧内只要出现过一条 data 行（哪怕载荷是空的），这一帧就已经是「被确认的事件」，
// 事件名属于它，必须跟它一起透传。
func (f *imagesSSEFrame) pendingEvent() bool { return f.event != "" && len(f.data) == 0 }

func (f *imagesSSEFrame) reset() {
	f.lines = nil
	f.data = nil
	f.event = ""
	f.size = 0
}

// imagesSSEPendingEventLine 判定这一行要不要跟着已扣住的 event: 外壳继续扣着（报告 M2 返工 2）。
//
// event: 行与它后面的注释行、空行、id:/retry: 都属于**同一个尚未被 data 行确认的事件**：
// 只要还没见到 data 行，它们就一起扣在本地，换候选时整组丢弃。旧写法只扣 event: 那一行，
// 于是「event: x」+「: ping」里那句心跳已经把半个 opener 送出去了 —— 换家后新候选的 data
// 就套上了前一个家的事件名。
func imagesSSEPendingEventLine(trimmed []byte, holding bool) bool {
	if holding {
		return !bytes.HasPrefix(trimmed, []byte("data:"))
	}
	return bytes.HasPrefix(trimmed, []byte("event:"))
}

// imagesSSESafeErrorLine 把一条上游错误事件换成客户端只看安全文案的 SSE data 行。
//
// 形状用 OpenAI 的 {"error":{message,type,code}}（与 resp.OpenAIError 同一套词汇）：
// 客户端认得它、它也说不出来源。原始诊断已经由调用方写进内部日志。
func imagesSSESafeErrorLine(diagnostic string, clientSafeSecrets []string) []byte {
	message := clientSafeUpstreamMessage(strings.TrimSpace(diagnostic), clientSafeSecrets...)
	if strings.TrimSpace(message) == "" {
		message = "upstream stream error"
	}
	payload, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"code":    "upstream_error",
		},
	})
	if err != nil {
		return []byte("data: {\"error\":{\"message\":\"upstream stream error\",\"type\":\"upstream_error\",\"code\":\"upstream_error\"}}\n")
	}
	return append(append([]byte("data: "), payload...), '\n')
}

func proxySSEWithOptions(ctx context.Context, c *gin.Context, respUp *http.Response, firstTokenTimeOutSec int, metrics firstTokenMetrics, options proxySSEOptions) (*imagesUsage, bool, string, error) {
	if ct := respUp.Header.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
		b, _ := io.ReadAll(io.LimitReader(respUp.Body, imagesUpstreamErrorBodyLimit))
		return nil, false, "", fmt.Errorf("upstream returned non-SSE content-type %q for stream request: %s", ct, upstreamBodySummary(string(b)))
	}

	// 设置 SSE 响应头
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	type lineResult struct {
		line     []byte
		evidence *passthroughIdentityEvidence
		err      error
		eof      bool
	}

	results := make(chan lineResult, 1)
	// done lets a reader parked on the cap-1 send exit when this consumer returns early
	// (first-token / idle timeout, client disconnect) instead of leaking for the process
	// lifetime — same guard as handleStreamResponse's SSE reader.
	done := make(chan struct{})
	defer close(done)
	safe.SafeGo("images-sse-reader", func() {
		defer close(results)
		br := bufio.NewReaderSize(respUp.Body, 64*1024)
		identity, protectIdentity := passthroughIdentityFor(c)
		for {
			var lines [][]byte
			var err error
			var eventEvidence passthroughIdentityEvidence
			if protectIdentity {
				identity.evidence = &eventEvidence
				lines, err = readIdentitySSEEvent(br, identity, options.StopOnResponsesTerminal)
				if err != nil && !errors.Is(err, io.EOF) {
					err = &passthroughIdentityError{cause: err}
				}
			} else {
				var line []byte
				line, err = readLineLimited(br, maxSSEEventSize)
				if len(line) > 0 {
					lines = [][]byte{line}
				}
			}
			for _, line := range lines {
				select {
				case results <- lineResult{line: line, evidence: &eventEvidence}:
				case <-done:
					return
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					select {
					case results <- lineResult{eof: true}:
					case <-done:
					}
					return
				}
				select {
				case results <- lineResult{err: err}:
				case <-done:
				}
				return
			}
		}
	})

	var firstTokenTimer *time.Timer
	var firstTokenC <-chan time.Time
	if firstTokenTimeOutSec > 0 {
		firstTokenTimer = time.NewTimer(time.Duration(firstTokenTimeOutSec) * time.Second)
		firstTokenC = firstTokenTimer.C
		defer func() {
			if firstTokenTimer != nil {
				firstTokenTimer.Stop()
			}
		}()
	}

	// keepalive 心跳：与主路径 handleStreamResponse 一致，按配置间隔向下游写一个
	// 合法且不污染流的 SSE 注释心跳（OpenAI 兼容流为 ":\n\n"），并 Flush。
	var keepaliveC <-chan time.Time
	var keepaliveTicker *time.Ticker
	keepaliveInterval := currentStreamKeepaliveInterval()
	if keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		keepaliveC = keepaliveTicker.C
		defer keepaliveTicker.Stop()
	}
	// 上游空闲超时：每收到一行 SSE 就 reset；相邻 event 间隔过久则断上游并返回
	// 带 octopus_upstream_stream_timeout 语义的错误（与主路径一致）。
	var dataTimeoutC <-chan time.Time
	var dataTimeoutTimer *time.Timer
	dataIntervalTimeout := currentStreamDataIntervalTimeout()
	if dataIntervalTimeout > 0 {
		dataTimeoutTimer = time.NewTimer(dataIntervalTimeout)
		dataTimeoutC = dataTimeoutTimer.C
		defer dataTimeoutTimer.Stop()
	}
	resetDataTimeout := func() {
		if dataTimeoutTimer == nil {
			return
		}
		if !dataTimeoutTimer.Stop() {
			select {
			case <-dataTimeoutTimer.C:
			default:
			}
		}
		dataTimeoutTimer.Reset(dataIntervalTimeout)
	}

	var (
		firstWrite        = true
		currentEvent      string
		completedScanner  = newUsageScanner()
		idScanner         = newResponsesIDScanner()
		stopAfterBoundary bool
		// failedTerminalPayload 记上游 response.failed 终态帧原文：流正常收尾后按失败记账。
		failedTerminalPayload []byte
		lastWriteAt       = time.Now()
		// pendingShell 是扣在本地、尚未写下游的行组：event: 外壳，加上它后面还没被
		// data 行确认的注释行/空行（见下面的 HoldEventShell 说明）。换候选时直接丢掉：
		// 没写出去就没有「半个 opener」；这个候选活下来（后面来了 data）时，它按原顺序
		// 接到那一帧前面透传 —— 扣的只是**被放弃候选**的未完成事件，不是候选自己的 opener。
		pendingShell [][]byte
		// pendingShellBytes 跟着 pendingShell 一起记：上游可以一直发外壳不发 data，
		// 攒到 imagesSSEFrameFlushBytes 就不再扣（上限保护，见下面的 flushFrame），绝不无限占内存。
		pendingShellBytes int
		// frame 是「按完整帧判错」用的缓冲（报告 M2 返工 2/3，见下面的 frameMode）。
		frame imagesSSEFrame
	)

	// frameMode：按完整 SSE 帧处理（图片链 + raw/compact）。
	//
	// 错误识别+脱敏先于终态判断和写出（Fusion 三轮高危 2）：StopOnResponsesTerminal 只是
	// 「读到终态行就收尾」，与「攒满一帧判是不是上游错误」不冲突——终态行照样按行识别、
	// 帧边界照样收尾，但任何一帧在写出前都必须先过错误判定。两选项同开不再退回逐行 flush
	// （旧退回会让 responses/compact 的错误帧原样下写、绕过 clientSafeUpstreamMessage）。
	frameMode := options.RedactUpstreamErrorEvents

	// emitLines 把一组已经决定要写的行写给下游，并做与逐行版完全一致的记账：
	// 写失败 = 客户端已经断了（按「已提交」收口，不再换候选）；写过 data 承载行才算
	// DownstreamCommit / 首字时间（心跳注释、event: 外壳、空行都不算内容）。
	emitLines := func(lines [][]byte, carriesPayload bool) error {
		var writeErr error
		for _, outLine := range lines {
			if _, werr := c.Writer.Write(outLine); werr != nil {
				writeErr = werr
				break
			}
		}
		if writeErr != nil {
			recordDownstreamCommitIfSupported(metrics)
			return writeErr
		}
		c.Writer.Flush()
		lastWriteAt = time.Now()
		if !carriesPayload {
			return nil
		}
		recordDownstreamCommitIfSupported(metrics)
		if firstWrite {
			if metrics != nil {
				metrics.SetFirstTokenTime(time.Now())
			}
			firstWrite = false
			if firstTokenTimer != nil {
				if !firstTokenTimer.Stop() {
					select {
					case <-firstTokenTimer.C:
					default:
					}
				}
				firstTokenTimer = nil
				firstTokenC = nil
			}
		}
		return nil
	}

	// endStreamOnUpstreamError 判定整帧是不是上游错误帧；是就写**一帧**安全错误并结束这条流
	// （报告 M2 返工 3）。返回非 nil 表示流到此为止，调用方直接把返回值交给主链：主链按失败
	// 记账（不计成功、不计费），writeImagesStreamFailure 认得这个哨兵、不再补第二帧。
	endStreamOnUpstreamError := func(eventName string, payload []byte) error {
		diagnostic, isUpstreamError := imagesSSEErrorPayload(eventName, payload)
		if !isUpstreamError {
			return nil
		}
		// 原始诊断只进内部日志（按 pack-1128 口径原文保留），客户端只拿打码后的一句。
		log.Warnf("images upstream stream error event: event=%q message=%s", eventName, upstreamBodySummary(diagnostic))
		safeFrame := [][]byte{imagesSSESafeErrorLine(diagnostic, options.ClientSafeSecrets), []byte("\n")}
		if err := emitLines(safeFrame, true); err != nil {
			return err
		}
		_ = respUp.Body.Close()
		return &upstreamStreamFrameError{diagnostic: diagnostic, payload: string(payload)}
	}

	// flushFrame 把扣着的整帧交给下游。帧边界（空行）/缓冲上限/上游 EOF 三处都走这里；
	// frameMode 下先判整帧是不是上游错误，是就不再写原文、只写一帧安全错误并结束流。
	//
	// 「未完成事件」（只有 event: 外壳与它后面的注释行/空行，还没有一条 data 行确认它，
	// 报告 M2 返工 2）按**扣留**而不是丢弃处理：
	//   - 还没交出真内容（firstWrite，这个候选随时可能被换掉）：这个事件名一行都不写下游，
	//     先连同它带着的注释行/空行一起扣在 pendingShell 里等 data 行；换候选时本次尝试
	//     直接返回，扣着的整组随调用栈丢掉，客户端那边不存在「半个 opener」；
	//   - 这个候选活下来（后面某帧来了 data）：扣着的行按原顺序接到那一帧前面原样透传 ——
	//     被选中的服务候选自己的 opener（哪怕中间夹了注释行/空行）一个字节都不少；
	//   - 已经交出真内容（!firstWrite，这个候选就是服务候选、不可能再换）：事件外壳一律
	//     原样透传，不再扣也不再丢（报告 M2 返工 3）。
	// 不带事件名的帧（上游心跳注释、空行）不属于事件外壳，任何时候都直通。
	// 只有攒到 imagesSSEFrameFlushBytes（上游一直发外壳不发 data）时才按旧口径整组丢掉。
	flushFrame := func() error {
		if frame.empty() {
			return nil
		}
		carriesPayload := len(frame.data) > 0
		if frame.pendingEvent() && firstWrite {
			pendingShell = append(pendingShell, frame.lines...)
			pendingShellBytes += frame.size
			frame.reset()
			if pendingShellBytes < imagesSSEFrameFlushBytes() {
				return nil
			}
			// 上限保护：上游一直发外壳不发 data（攒到 1MB 的 event:/注释行）就不再扣了 ——
			// 按旧口径整组丢掉：未确认的事件名在换家之前绝不写下游（宁可丢名字，不可漏半个
			// opener），也不无限占内存。「服务候选 opener 必须透传」说的是正常帧形状，
			// 攒到 1MB 外壳还没有一字节 data 的上游已经不是在发图片事件了。
			pendingShell, pendingShellBytes = nil, 0
			return nil
		}
		lines := append(append([][]byte(nil), pendingShell...), frame.lines...)
		pendingShell, pendingShellBytes = nil, 0
		var err error
		if frameMode && carriesPayload {
			err = endStreamOnUpstreamError(frame.event, frame.payload())
		}
		if err != nil {
			frame.reset()
			return err
		}
		if frameMode && carriesPayload && responsesSSEFailedPayload(frame.event, frame.payload()) {
			lines = sanitizeResponsesFailedFrameLines(lines, frame.payload(), options.ClientSafeSecrets)
		}
		frame.reset()
		return emitLines(lines, carriesPayload)
	}

	for {
		select {
		case <-ctx.Done():
			log.Infof("client disconnected, stopping stream")
			_ = respUp.Body.Close()
			if err := ctx.Err(); err != nil {
				return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), fmt.Errorf("client disconnected during stream: %w", err)
			}
			return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), errors.New("client disconnected during stream")

		case <-firstTokenC:
			log.Warnf("first token timeout (%ds), switching channel", firstTokenTimeOutSec)
			_ = respUp.Body.Close()
			return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), newFirstTokenTimeoutError(firstTokenTimeOutSec)

		case <-keepaliveC:
			// 仅在距离上次下游写入已超过一个心跳间隔时才注入，避免与正常数据流叠加；
			// 注释心跳不参与 usage/id 扫描，也不改 firstWrite/firstToken 计时。
			if time.Since(lastWriteAt) >= keepaliveInterval {
				if _, werr := c.Writer.Write(streamKeepaliveComment); werr != nil {
					// 客户端已经断了：这条尝试按「已提交」收口（不要再拿下一个候选重复生图）。
					// 第二返回值只是「写过字节」，判官读的是 recordDownstreamCommit 标记 ——
					// 不在这里补一刀，committed 还是 false，收尾就会为一个死掉的下游再打一次上游
					// （一次可计费的生图）。
					recordDownstreamCommitIfSupported(metrics)
					return completedScanner.Usage(), true, idScanner.ID(), werr
				}
				c.Writer.Flush()
				lastWriteAt = time.Now()
			}

		case <-dataTimeoutC:
			log.Warnf("stream data interval timeout (%s), closing upstream stream", dataIntervalTimeout)
			_ = respUp.Body.Close()
			return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), &localRelayError{
				status:   http.StatusGatewayTimeout,
				code:     "octopus_upstream_stream_timeout",
				strategy: "stream_data_interval_timeout;upstream_forwarded=true",
				message:  fmt.Sprintf("upstream stream timed out waiting for SSE event (%s)", dataIntervalTimeout),
			}

		case r, ok := <-results:
			if !ok {
				// 上游读完了（reader 关掉了 channel）：先把扣在本地、还没到帧边界的整帧处理掉
				// （错误帧也可能就是最后一行，报告 M2 返工 3），再按原口径收尾。
				if err := flushFrame(); err != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), err
				}
				if failedTerminalPayload != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), &upstreamStreamFailedTerminalError{payload: string(failedTerminalPayload)}
				}
				return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
			}
			if r.eof {
				if err := flushFrame(); err != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), err
				}
				if failedTerminalPayload != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), &upstreamStreamFailedTerminalError{payload: string(failedTerminalPayload)}
				}
				return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
			}
			if r.err != nil {
				return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), fmt.Errorf("failed to read stream line: %w", r.err)
			}
			// 收到一行上游 SSE：重置空闲超时（与主路径 resetDataTimeout 一致）。
			resetDataTimeout()

			if identity, enabled := passthroughIdentityFor(c); enabled && identity.evidence != nil && r.evidence != nil {
				if identity.evidence.Model == "" {
					identity.evidence.Model = r.evidence.Model
				}
				if identity.evidence.Fingerprint == "" {
					identity.evidence.Fingerprint = r.evidence.Fingerprint
				}
			}
			line := r.line
			trimmed := bytes.TrimRight(line, "\r\n")
			terminalPayloadLine := false
			lineCarriesPayload := bytes.HasPrefix(trimmed, []byte("data:"))
			if len(trimmed) == 0 {
				// 空行：事件边界
				currentEvent = ""
			} else if bytes.HasPrefix(trimmed, []byte("event:")) {
				currentEvent = strings.TrimSpace(string(trimmed[len("event:"):]))
			} else if lineCarriesPayload {
				// 仅在 completed 事件上尝试提取 usage（避免解析/分配巨大 b64_json）
				payload := bytes.TrimSpace(trimmed[len("data:"):])
				if options.ScanAllData || currentEvent == "image_generation.completed" || bytes.Contains(payload, []byte(`"type":"image_generation.completed"`)) {
					completedScanner.Feed(payload)
				}
				if options.CaptureResponsesID {
					idScanner.FeedJSONPayload(payload)
				}
				payloadTerminal := responsesSSETerminalPayload("", payload)
				eventTerminal := responsesSSETerminalPayload(currentEvent, payload)
				if responsesSSEFailedPayload(currentEvent, payload) && failedTerminalPayload == nil {
					failedTerminalPayload = append([]byte(nil), payload...)
				}
				if options.StopOnResponsesTerminal && (payloadTerminal || eventTerminal) {
					stopAfterBoundary = true
					terminalPayloadLine = payloadTerminal || eventTerminal
				}
			}

			// 报告 M2（返工 2/3）：图片链按**完整 SSE 帧**处理。
			//   - event: 行与它后面的注释行/空行在 data 行确认之前都属于同一个未完成事件：
			//     整组扣在本地（flushFrame 里的 pendingShell），候选被换掉时一条都没写过，
			//     客户端那边不存在「半个 opener」；候选活下来就随后面那一帧原样透传
			//     （服务候选自己的 opener 一定要到客户端）；
			//   - data 行也不单独 flush：一整帧（event: + 注释 + 一条或多条 data 行直到空行）
			//     攒齐之后才判定它是不是上游错误帧 —— 错误帧因此可以没有事件名、可以被拆成
			//     多行，判定之后也只写**一帧**安全错误并结束这条流（不再读到 EOF 记成功）。
			if frameMode {
				frame.add(trimmed, line)
				// 帧边界（空行）才写：整帧攒齐、完成错误判定之后才放行。攒到缓冲上限
				// 既不是帧边界也不能判定——未识别的半帧**绝不写出**（Fusion 三轮中危 3：
				// 上游可以把一帧错误 JSON 拖过上限，提前写出就把原文漏给了客户端），
				// 按安全终止处理：一帧通用安全错误 + 结束这条流按失败记。
				if len(trimmed) != 0 && frame.size < imagesSSEFrameFlushBytes() {
					continue
				}
				if len(trimmed) != 0 {
					log.Warnf("images upstream SSE frame exceeded %d bytes without a frame boundary; terminating stream safely", imagesSSEFrameFlushBytes())
					safeFrame := [][]byte{imagesSSESafeErrorLine("", options.ClientSafeSecrets), []byte("\n")}
					_ = emitLines(safeFrame, true)
					_ = respUp.Body.Close()
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), errImagesUpstreamErrorFrame
				}
				if err := flushFrame(); err != nil {
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), err
				}
				if stopAfterBoundary {
					// frameMode 下的终态收尾（Fusion 三轮回归）：终态帧已经整帧写好，
					// 与逐行路径同口径在这里截断，不再等上游后续字节。
					_ = respUp.Body.Close()
					if failedTerminalPayload != nil {
						return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), &upstreamStreamFailedTerminalError{payload: string(failedTerminalPayload)}
					}
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
				}
				continue
			}

			// 报告 M2（返工 2）：event: 行与它后面的注释行/空行在 data 行确认之前都属于
			// 同一个未完成事件，一起扣在本地；换候选时整组丢弃。直接 flush 出去的后果是
			// 下游留下半个 opener：前一个渠道的 event: 名会套到后一个渠道的 data 上。
			if options.HoldEventShell && imagesSSEPendingEventLine(trimmed, len(pendingShell) > 0) {
				pendingShell = append(pendingShell, append([]byte(nil), line...))
				continue
			}
			outLines := pendingShell
			pendingShell = nil
			outLines = append(outLines, line)
			if err := emitLines(outLines, lineCarriesPayload); err != nil {
				// 下游已写不动（客户端断了）：这不再是「还能换家」的现场——重试只会把同一
				// 请求再发一次上游。按已提交上报（与改动前 return true 的行为一致）。
				return completedScanner.Usage(), true, idScanner.ID(), err
			}
			if stopAfterBoundary {
				if len(trimmed) == 0 {
					_ = respUp.Body.Close()
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
				}
				if terminalPayloadLine {
					if _, werr := c.Writer.Write([]byte("\n")); werr != nil {
						return completedScanner.Usage(), true, idScanner.ID(), werr
					}
					c.Writer.Flush()
					_ = respUp.Body.Close()
					return completedScanner.Usage(), c.Writer.Written(), idScanner.ID(), nil
				}
			}
		}
	}
}

func readLineLimited(br *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		part, err := br.ReadSlice('\n')
		out = append(out, part...)
		if len(out) > limit {
			return nil, fmt.Errorf("sse line exceeds limit %d bytes", limit)
		}
		if err == nil {
			return out, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		// 允许返回已读部分 + err（调用方按 err 处理）
		return out, err
	}
}

type responsesIDScanner struct {
	buf bytes.Buffer
	id  string
	max int
}

func newResponsesIDScanner() *responsesIDScanner {
	return &responsesIDScanner{max: 256 * 1024}
}

func (s *responsesIDScanner) Feed(p []byte) {
	if s == nil || s.id != "" || len(p) == 0 {
		return
	}
	if s.buf.Len()+len(p) > s.max {
		return
	}
	_, _ = s.buf.Write(p)
	s.FeedJSONPayload(s.buf.Bytes())
}

func (s *responsesIDScanner) FeedJSONPayload(payload []byte) {
	if s == nil || s.id != "" || len(payload) == 0 || len(payload) > s.max {
		return
	}
	if id := responsesIDFromPayload(payload); id != "" {
		s.id = id
	}
}

func (s *responsesIDScanner) ID() string {
	if s == nil {
		return ""
	}
	return s.id
}

func responsesIDFromPayload(payload []byte) string {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || bytes.HasPrefix(payload, []byte("[DONE]")) {
		return ""
	}
	var envelope struct {
		ID       string `json:"id"`
		Response *struct {
			ID string `json:"id"`
		} `json:"response"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return ""
	}
	if id := strings.TrimSpace(envelope.ID); id != "" {
		return id
	}
	if envelope.Response != nil {
		return strings.TrimSpace(envelope.Response.ID)
	}
	return ""
}

// sanitizeResponsesFailedFrameLines：response.failed 终态帧写出前，把嵌套 error.message
// 换成 clientSafeUpstreamMessage 打码后的安全文案（Fusion 四轮高危 1）：终态帧本身必须透传
// （客户端靠它知道生成失败），但上游塞进去的原文 message 不能泄密。输出压缩成单行 data，
// event: 行保留，帧内注释行丢弃（终态帧里没有需要保真的注释语义）。
func sanitizeResponsesFailedFrameLines(lines [][]byte, payload []byte, secrets []string) [][]byte {
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		return lines
	}
	response, ok := doc["response"].(map[string]any)
	if !ok {
		return lines
	}
	errObj, ok := response["error"].(map[string]any)
	if !ok {
		return lines
	}
	message, _ := errObj["message"].(string)
	if strings.TrimSpace(message) == "" {
		return lines
	}
	errObj["message"] = clientSafeUpstreamMessage(message, secrets...)
	out, err := json.Marshal(doc)
	if err != nil {
		return lines
	}
	var rewritten [][]byte
	for _, line := range lines {
		trimmed := bytes.TrimRight(line, "\r\n")
		if bytes.HasPrefix(trimmed, []byte("event:")) {
			rewritten = append(rewritten, line)
		}
	}
	rewritten = append(rewritten, append(append([]byte("data: "), out...), '\n'))
	rewritten = append(rewritten, []byte("\n"))
	return rewritten
}

// responsesSSEFailedPayload：终态里的失败态（response.failed）。incomplete 不算失败——
// 它是有产出的截断收尾，口径与成功/失败记账分开。
func responsesSSEFailedPayload(event string, payload []byte) bool {
	if strings.TrimSpace(event) == "response.failed" {
		return true
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return false
	}
	return strings.TrimSpace(envelope.Type) == "response.failed"
}

func responsesSSETerminalPayload(event string, payload []byte) bool {
	if strings.HasPrefix(strings.TrimSpace(string(payload)), "[DONE]") {
		return true
	}
	event = strings.TrimSpace(event)
	switch event {
	case "response.completed", "response.failed", "response.incomplete":
		return true
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return false
	}
	switch strings.TrimSpace(envelope.Type) {
	case "response.completed", "response.failed", "response.incomplete":
		return true
	default:
		return false
	}
}

type usageScanner struct {
	matchIdx       int
	waitForObject  bool
	collecting     bool
	braceDepth     int
	inString       bool
	escape         bool
	buf            bytes.Buffer
	usage          *imagesUsage
	done           bool
	maxCollectSize int
}

func newUsageScanner() *usageScanner {
	return &usageScanner{maxCollectSize: 64 * 1024}
}

// Feed 逐字节扫描输入，定位 "usage":{...} 并仅解析 usage 子对象。
// 该实现用于避免整体 json.Unmarshal 造成 b64_json 巨大内存分配。
func (s *usageScanner) Feed(p []byte) {
	if s.done || len(p) == 0 {
		return
	}
	const pat = `"usage":`

	for _, b := range p {
		if s.done {
			return
		}

		if s.collecting {
			if s.buf.Len() >= s.maxCollectSize {
				s.collecting = false
				s.done = true
				return
			}
			s.buf.WriteByte(b)

			if s.inString {
				if s.escape {
					s.escape = false
				} else if b == '\\' {
					s.escape = true
				} else if b == '"' {
					s.inString = false
				}
				continue
			}

			if b == '"' {
				s.inString = true
				continue
			}

			switch b {
			case '{':
				s.braceDepth++
			case '}':
				s.braceDepth--
				if s.braceDepth == 0 {
					var u imagesUsage
					if err := json.Unmarshal(s.buf.Bytes(), &u); err == nil {
						s.usage = &u
					}
					s.done = true
					s.collecting = false
					return
				}
			}
			continue
		}

		if s.waitForObject {
			if b == '{' {
				s.collecting = true
				s.braceDepth = 1
				s.buf.Reset()
				s.buf.WriteByte('{')
				s.inString = false
				s.escape = false
				s.waitForObject = false
				continue
			}
			// 跳过空白，遇到其他字符则放弃
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
				continue
			}
			s.waitForObject = false
			continue
		}

		// 匹配 "usage":
		if b == pat[s.matchIdx] {
			s.matchIdx++
			if s.matchIdx == len(pat) {
				s.waitForObject = true
				s.matchIdx = 0
			}
			continue
		}

		// 失败回退：若当前字符可能是 pat[0]，则 matchIdx=1
		if b == pat[0] {
			s.matchIdx = 1
		} else {
			s.matchIdx = 0
		}
	}
}

func (s *usageScanner) Usage() *imagesUsage {
	return s.usage
}
