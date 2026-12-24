package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/helper"
	resp "github.com/zhizhishu/moxia/internal/httperror"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// videoResponseBodyLimit caps the buffered create/poll response. These are tiny
// JSON status objects (task id + url), so this is only a safety ceiling.
const videoResponseBodyLimit = 8 << 20 // 8MB

// videoMediaKind* 是「这条视频任务在哪个子路径上创建」的三个取值。
//
// 为什么需要它：上游是按子路径分组管理任务的 —— 在 /videos/edits 创建的任务
// 只能回到 /videos/edits/{id} 查询，去 /videos/generations/{id} 问永远是 404。
//
// 空值 "" 留给兼容别名 /videos，同时也是存量任务的零值（改动前创建、库里没有
// 这一列）：零值必须等于老行为，否则一次重启就让所有在途任务的查询路径全错。
const (
	VideoMediaKindGenerations = "generations"
	VideoMediaKindEdits       = "edits"
	VideoMediaKindExtensions  = "extensions"
)

// videoUpstreamPath 返回某个 media kind 下「创建 / 查询 / 取成品」的上游路径。
// 三种能力共用一个 kind，是因为上游就是按 kind 分组的 —— 分开写三张表会在
// 新增 kind 时漏掉一处（这个仓库栽过三次：header 顺序、stats 鉴权、视频计费）。
//
// taskID 为空表示「创建」，此时 wantContent 无意义（还没东西可取）。
// 未知 kind **一律退回 "" 分支**：库里的行可能被手工改过，一条看不懂的 kind
// 不许把整条轮询链拼成畸形 URL，更不许直接报错。
func videoUpstreamPath(kind string, taskID string, wantContent bool) string {
	base := videoUpstreamDefaultPrefix
	switch kind {
	case VideoMediaKindGenerations, VideoMediaKindEdits, VideoMediaKindExtensions:
		base += "/" + kind
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return base
	}
	base += "/" + url.PathEscape(id)
	if wantContent {
		base += "/content"
	}
	return base
}

// videoUpstreamDefaultPrefix 是视频端点标准路径的前缀。渠道逃生口
// （OpenAIVideosPath）只替换**这一段**，kind/id/content 依旧拼在它后面——
// 丢了 kind 子路径，一次 edits 任务就会打到 generations 上去。
const videoUpstreamDefaultPrefix = "/v1/videos"

// videoUpstreamPathForChannel 把渠道的路径逃生口与 videoUpstreamPath 的标准路径
// 组合成最终要落给 JoinOpenAIPath 的路径。
//
// 分工是刻意的：videoUpstreamPath 保持**纯函数**（kind/id/content → canonical
// /v1/videos… 路径），这里只做一次前缀替换。两边都空时结果与改动前逐字节相同。
//
// 任务查询优先走 OpenAITasksPath：有些上游创建在 /v1/videos，查询却在
// /v1/tasks/{id}，两者不同源。那一支不带 kind（查询路径由上游自己定）。
func videoUpstreamPathForChannel(channel *model.Channel, kind string, taskID string, wantContent bool) string {
	id := strings.TrimSpace(taskID)
	if id != "" && channel != nil {
		if tasksPrefix := channel.GetOpenAITasksPath(); tasksPrefix != "" {
			taskPath := tasksPrefix + "/" + url.PathEscape(id)
			if wantContent {
				taskPath += "/content"
			}
			return taskPath
		}
	}
	standard := videoUpstreamPath(kind, id, wantContent)
	prefix := videoUpstreamDefaultPrefix
	if channel != nil {
		prefix = channel.GetOpenAIVideosPath()
	}
	return prefix + strings.TrimPrefix(standard, videoUpstreamDefaultPrefix)
}

// VideosHandler relays an asynchronous video-generation create call
// (POST /v1/videos). It routes by model exactly like the other relays, forwards
// the request to the chosen channel/key, and on success records which
// channel+key owns each returned task/video id so a later poll can return to
// the same upstream account (the task only exists there).
//
// 这是兼容别名入口，media kind 为空（= 上游 /v1/videos）。
func VideosHandler(c *gin.Context) {
	VideosHandlerKind(c, "")
}

// VideosHandlerKind 是带 media kind 的创建入口：/v1/videos/generations |
// edits | extensions 各自把 kind 一路带到内存归属、库里那一行和后台轮询上。
//
// 为什么 kind 必须跟着走完全程：一个任务在哪个子路径创建，后续查询就必须
// 回到同一个子路径（见 videoUpstreamPath）。只记在创建时的局部变量里，
// 轮询与重启后的恢复都会回到 /v1/videos/{id}，对上上游就是必然 404。
func VideosHandlerKind(c *gin.Context, mediaKind string) {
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
			log.Warnf("failed to close video body cache: %v", cerr)
		}
	}()

	payload, requestModel, _, perr := parseJSONModelAndStreamWithDefault(bc, "")
	if perr != nil {
		resp.Error(c, http.StatusBadRequest, perr.Error())
		return
	}
	// 同用户同内容重发本地拦截（next-1130 第 2 件）：正文已读进可重读缓存，指纹取完整
	// 有序内容。拿不到完整内容就是 nil，沿原路径。
	policyReplay := loadPolicyReplayPlanFromBodyCache(userID, apiKeyID, c.GetHeader("Content-Type"), bc)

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

	// 风控审查（next-1129b）：视频任务是主链之外的独立转发入口，全局/指定渠道范围必须
	// 同样覆盖。候选确定后读一次设置并绑上这次请求的方案（bindPlan，不二次选档）。
	auditPlan := loadRequestAuditPlan(ctx, apiKeyID).bindPlan(c, routeResult.AccessPlan)
	group := enrichGroupForSmartRouting(ctx, routeResult.Group, false)
	iter := balancer.NewIteratorWithSession(group, apiKeyID, requestModel, "", false)
	if iter.Len() == 0 {
		resp.Error(c, http.StatusServiceUnavailable, "no available channel")
		return
	}

	metrics := newRawProtocolRelayMetrics(apiKeyID, userID, c.GetString("request_ip"), requestModel, "videos", c.Request.URL.Path)
	metrics.quota, err = admitRelayUserQuota(c, requestModel)
	if err != nil {
		resp.Error(c, relayUserQuotaErrorStatus(err), err.Error())
		return
	}
	defer metrics.quota.close()
	bindPassthroughIdentity(c, requestModel, &metrics.passthroughIdentityEvidence)
	metrics.RequestUserAgent = c.Request.UserAgent() // 仅入站 UA 快照，供日志 / 用户页识别客户端
	// 调试模式：挂记录器（只读观察，关着时 ctx 原样）。
	ctx = metrics.enableDebugCapture(ctx, c.Request.Header)
	metrics.debug.route("primary", group, iter, false)
	metrics.SetAccessPlan(routeResult.AccessPlan, routeResult.AccessRouteRule, routeResult.AccessRouteUsed)
	metrics.RequestContent = metrics.upstreamBodyLog.contentWithImages(func(capture *imageCapture) string {
		return buildRawProtocolRequestContentWith(false, bc, payload, "videos", capture)
	})

	var (
		lastErr          error
		allAttempts      []model.ChannelAttempt
		attemptSecrets   []string
		attemptTerms     []string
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
			log.Infof("request context canceled, stopping video create retry")
			metrics.Save(ctx, false, context.Canceled, append(allAttempts, iter.Attempts()...))
			return
		default:
		}

		item := iter.Item()
		channel, err := op.ChannelGet(item.ChannelID, ctx)
		if err != nil {
			iter.Skip(item.ChannelID, 0, fmt.Sprintf("channel_%d", item.ChannelID), fmt.Sprintf("channel not found: %v", err))
			lastErr = err
			continue
		}
		if !channel.Enabled {
			iter.Skip(channel.ID, 0, channel.Name, "channel disabled")
			continue
		}
		// 视频创建用**视频专用**判据，不是 raw 协议那张表：raw 那张含 Embedding
		// （音频/completions/rerank 等共用），视频不许让嵌入渠道进来。
		if !isVideoCapableChannelType(channel.Type) {
			iter.Skip(channel.ID, 0, channel.Name, fmt.Sprintf("unsupported channel type for video: %d", channel.Type))
			continue
		}
		if channel.Type == outbound.OutboundTypeCustomOpenAIChat {
			if _, ok := customChannelAbsoluteURL(channel.OpenAIVideosPath); !ok {
				iter.Skip(channel.ID, 0, channel.Name, CustomChannelNoFullURLReason)
				continue
			}
		}
		item.ModelName = wireModelForItem(channel, item)
		attemptTerms = appendAttemptTerms(attemptTerms, channel, requestModel, item.ModelName)
		iter.RemapCurrentModel(item.ModelName)
		availableKeys := channel.GetAvailableChannelKeys()
		if len(availableKeys) == 0 {
			iter.Skip(channel.ID, 0, channel.Name, "no available key")
			continue
		}
		availableKeys = balancer.PrioritizeChannelKeysByHealth(availableKeys, channel.ID, item.ModelName, 0)

		for keyIndex, usedKey := range availableKeys {
			attemptSecrets = append(attemptSecrets, attemptSecretValues(channel, usedKey.ChannelKey)...)
			if !channel.DisableCircuitBreaker && iter.SkipCircuitBreak(channel.ID, usedKey.ID, channel.Name) {
				continue
			}

			// 同用户同内容重发（next-1130 第 2 件）：这份内容还在上游政策拒绝的拦截期内，
			// 本地直接收尾（不占闸门、不发业务字节、不建任务行、不问决策模型）。
			if policyReplay.blockPolicyReplayPlain(c) {
				return
			}

			// 风控审查（next-1129b）：候选渠道已确定、还没占闸门名额/封口、没发包。命中 block
			// 直接结束，不再换渠道（也不会建出任务行/扣费）。
			if auditPlan.blocksChannel(ctx, channel.ID, auditSampleFromBodyCache(bc)) {
				writeRequestAuditBlockedPlain(c, auditPlan)
				return
			}

			log.Infof("video create model %s, forwarding to channel: %s model: %s (attempt %d/%d, key %d/%d)",
				requestModel, channel.Name, item.ModelName, iter.Index()+1, iter.Len(), keyIndex+1, len(availableKeys))

			// 渠道级硬限流闸门（见 balancer/channel_gate.go）：真正发往上游之前，先原子地占住本渠道的
			// 「并发位 + RPM 名额」。占不到就不是失败，是「此刻发不出去」——不碰熔断/健康分/失败统计，
			// 只记一条 skipped 审计。视频创建是花钱的副作用操作，绕过上限的代价尤其高。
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
			statusCode, body, upstreamCT, fwdErr := func() (int, []byte, string, error) {
				finish := balancer.BeginRuntimeAttempt(channel.ID, usedKey.ID, item.ModelName)
				defer finish()
				// 闸门位与在途位分开释放（两者都幂等）：成功/失败/panic 都会经这里。
				// 封口不在这里拍板：票随这次调用一起交给 videoForward，由它在上游 URL/body/头/
				// HTTP client 全部构造成功、紧贴真实 Do 之前封口（本地构造失败＝零业务出站，
				// 上面的 Release 按 seq 退还 RPM/TPM 预占，成败/超时/真派发的 4xx/5xx 才计一次）。
				if releaseGate != nil {
					defer releaseGate.Release()
				}
				return videoForward(ctx, c, http.MethodPost, videoUpstreamPathForChannel(channel, mediaKind, "", false), payload, item.ModelName, channel, usedKey.ChannelKey, metrics.bodyLog(), releaseGate)
			}()
			usedAt := time.Now().Unix()

			if fwdErr == nil {
				ids := extractVideoTaskIDs(body)
				recordVideoTaskOwner(ids, channel.ID, usedKey.ID, item.ModelName, apiKeyID, userID, mediaKind, requestModel)
				recordVideoTaskRow(ctx, ids, channel.ID, usedKey.ID, item.ModelName, apiKeyID, userID, mediaKind, payload, metrics.RequestUserAgent)

				metrics.ActualModel = item.ModelName
				metrics.ResponseContent = buildVideoResponseNote(ids)
				// 🔴 视频是唯一"上游按条收费、响应里却没有 token 用量"的端点。
				// 不在这里落成本，metrics.Save 收到的 InputCost+OutputCost 就是 0，
				// op.UserRecordUsage 第一行 `if cost <= 0 return nil` 直接返回 ——
				// 余额、月卡、单 key 的 MaxCost 三个口子全都不动，持任意 key 可无限刷。
				applyVideoCallCost(metrics, item.ModelName)
				// balancer/channel_gate.go）：视频创建是真实上游成功请求，必须占名额，
				// 否则上游真实看到的 RPM 会比计数高（fix-1128 件2）。
				costDelta := metrics.Stats.InputCost + metrics.Stats.OutputCost
				op.ChannelKeyRecordUse(usedKey, statusCode, usedAt, costDelta)
				span.End(model.AttemptSuccess, statusCode, "")
				balancer.RecordRuntimeSuccess(channel.ID, usedKey.ID, item.ModelName, balancer.AttemptRuntimeMetrics{
					Duration:   span.Duration(),
					FirstToken: span.Duration(),
					Stream:     false,
				})
				balancer.RecordSuccess(channel.ID, usedKey.ID, item.ModelName)

				writeVideoResponse(c, statusCode, upstreamCT, body)
				metrics.Save(ctx, true, nil, append(allAttempts, iter.Attempts()...))
				return
			}

			recordStatusCode := attemptStatusCode(statusCode, fwdErr)
			// 同用户同内容重发（next-1130 第 2 件）：结构化上游政策拒绝抢在失败响应/换家
			// 之前落表；普通 4xx/5xx 与客户端中断都不写。
			policyReplay.noteDenial(fwdErr, recordStatusCode, channel.ID, requestModel, policyReplaySample(auditSampleFromBodyCache(bc)))
			op.ChannelKeyRecordUse(usedKey, recordStatusCode, usedAt, 0)
			span.End(model.AttemptFailed, recordStatusCode, auditErrorMessage(fwdErr, attemptAuditSecrets(channel, usedKey.ChannelKey)...))
			breakerCounted := shouldRecordBreakerFailure(recordStatusCode, fwdErr)
			if !channel.DisableCircuitBreaker && breakerCounted {
				retryAfter, _ := retryAfterFromError(fwdErr)
				balancer.RecordRuntimeFailure(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, span.Duration(), retryAfter)
				balancer.RecordFailureWithStatus(channel.ID, usedKey.ID, item.ModelName, recordStatusCode)
				applyCircuitErrorRules(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, fwdErr)
			}

			// The upstream answered 2xx: it has already accepted (and will bill) the
			// video task, so failing over here would create a SECOND task and lose the
			// first one's id (recordVideoTaskOwner only runs on the success branch
			// above). The images and raw pass-through paths already refuse to fail over
			// once the upstream has answered; video creation is the same class of
			// money-costing, side-effecting operation. Fail here instead of silently
			// creating a duplicate.
			if statusCode >= 200 && statusCode < 300 {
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
			fallbackGroup = enrichGroupForSmartRouting(ctx, fallbackGroup, false)
			fallbackIter := balancer.NewIteratorWithSession(fallbackGroup, apiKeyID, requestModel, "", false)
			fallbackIter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
			metrics.debug.route("fallback", fallbackGroup, fallbackIter, false)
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
	// 视频创建是花钱的副作用，同样不吃「每候选一份预算」。
	if !gateRequeued && lastErr == nil && gateSkippedCount > 0 && !c.Writer.Written() {
		gateRequeued = true
		if balancer.ChannelGateWaitAnyOpen(ctx, gateSkippedChannels, balancer.ChannelGateQueueBudget(gateSkippedChannels), func() bool { return ctx.Err() != nil }) {
			iter = balancer.NewIteratorWithSession(group, apiKeyID, requestModel, "", false)
			iter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
			metrics.debug.route("gate-requeue", group, iter, false)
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
	publicStatus, publicCode := writeRawOpenAIHTTPError(c, finalErr, clientErrorScope{
		RequestModel: requestModel, Secrets: attemptSecrets, Terms: attemptTerms, RequestID: formatRelayRequestID(metrics.LogID),
	}, gateExhausted)
	metrics.setPublicError(publicStatus, publicCode)
	metrics.Save(ctx, false, finalErr, allAttempts)
}

// VideoPollHandler relays a poll (GET /v1/videos/:id) back to the exact
// channel+key that created the task, so it always hits the upstream account
// that owns it. Returns 404 when the id is unknown/expired or belongs to a
// different tenant (fail-closed).
func VideoPollHandler(c *gin.Context) {
	ctx := c.Request.Context()
	taskID := strings.TrimSpace(c.Param("id"))
	if taskID == "" {
		resp.Error(c, http.StatusBadRequest, "video task id required")
		return
	}

	entry, channel, channelKey, ok := videoTaskRelayTarget(c, ctx, taskID)
	if !ok {
		return
	}

	// 查询路径只认**记录下来的** kind。客户端可以用 /v1/videos/{id} 这个
	// 兼容别名去轮询一条在 /videos/edits 创建的任务，但它在上游仍然只存在于
	// /videos/edits/{id} 下面；反过来，存量任务（kind 为空）也不能因为客户端
	// 走了一个新子路径就被改送到新子路径上去。
	metrics := newRawProtocolRelayMetrics(c.GetInt("api_key_id"), c.GetInt("user_id"), c.GetString("request_ip"), entry.model, "videos_poll", c.Request.URL.Path)
	metrics.RequestUserAgent = c.Request.UserAgent() // 仅入站 UA 快照，供日志 / 用户页识别客户端
	// 调试模式：挂记录器（只读观察，关着时 ctx 原样）。
	ctx = metrics.enableDebugCapture(ctx, c.Request.Header)
	metrics.ActualModel = entry.model
	bindPassthroughIdentity(c, entry.requestModel, &metrics.passthroughIdentityEvidence)
	metrics.targetUpstream(channel, entry.channelKeyID, channelKey)

	// U4 §3：客户端触发的远端状态读取也是一次真实上游尝试，远端读取占一票。归属已按任务
	// 记录绑定到实际渠道/Key，票就记在这条渠道上；读没有模型输入 → TPM 估算 0。
	// 封口在 videoForward 紧贴真实 Do 处：上面任何本地构造失败都保持未封口，收尾的 Release
	// 退还预占（零用量）；真派发的失败只计这一次，breaker 判定不动（读路径本来就不记）。
	readTicket, gateReason := admitVideoReadTicket(ctx, channel)
	if gateReason != "" {
		metrics.Save(ctx, false, videoReadGateRejectedError(gateReason), nil)
		writeVideoReadGateRejected(c)
		return
	}
	defer readTicket.Release()

	statusCode, body, upstreamCT, fwdErr := videoForward(ctx, c, http.MethodGet, videoUpstreamPathForChannel(channel, entry.mediaKind, taskID, false), nil, entry.model, channel, channelKey, nil, readTicket)
	if fwdErr != nil {
		metrics.Save(ctx, false, fwdErr, nil)
		status, code, message := relayErrorResponse(fwdErr, attemptSecretValues(channel, channelKey)...)
		resp.ErrorWithCode(c, status, code, message)
		return
	}
	metrics.ResponseContent = "video task status"
	writeVideoResponse(c, statusCode, upstreamCT, body)
	metrics.Save(ctx, true, nil, nil)
}

// VideoContentHandler relays GET /v1/videos/<kind>/{id}/content：上游的成品
// 二进制（典型是 mp4）。
//
// 与查询共用同一套「归属查找 + 租户校验 + 渠道/key 解析」，区别只有两点：
// wantContent=true，以及响应体必须**流式**转发。绝不 ReadAll：
// videoResponseBodyLimit 是给几百字节 JSON 状态对象设的 8MB 上限，套在几十 MB
// 的视频上只会产出一个被截断的、放不出来的文件。
//
// 计费：取成品不计费（创建时已按次计过），但必须落一条 metrics.Save ——
// 否则用户拿不到成品时，库里连一条痕迹都查不到。
func VideoContentHandler(c *gin.Context) {
	ctx := c.Request.Context()
	taskID := strings.TrimSpace(c.Param("id"))
	if taskID == "" {
		resp.Error(c, http.StatusBadRequest, "video task id required")
		return
	}

	entry, channel, channelKey, ok := videoTaskRelayTarget(c, ctx, taskID)
	if !ok {
		return
	}

	metrics := newRawProtocolRelayMetrics(c.GetInt("api_key_id"), c.GetInt("user_id"), c.GetString("request_ip"), entry.model, "videos_content", c.Request.URL.Path)
	metrics.RequestUserAgent = c.Request.UserAgent() // 仅入站 UA 快照，供日志 / 用户页识别客户端
	// 调试模式：挂记录器（只读观察，关着时 ctx 原样）。
	ctx = metrics.enableDebugCapture(ctx, c.Request.Header)
	metrics.ActualModel = entry.model
	bindPassthroughIdentity(c, entry.requestModel, &metrics.passthroughIdentityEvidence)
	metrics.targetUpstream(channel, entry.channelKeyID, channelKey)

	// U4 §3：取成品同样是一次真实上游尝试（远端读取占一票，无模型输入 → TPM 0）。
	// 这是**有限并发下载**：票在响应头到达时仍持有，只有这条流真正收尾才释放——
	// 收尾点就是本函数的返回，它在 videoForwardContent 里的 defer Body.Close 之后
	// （正常读完、复制出错、客户端取消关流三种终态都走同一条路）。
	readTicket, gateReason := admitVideoReadTicket(ctx, channel)
	if gateReason != "" {
		metrics.Save(ctx, false, videoReadGateRejectedError(gateReason), nil)
		writeVideoReadGateRejected(c)
		return
	}
	defer readTicket.Release()

	statusCode, fwdErr := videoForwardContent(ctx, c, videoUpstreamPathForChannel(channel, entry.mediaKind, taskID, true), channel, channelKey, readTicket)
	if fwdErr != nil {
		metrics.Save(ctx, false, fwdErr, nil)
		status, code, message := relayErrorResponse(fwdErr, attemptSecretValues(channel, channelKey)...)
		resp.ErrorWithCode(c, status, code, message)
		return
	}
	metrics.OpaqueResponse = true
	metrics.ResponseContent = "video content streamed"
	metrics.Save(ctx, true, nil, nil)
	log.Debugf("video content streamed for task %s (upstream status %d)", taskID, statusCode)
}

// videoTaskRelayTarget 是「查询」与「取成品」共用的入口：两级归属查找
// （内存 → 库）、租户校验、渠道与 key 解析。任何一步失败都会写好响应
// （404 / 502）并返回 false，调用方直接 return。
//
// 抽成一处不是为了省几行：这两条路径里任何一处少了一条校验，就是越权取别人的
// 成品；复制两份的代码，第二份迟早会漏掉一条。
func videoTaskRelayTarget(c *gin.Context, ctx context.Context, taskID string) (videoTaskEntry, *model.Channel, string, bool) {
	// Two-level owner lookup: memory first (it also carries every alias id the
	// create returned), then the row. The row is what makes a poll survive a
	// restart; memory stays first because it is the record that was already
	// authoritative before the table existed, so an insert that failed (see
	// recordVideoTaskRow) cannot regress a task that memory can still serve.
	entry, ok := videoTaskOwner(taskID)
	if !ok {
		entry, ok = videoTaskOwnerFromDB(ctx, taskID)
	}
	// The tenant check is applied to BOTH sources: a row on disk is not a licence
	// to poll someone else's task. Fail-closed 404, same as an unknown id.
	if !ok || !taskOwnerMatchesRequest(c, entry.ownerTokenID, entry.ownerUserID) {
		resp.Error(c, http.StatusNotFound, "unknown or expired video task; create the task again")
		return videoTaskEntry{}, nil, "", false
	}

	channel, err := op.ChannelGet(entry.channelID, ctx)
	if err != nil {
		resp.Error(c, http.StatusBadGateway, "video task channel unavailable")
		return videoTaskEntry{}, nil, "", false
	}
	channelKey, ok := videoChannelKeyByID(channel, entry.channelKeyID)
	if !ok {
		resp.Error(c, http.StatusBadGateway, "video task channel key unavailable")
		return videoTaskEntry{}, nil, "", false
	}
	return entry, channel, channelKey, true
}

// gateTicketOf 取「可选票」参数里的那一张：videoForward / videoForwardContent /
// midjourneyForward 是多条路径共用的转发 helper，所以票做成可选参数；不传等价于 nil，
// sealGateAdmissionBeforeSend 与 GateAdmission.Seal 本身都 nil 安全。
//
// U4 §3 之后视频的三条远端读取（客户端状态查询、客户端取成品、后台轮询）都自己带票；
// 只查本地库的入口（如 listVideoTasks）从头到尾不取票，也就不传。
func gateTicketOf(gate []*balancer.GateAdmission) *balancer.GateAdmission {
	if len(gate) == 0 {
		return nil
	}
	return gate[0]
}

// admitVideoReadTicket 为一次**远端读取**（客户端触发的状态/成品查询、后台轮询）占一张渠道闸门票。
//
// 为什么读也要票：feat/rpm-tpm 的计数单位是「实际出站尝试」，而视频状态查询与取成品此前完全
// 不进闸——上游真实看到的读取频率比本地计数高，渠道 RPM/并发上限对这条路径是失真的。
// 归属已经按任务记录绑定到实际渠道/Key（videoTaskRelayTarget / VideoTaskPollStatus），票就记在
// 这条渠道上；读取没有入站模型输入，TPM 估算恒为 0。
//
// maxWait=0：读路径没有候选轮换，占不到就各走各的终态（客户端 429、后台延后一轮），绝不在
// handler 里排队——一个慢渠道会把所有在途任务的查询一起拖成阻塞点。
// 返回的 reason 非空表示这张票没拿到（一个字节都没发上游）；ticket 非 nil 时调用方负责 Release。
func admitVideoReadTicket(ctx context.Context, channel *model.Channel) (*balancer.GateAdmission, string) {
	if channel == nil || channel.ID <= 0 {
		return nil, ""
	}
	return balancer.AdmitChannelGate(ctx, channel.ID, channel.MaxConcurrent, channel.RPMLimit, channel.TPMLimit, 0, 0, func() bool {
		return ctx != nil && ctx.Err() != nil
	})
}

// videoReadGateRejectedError 把「读路径在本地闸门被拒」说成一条错误：上游一个字节也没收到。
//
// 两个消费者对它的处理刻意不同，但都沿用各自原有的语义：客户端路径落一条失败日志后回
// 429（见 writeVideoReadGateRejected）；后台轮询把它当可恢复错误，本轮跳过、下一轮再问，
// 绝不把一条健康任务判失败。
func videoReadGateRejectedError(gateReason string) error {
	return fmt.Errorf("channel gate: video read rejected (%s), no upstream read was sent", gateReason)
}

// writeVideoReadGateRejected 写视频读路径的闸门终态：与视频创建「整轮候选全被拒」同一条
// 客户端错误协议（429 channel_rate_limited + 固定 Retry-After），客户端只需按同一个码重试。
func writeVideoReadGateRejected(c *gin.Context) {
	c.Header("Retry-After", strconv.Itoa(channelRateLimitedRetryAfterSeconds))
	resp.ErrorWithCode(c, http.StatusTooManyRequests, channelRateLimitedCode, channelRateLimitedMessage)
}

// videoForward builds and sends a single upstream request (POST create or GET
// poll), buffering the small JSON response so the caller can inspect it (to
// record task ownership) before writing it downstream. It reuses the shared
// image/raw helpers for auth headers and the channel HTTP client.
// bodyLog 非 nil 时（视频创建）记录真实出站请求体快照；轮询是无 body 的 GET，传 nil。
// gate 是最多一张的渠道闸门票：视频创建与客户端状态查询都把调用方持有的票传进来，
// 封口点就在这里、紧贴真实 Do（sealGateAdmissionBeforeSend）。U4 §3 之后已没有「远端读取
// 不带票」的调用点；参数仍保持可选（不传等价于 nil），只查本地库的路径与单测不需要造票。
func videoForward(ctx context.Context, c *gin.Context, method, upstreamPath string, payload map[string]any, actualModel string, channel *model.Channel, channelKey string, bodyLog *upstreamBodyLog, gate ...*balancer.GateAdmission) (int, []byte, string, error) {
	targetURL, err := openAIUpstreamURL(channel, upstreamPath)
	if err != nil {
		return 0, nil, "", fmt.Errorf("failed to build video url: %w", err)
	}
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		return 0, nil, "", fmt.Errorf("failed to parse video url: %w", err)
	}
	mergeRequestQuery(parsedURL, c.Request.URL.Query())

	var bodyReader io.Reader
	contentType := ""
	if method == http.MethodPost && payload != nil {
		attemptPayload := make(map[string]any, len(payload)+1)
		for k, v := range payload {
			attemptPayload[k] = v
		}
		attemptPayload["model"] = actualModel
		b, merr := json.Marshal(attemptPayload)
		if merr != nil {
			return 0, nil, "", fmt.Errorf("failed to marshal video payload: %w", merr)
		}
		bodyReader = bytes.NewReader(b)
		contentType = "application/json"
	}

	req, err := http.NewRequestWithContext(ctx, method, parsedURL.String(), bodyReader)
	if err != nil {
		return 0, nil, "", fmt.Errorf("failed to create video request: %w", err)
	}
	// 真实出站请求体快照（开关关闭时不读 body）。只有带 JSON body 的创建请求有东西可拍。
	if bodyReader != nil {
		if err := captureOutboundJSONBody(req, bodyLog); err != nil {
			return 0, nil, "", err
		}
	}
	copyHeadersToUpstream(req, c, channel, channelKey, contentType, false)

	httpClient, err := helper.ChannelHttpClient(channel)
	if err != nil {
		return 0, nil, "", err
	}
	debugCall := debugBegin(req)
	// 字节出门口：上游 URL/查询参数、body、头、HTTP client 全部构造成功，下面这一下就是
	// 真实 Do。封口后 RPM/TPM 名额不退（feat/rpm-tpm：上游 4xx/5xx/超时都算一次上游尝试）；
	// 上面任何构造失败都在封口之前返回，票留在未封口，调用方的 Release 退还预占。
	sealGateAdmissionBeforeSend(gateTicketOf(gate), req)
	respUp, err := helper.DoPreserveMethodRedirect(httpClient, req)
	debugCall.end(req, respUp, err)
	if err != nil {
		return 0, nil, "", fmt.Errorf("failed to send video request: %w", err)
	}
	defer respUp.Body.Close()

	upstreamCT := respUp.Header.Get("Content-Type")
	if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(respUp.Body, upstreamErrorBodyLimit))
		debugCall.errorBody(b)
		return respUp.StatusCode, nil, upstreamCT, newUpstreamError(respUp.StatusCode, b)
	}
	body, err := io.ReadAll(io.LimitReader(respUp.Body, videoResponseBodyLimit))
	if err != nil {
		return respUp.StatusCode, nil, upstreamCT, fmt.Errorf("failed to read video response: %w", err)
	}
	return respUp.StatusCode, body, upstreamCT, nil
}

func writeVideoResponse(c *gin.Context, statusCode int, contentType string, body []byte) {
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/json"
	}
	if identity, enabled := passthroughIdentityFor(c); enabled && identityJSONContentType(contentType) {
		var err error
		body, err = rewriteIdentityJSON(body, identity)
		if err != nil {
			resp.Error(c, http.StatusBadGateway, "invalid upstream task response")
			return
		}
	}
	c.Data(statusCode, safeDownstreamContentType(contentType), body)
}

// videoForwardContent 是取成品专用的上游请求：状态码、Content-Type 和响应体
// 原样透传，body 用 io.Copy 流式转发。
//
// 为什么不复用 videoForward：那条路径为了解析 task id 会把响应读进内存，并套上
// videoResponseBodyLimit（8MB 的 JSON 上限）。视频成品套上去只有一个结果 ——
// 一份被截断的、放不出来的 mp4。
//
// 返回的 error 只在「还没向客户端写过任何字节」时出现：非 2xx 的错误体在这里
// 被读成 upstream error（与查询路径一致）；2xx 之后的读写错误只能记日志，
// 不能再回头改响应头。
//
// gate 是最多一张的渠道闸门票（取成品 = 一次远端读取，U4 §3）：票由 handler 持有并在
// 整个流期间不释放，这里只负责在真实 Do 之前封口（sealGateAdmissionBeforeSend）。
func videoForwardContent(ctx context.Context, c *gin.Context, upstreamPath string, channel *model.Channel, channelKey string, gate ...*balancer.GateAdmission) (int, error) {
	if channel == nil {
		return 0, fmt.Errorf("video content: channel is nil")
	}
	targetURL, err := openAIUpstreamURL(channel, upstreamPath)
	if err != nil {
		return 0, fmt.Errorf("failed to build video content url: %w", err)
	}
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		return 0, fmt.Errorf("failed to parse video content url: %w", err)
	}
	mergeRequestQuery(parsedURL, c.Request.URL.Query())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return 0, fmt.Errorf("failed to create video content request: %w", err)
	}
	copyHeadersToUpstream(req, c, channel, channelKey, "", false)
	// 成品是二进制，不是 JSON：客户端没带 Accept 时不能像查询那样默认要
	// application/json，否则一部分上游会按 Accept 回一个 JSON 错误体当成品。
	if strings.TrimSpace(c.Request.Header.Get("Accept")) == "" {
		req.Header.Set("Accept", "*/*")
	}

	httpClient, err := helper.ChannelHttpClient(channel)
	if err != nil {
		return 0, err
	}
	debugCall := debugBegin(req)
	// 字节出门口（同 videoForward）：URL/头/HTTP client 全部构造成功，下面这一下就是真实 Do。
	// 封口之后 RPM 名额不退；上面任何构造失败都在封口之前返回，票留在未封口，handler 收尾的
	// Release 按 seq 退还预占（构造失败零用量）。
	sealGateAdmissionBeforeSend(gateTicketOf(gate), req)
	respUp, err := helper.DoPreserveMethodRedirect(httpClient, req)
	debugCall.end(req, respUp, err)
	if err != nil {
		return 0, fmt.Errorf("failed to send video content request: %w", err)
	}
	defer respUp.Body.Close()

	if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(respUp.Body, upstreamErrorBodyLimit))
		debugCall.errorBody(b)
		return respUp.StatusCode, newUpstreamError(respUp.StatusCode, b)
	}

	if identityJSONContentType(respUp.Header.Get("Content-Type")) && respUp.Header.Get("Content-Type") != "" {
		_, _, err := proxyNonStream(c, respUp)
		return respUp.StatusCode, err
	}
	contentType := strings.TrimSpace(respUp.Header.Get("Content-Type"))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	c.Header("Content-Type", contentType)
	c.Status(respUp.StatusCode)
	if _, cerr := io.Copy(c.Writer, respUp.Body); cerr != nil {
		// 响应头已经发出去了，这里只能留痕：客户端拿到的是一份不完整的流。
		log.Warnf("video content stream aborted (upstream status %d): %v", respUp.StatusCode, cerr)
	}
	return respUp.StatusCode, nil
}

// extractVideoTaskIDs pulls every id the upstream returned (task_id / video_id /
// id) so the poll can look up ownership regardless of which id the client keeps.
// applyVideoCallCost 给一次成功的视频创建计入「按次」费用。
//
// 为什么按次而不是按 token：视频上游的创建响应只回 task_id / id，**没有任何
// token 用量字段**（见 extractVideoTaskIDs 解析的字段）。所以按 Input/Output
// 单价算出来的成本恒为 0。上游真正的计价单位是"生成一条片子"，按次才能对上。
//
// 定价从模型价格行的 PerCall 取（管理员可配，见 model.LLMPrice.PerCall）：
//   - PerCall 为 0（默认）→ 不收费，行为与改动前完全一致，不会突然改账单。
//   - PerCall > 0 → 每次成功创建收这么多，乘上访问计划的倍率。
//
// 走 AccessPlan 的倍率是刻意的：同一个模型对不同用户组可能有不同折扣，
// 视频不该绕过这套规则自成一套。
func applyVideoCallCost(metrics *rawProtocolRelayMetrics, actualModel string) {
	if metrics == nil {
		return
	}
	modelPrice := price.GetLLMPrice(actualModel)
	if modelPrice == nil || modelPrice.PerCall <= 0 {
		// 没配按次单价：保持"不计费"的既有行为，但留下可观测痕迹，
		// 让"这个模型在收费却算不出钱"这件事能被发现，而不是静默漏计。
		log.Warnf("video call cost: model %q has no per_call price, billing 0 for this request "+
			"(configure per_call on the model price to bill video generation)", actualModel)
		return
	}
	snapshot := metrics.currentBillingSnapshot(actualModel)
	multiplier := snapshot.FinalMultiplier
	if multiplier <= 0 {
		multiplier = 1
	}
	metrics.BillingSnapshot = snapshot
	metrics.Stats.OutputCost = modelPrice.PerCall * multiplier
}

func extractVideoTaskIDs(body []byte) []string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil
	}
	var ids []string
	seen := make(map[string]bool)
	for _, key := range []string{"task_id", "video_id", "id"} {
		v, ok := m[key].(string)
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		ids = append(ids, v)
	}
	return ids
}

func videoChannelKeyByID(channel *model.Channel, keyID int) (string, bool) {
	for _, k := range channel.GetAvailableChannelKeys() {
		if k.ID == keyID {
			return k.ChannelKey, true
		}
	}
	return "", false
}

func buildVideoResponseNote(ids []string) string {
	if len(ids) == 0 {
		return "video task created"
	}
	return "video task created: " + strings.Join(ids, ",")
}

// recordVideoTaskRow persists the ownership of a freshly created video task.
//
// Why dual write (memory + DB) instead of DB only: see recordVideoTaskOwner's map
// — before this change the in-memory map was the ONLY owner record, so deleting it
// in the same change that introduces the DB path would remove the sole fallback the
// moment an insert fails (DB busy, migration not run, sqlite locked). The poll
// handler reads memory first and the row second, so a failed insert degrades to
// exactly the pre-change behaviour instead of turning a created task into an
// unreachable one.
//
// Why ONE row per create rather than one row per extracted id: extractVideoTaskIDs
// returns the aliases of a single upstream task (task_id / video_id / id of the same
// create response). A row per alias would make the background poller issue one paid
// upstream GET plus one status write per alias for the same task, and could leave the
// aliases in contradictory terminal states. The alias -> owner path that already
// exists (the in-memory map, every alias recorded for defaultVideoTaskTTL) keeps
// working for the process lifetime; the row covers what memory cannot: a restart.
func recordVideoTaskRow(ctx context.Context, ids []string, channelID, channelKeyID int, modelName string, ownerTokenID, ownerUserID int, mediaKind string, requestBody map[string]any, requestUserAgent ...string) {
	if channelID == 0 || channelKeyID == 0 || len(ids) == 0 {
		return
	}
	upstreamID := strings.TrimSpace(ids[0])
	if upstreamID == "" {
		return
	}

	existing, err := op.VideoTaskGetByUpstreamID(ctx, upstreamID)
	if err != nil {
		log.Warnf("video task row lookup before insert failed (task %s): %v", upstreamID, err)
		return
	}
	if existing != nil {
		// An idempotent upstream (or a retried create that reused the id) must not
		// produce a second row: the poller would then poll the same task twice.
		return
	}
	var requestData json.RawMessage
	if requestBody != nil {
		if b, merr := json.Marshal(requestBody); merr == nil {
			requestData = b
		} else {
			log.Warnf("video task request data marshal failed (task %s): %v", upstreamID, merr)
		}
	}

	requestModel, _ := requestBody["model"].(string)
	task := &model.VideoTask{
		RequestModel:   requestModel,
		UpstreamTaskID: upstreamID,
		ChannelID:      channelID,
		ChannelKeyID:   channelKeyID,
		Model:          modelName,
		OwnerTokenID:   ownerTokenID,
		OwnerUserID:    ownerUserID,
		Status:         model.VideoTaskSubmitted,
		MediaKind:      mediaKind,
		SubmitTime:     time.Now().Unix(),
		RequestData:    requestData,
	}
	task.RequestUserAgent = truncateUserAgentForLog(firstNonEmpty(requestUserAgent...)) // 仅入站 UA 快照（512 rune 截断）
	if err := op.VideoTaskCreate(ctx, task); err != nil {
		// The upstream already accepted (and will bill) this task and the client is
		// about to receive its id: a persistence hiccup must be logged, not surfaced
		// as a failed create. Memory still owns the poll for this process.
		log.Warnf("video task persist failed (task %s, channel %d): %v", upstreamID, channelID, err)
	}
}

// videoTaskOwnerFromDB is the second level of the poll's owner lookup: the row is
// what survives a restart, when the in-memory map is empty.
//
// A miss AND a lookup error both return false, i.e. the caller answers 404: an
// unreadable ownership store must never become an open door.
func videoTaskOwnerFromDB(ctx context.Context, taskID string) (videoTaskEntry, bool) {
	task, err := op.VideoTaskGetByUpstreamID(ctx, taskID)
	if err != nil {
		log.Warnf("video task owner lookup failed (task %s): %v", taskID, err)
		return videoTaskEntry{}, false
	}
	if task == nil || task.ChannelID == 0 || task.ChannelKeyID == 0 {
		return videoTaskEntry{}, false
	}
	// expiresAt stays zero on purpose: the row has no TTL. Where the memory map
	// forgets a task after defaultVideoTaskTTL, the row lives until the task reaches
	// a terminal state, and a task the upstream no longer knows simply answers with
	// the upstream's own response instead of a locally invented expiry.
	return videoTaskEntry{
		channelID:    task.ChannelID,
		channelKeyID: task.ChannelKeyID,
		model:        task.Model,
		requestModel: task.RequestModel,
		ownerTokenID: task.OwnerTokenID,
		ownerUserID:  task.OwnerUserID,
		// 库里的这一列就是「重启后查询该走哪个子路径」的唯一依据；存量行为空串，
		// 正好回到 /v1/videos 的老行为。
		mediaKind: task.MediaKind,
	}, true
}

// VideoTaskPollStatus is the background poller's GET /v1/videos/{upstreamTaskID}.
//
// It lives in this package, not in internal/task, because every decision about the
// OUTBOUND identity of a video call (URL join, channel HTTP client, channel
// CustomHeader, generic UA) is made here for videoForward; a second copy of that
// logic in the poller would drift silently and put a differently-shaped request on
// the wire. The background poll has no inbound *gin.Context, so the client-mirrored
// headers videoForward copies are absent by construction — the identity is the
// channel plus its key, exactly the fields videoForward would set anyway
// (Authorization from the key, channel CustomHeader, generic UA).
//
// statusCode is returned even alongside an error so the caller can tell "the
// upstream no longer knows this task" (404 → terminal) from "try again next round"
// (5xx / network / TLS).
//
// mediaKind 是这一行创建时用的子路径（model.VideoTask.MediaKind）：后台轮询
// 和前台轮询一样，必须回到任务真正所在的子路径，否则一条 edits 任务会在第一轮
// 就被上游 404 判死。空串 = 兼容别名 /v1/videos，也是存量行的零值。
//
// U4 §3：后台轮询是一次**远端读取**，同样占一张渠道闸门票。渠道就是任务行上记录的
// 归属渠道（调用方按 channel/key 绑定），读没有模型输入 → TPM 估算 0。占不到票时
// 返回可恢复错误（statusCode 0），调用方本轮跳过、下一轮再问，绝不把任务判失败；
// 票在真实 Do 之前封口，本次响应收尾（body Close）之后才还并发位。
func VideoTaskPollStatus(ctx context.Context, channel *model.Channel, channelKey, upstreamTaskID, mediaKind string) (int, []byte, error) {
	if channel == nil {
		return 0, nil, fmt.Errorf("video poll: channel is nil")
	}
	if strings.TrimSpace(channelKey) == "" {
		return 0, nil, fmt.Errorf("video poll: channel key is empty")
	}
	if strings.TrimSpace(upstreamTaskID) == "" {
		return 0, nil, fmt.Errorf("video poll: upstream task id is empty")
	}

	targetURL, err := openAIUpstreamURL(channel, videoUpstreamPathForChannel(channel, mediaKind, upstreamTaskID, false))
	if err != nil {
		return 0, nil, fmt.Errorf("failed to build video poll url: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to create video poll request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+channelKey)
	if len(channel.CustomHeader) > 0 {
		for _, h := range channel.CustomHeader {
			req.Header.Set(h.HeaderKey, h.HeaderValue)
		}
	}
	setHeaderIfMissing(req.Header, "User-Agent", genericUAForChannel(channel))

	httpClient, err := helper.ChannelHttpClient(channel)
	if err != nil {
		return 0, nil, err
	}
	// 闸门票：归属渠道 + 这一行的 Key（调用方已经按任务行解析完），TPM 估算 0。
	// 占不到不是任务失败——返回可恢复错误，让 video_poll 走「本轮跳过、下一轮再试」那条路
	// （statusCode 0 不是 404，不会被当成上游不认这条任务的终态）。
	// defer 顺序刻意如此：Release 先注册、Body.Close 后注册，LIFO 让这次读取彻底收尾
	// （读完 / 错误体 / 超时关流）之后才还并发位。
	readTicket, gateReason := admitVideoReadTicket(ctx, channel)
	if gateReason != "" {
		return 0, nil, videoReadGateRejectedError(gateReason)
	}
	defer readTicket.Release()

	// 字节出门口：URL/头/HTTP client 全部构造成功，下面这一下就是真实 Do。封口之后名额不退
	// （真派发的一次读取计一次）；上面任何构造失败都在封口之前返回，预占由 Release 退还。
	sealGateAdmissionBeforeSend(readTicket, req)
	respUp, err := helper.DoPreserveMethodRedirect(httpClient, req)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to send video poll request: %w", err)
	}
	defer respUp.Body.Close()

	if respUp.StatusCode < 200 || respUp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(respUp.Body, upstreamErrorBodyLimit))
		return respUp.StatusCode, nil, newUpstreamError(respUp.StatusCode, b)
	}
	body, err := io.ReadAll(io.LimitReader(respUp.Body, videoResponseBodyLimit))
	if err != nil {
		return respUp.StatusCode, nil, fmt.Errorf("failed to read video poll response: %w", err)
	}
	return respUp.StatusCode, body, nil
}
