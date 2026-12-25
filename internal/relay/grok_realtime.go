package relay

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// xAI（Grok）实时语音 WebSocket 中转：GET /v1/realtime?model=…（WebSocket 升级）。
//
// 形态照两个参考项目拼起来：
//   - 路由 / 握手 / 先拨上游再接受客户端：sub2api handler/grok_audio.go GrokRealtime
//     （"Keep the HTTP response uncommitted while selecting and probing an account"）。
//     这样上游 401/429/5xx 都还是普通 HTTP 错误，能像其它 raw 端点一样换 key / 换渠道，
//     客户端也拿到正常的 JSON 错误而不是一条莫名其妙断掉的 WebSocket。
//   - 双向泵 + 从 response.done 累计 usage：new-api relay/channel/openai/relay_realtime.go。
//   - 浏览器把 key 放在子协议里：new-api middleware/auth.go apiKeyFromWebSocketSubprotocol
//     （openai-insecure-api-key.<key>），以及 xAI 文档的 xai-client-secret.<token>。
//     这部分在 middleware.APIKeyAuth 里做，这里只负责回一个客户端提出过的子协议。
//
// 计费（两种口径二选一，不叠加）：
//   - 模型价格行 per_call > 0：按**会话分钟数**计费（per_call 在这个端点上就是"每分钟单价"），
//     与 xAI 官方计价（Speech to Speech $0.08/min）和 sub2api grokRealtimeBillingResult
//     （elapsed.Minutes()，且只在会话里真的出现过音频时计）一致。
//   - per_call = 0：按上游 response.done 里的 usage token 用 Input/Output/CacheRead 单价计
//     （new-api 口径）。两种都没配 → 0 元并留警告，与其它 raw 端点一致。
//   - 会话进行中分段扣费，余额 / key 花费上限不够下一份就发 error 事件并 1008 断开（"用完断开"），
//     收尾只补差，见 grok_realtime_billing.go。
//
// 出站：自带 gorilla/websocket 拨号器，只沿用渠道的代理选择（helper.ChannelProxyURL）、
// 渠道 key、渠道自定义头与统一的非 CLI UA。不碰 cloak / shape / TLS 面容代码，也不带任何
// CLI 身份 —— 这不是 codex/claude 协议。

const (
	// GrokRealtimeDefaultModel 是 ?model= 缺省时用来选渠道、计费、并写给上游的模型名，
	// 与 xAI 文档和 sub2api 的缺省一致。
	GrokRealtimeDefaultModel = "grok-voice-latest"

	// grokRealtimeProtocol 是日志里的端点名。与 /v1/tts、/v1/stt 的 audio_tts / audio_stt 同一前缀，
	// 日志页现有的 "audio" 端点筛选（按 <family>_<variant> 匹配）直接就能筛到，不用改前端。
	grokRealtimeProtocol = "audio_realtime"
	// grokRealtimeDialTimeout 只约束"拨上游 + 握手"，建立后的会话不受它影响。
	// 取值同 sub2api service.DefaultGrokRealtimeDialTimeout。
	grokRealtimeDialTimeout = 12 * time.Second
	// grokRealtimeReadLimit 单条消息上限。音频以 base64 放在 JSON 里，100ms 一块，
	// 正常远小于这个值；设上限只是防一端塞超大帧把进程内存打爆。
	grokRealtimeReadLimit  = 16 << 20
	grokRealtimeCloseGrace = time.Second
)

// grokRealtimeDialer 可在测试里替换（例如注入 NetDialContext）。生产用默认值。
var grokRealtimeDialer = func(proxyURL *url.URL) *websocket.Dialer {
	d := &websocket.Dialer{
		HandshakeTimeout:  grokRealtimeDialTimeout,
		ReadBufferSize:    32 << 10,
		WriteBufferSize:   32 << 10,
		EnableCompression: false,
	}
	if proxyURL != nil {
		d.Proxy = http.ProxyURL(proxyURL)
	}
	return d
}

// IsWebSocketUpgradeRequest 判断是否是 WebSocket 升级请求（Connection: upgrade + Upgrade: websocket）。
func IsWebSocketUpgradeRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	return headerHasToken(r.Header, "Connection", "upgrade") && headerHasToken(r.Header, "Upgrade", "websocket")
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// GrokRealtimeHandler 处理 GET /v1/realtime。
//
// 风控审查（next-1129b）不接这里，理由：这是 WebSocket 升级请求，**客户端正文根本不在
// HTTP body 里**（body 为空，对话内容都在升级后的双向 WS 帧里）。24KB 取样拿到的永远
// 是空样本，接上去只会造出「全局=全审」的假象（永远 pass）并白花一笔决策调用。真要审
// realtime 内容得在帧级拦截并自行拼接样本，那是另一件事（见 request_audit_hook.go 的
// 入口清单）。任务状态查询/内容下载类端点（videos poll/content、image task get、MJ task
// fetch）同属“不扫正文”的一类。
func GrokRealtimeHandler(c *gin.Context) {
	if !IsWebSocketUpgradeRequest(c.Request) {
		resp.ErrorWithCode(c, http.StatusUpgradeRequired, "websocket_upgrade_required", "WebSocket upgrade required (Upgrade: websocket)")
		return
	}
	ctx := c.Request.Context()
	apiKeyID := c.GetInt("api_key_id")
	userID := c.GetInt("user_id")

	quotaEnabled, quotaErr := op.UserQuotaEnabled(ctx, userID)
	if quotaErr != nil {
		resp.Error(c, http.StatusInternalServerError, "failed to read user quota policy")
		return
	}
	if quotaEnabled {
		resp.ErrorWithCode(c, http.StatusPaymentRequired, "user_quota_realtime_unavailable", op.ErrUserQuotaRealtime.Error())
		return
	}
	requestModel := strings.TrimSpace(c.Query("model"))
	if requestModel == "" {
		requestModel = GrokRealtimeDefaultModel
	}
	if !op.IsModelSupported(strings.TrimSpace(c.GetString("supported_models")), requestModel) {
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
	group := enrichGroupForSmartRouting(ctx, routeResult.Group, true)
	clientSession := deriveClientSessionInfo(c.Request.Header, nil)
	stickyEnabled := routeStickyEnabled(group.Mode, clientSession.Source)
	iter := balancer.NewIteratorWithSession(group, apiKeyID, requestModel, clientSession.Key, stickyEnabled)
	if iter.Len() == 0 {
		resp.Error(c, http.StatusServiceUnavailable, "no available channel")
		return
	}

	metrics := newRawProtocolRelayMetrics(apiKeyID, userID, c.GetString("request_ip"), requestModel, grokRealtimeProtocol, c.Request.URL.Path)
	metrics.RequestUserAgent = c.Request.UserAgent()
	metrics.SetAccessPlan(routeResult.AccessPlan, routeResult.AccessRouteRule, routeResult.AccessRouteUsed)
	metrics.SetClientSession(clientSession)
	metrics.RequestContent = grokRealtimeRequestLog(requestModel, c.Request.URL.Query())

	// 用完断开（见 grok_realtime_billing.go）：升级前先看够不够第一份，不够直接回 HTTP 错误。
	if cut := grokRealtimePreflight(c, metrics, requestModel); cut != nil {
		log.Infof("realtime rejected before connect: %s", cut.Detail)
		resp.ErrorWithCode(c, grokRealtimePreflightStatus(cut), cut.Code, cut.Message)
		return
	}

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
		if ctx.Err() != nil {
			metrics.Save(ctx, false, context.Canceled, append(allAttempts, iter.Attempts()...))
			return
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
		if !grokRealtimeAllowsChannel(channel.Type) {
			iter.Skip(channel.ID, 0, channel.Name, fmt.Sprintf("unsupported channel type for realtime: %d", channel.Type))
			continue
		}
		item.ModelName = wireModelForItem(channel, item)
		attemptTerms = appendAttemptTerms(attemptTerms, channel, requestModel, item.ModelName)
		iter.RemapCurrentModel(item.ModelName)
		availableKeys := channel.GetAvailableChannelKeys()
		if len(availableKeys) == 0 {
			iter.Skip(channel.ID, 0, channel.Name, "no available key")
			continue
		}
		availableKeys = balancer.PrioritizeChannelKeysByHealth(availableKeys, channel.ID, item.ModelName, iter.StickyKeyIDForCurrentChannel(channel.ID))

		for _, usedKey := range availableKeys {
			attemptSecrets = append(attemptSecrets, attemptSecretValues(channel, usedKey.ChannelKey)...)
			metrics.failureSecrets = attemptAuditSecrets(channel, usedKey.ChannelKey)
			if !channel.DisableCircuitBreaker && iter.SkipCircuitBreak(channel.ID, usedKey.ID, channel.Name) {
				continue
			}

			// 渠道级硬限流闸门（见 balancer/channel_gate.go）：真正发往上游之前，先原子地占住本渠道的
			// 「并发位 + RPM 名额」。占不到就不是失败，是「此刻发不出去」——不碰熔断/健康分/失败统计，
			// 只记一条 skipped 审计。闸门只按渠道计数，同渠道剩下的 key 命中的是同一道闸，直接换渠道。
			// maxWait=0：占不到位立即退，整轮排队在收尾统一做（绝不在单个候选内各等 3s）。
			releaseGate, gateReason := balancer.AdmitChannelGate(ctx, channel.ID, channel.MaxConcurrent, channel.RPMLimit, channel.TPMLimit, estInputTokensForBodyBytes(c.Request.ContentLength), 0, func() bool { return ctx.Err() != nil })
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
			finishRuntime := balancer.BeginRuntimeAttempt(channel.ID, usedKey.ID, item.ModelName)
			// 闸门位与在途位包成同一个幂等收尾：本文件在每个出口都显式调一次它。
			finishRuntimeAttempt := func() {
				finishRuntime()
				if releaseGate != nil {
					releaseGate.Release()
				}
			}
			// 兜底：panic 会绕过上面那些显式调用。两个闭包都幂等，正常路径上这一行是空操作；
			// 不挂它的话，一次 panic 会把渠道的并发位永久占死（比在途计数漏减严重得多）。
			defer finishRuntimeAttempt()
			// 封口不在这里拍板：票随这次握手交给 dialGrokRealtimeUpstream，由它在握手 URL/查询参数、
			// 鉴权与自定义头、代理、拨号超时全部构造成功、紧贴真实 DialContext 之前封口（构造失败
			// ＝零业务出站，下面的 finishRuntimeAttempt → Release 按 seq 退还 RPM/TPM 预占）。
			// 一条上游握手一票：业务帧共用这张会话票，并发位在会话收尾统一归还（连上即成功口径）。
			upstream, statusCode, dialErr := dialGrokRealtimeUpstream(ctx, c, channel, usedKey.ChannelKey, item.ModelName, releaseGate)
			if dialErr != nil {
				finishRuntimeAttempt()
				usedAt := time.Now().Unix()
				recordStatusCode := attemptStatusCode(statusCode, dialErr)
				op.ChannelKeyRecordUse(usedKey, recordStatusCode, usedAt, 0)
				span.End(model.AttemptFailed, recordStatusCode, auditErrorMessage(dialErr, attemptAuditSecrets(channel, usedKey.ChannelKey)...))
				breakerCounted := shouldRecordBreakerFailure(recordStatusCode, dialErr)
				if !channel.DisableCircuitBreaker && breakerCounted {
					retryAfter, _ := retryAfterFromError(dialErr)
					balancer.RecordRuntimeFailure(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, span.Duration(), retryAfter)
					balancer.RecordFailureWithStatus(channel.ID, usedKey.ID, item.ModelName, recordStatusCode)
					applyCircuitErrorRules(channel.ID, usedKey.ID, item.ModelName, recordStatusCode, dialErr)
				}
				log.Warnf("realtime upstream dial failed: channel=%s model=%s status=%d err=%v", channel.Name, item.ModelName, recordStatusCode, dialErr)
				lastErr = fmt.Errorf("channel %s failed: %w", channel.Name, dialErr)
				if !shouldTryNextChannelKey(recordStatusCode) {
					break
				}
				continue
			}

			// 上游握手成功，才接受客户端升级。
			// balancer/channel_gate.go）——websocket 会话可能拖很久，等会话结束再记
			// 会把并发/限流口径整个推后；连上即成功。
			clientConn, upErr := grokRealtimeUpgrader(c.Request).Upgrade(c.Writer, c.Request, nil)
			if upErr != nil {
				// Upgrade 失败时 gorilla 已经写了 HTTP 错误。这不是上游的错，不记熔断。
				finishRuntimeAttempt()
				_ = upstream.Close()
				span.End(model.AttemptFailed, http.StatusBadRequest, "client websocket upgrade failed")
				metrics.Save(ctx, false, fmt.Errorf("client websocket upgrade failed: %w", upErr), append(allAttempts, iter.Attempts()...))
				return
			}

			biller := newGrokRealtimeBiller(c, metrics, item.ModelName)
			session := runGrokRealtimeSession(ctx, clientConn, upstream, metrics, biller, channel.ID)
			finishRuntimeAttempt()
			usedAt := time.Now().Unix()

			// 请求次数限制（用户×方案）的成功位：WebSocket 的 101 只是握手 —— 头已写 101 不等于
			// 会话成功，所以握手本身不结算，会话正常终态才记成功；服务端 cutoff（余额/上限用完）、
			// 异常关闭码、传输错误一律按未完成归还（只释放在途位）。
			// 这一句必须排在下面 metrics.Save 之前：Save 会按它自己的 success 结算，要先说清真实终态。
			middleware.RequestLimitSettleTerminalOf(c, session.requestLimitSuccessTerminal())

			metrics.ActualModel = item.ModelName
			applyGrokRealtimeCost(metrics, item.ModelName, session)
			metrics.ResponseContent = session.logContent()
			// 中途已经扣掉的部分，收尾只补差（rawProtocolRelayMetrics.Save）。
			metrics.PreCharged = biller.Charged()

			costDelta := metrics.Stats.InputCost + metrics.Stats.OutputCost
			op.ChannelKeyRecordUse(usedKey, http.StatusSwitchingProtocols, usedAt, costDelta)
			span.End(model.AttemptSuccess, http.StatusSwitchingProtocols, "")
			balancer.RecordRuntimeSuccess(channel.ID, usedKey.ID, item.ModelName, balancer.AttemptRuntimeMetrics{
				Duration:     span.Duration(),
				FirstToken:   firstTokenDurationSince(metrics.FirstToken, span.StartedAt()),
				OutputTokens: metrics.Stats.OutputToken,
				Stream:       true,
			})
			balancer.RecordSuccess(channel.ID, usedKey.ID, item.ModelName)
			if stickyEnabled {
				balancer.SetStickyWithSessionKeyGeneration(apiKeyID, requestModel, iter.StickySessionKey(clientSession.Key), channel.ID, usedKey.ID, channelKeyCredentialGeneration(channel, usedKey))
			}
			// 会话一旦建立就按成功落账：会话中途断开时，前面已交付的音频/文本同样要计费。
			// 异常关闭的原因写进 ResponseContent，便于排查。
			metrics.Save(ctx, true, nil, append(allAttempts, iter.Attempts()...))
			return
		}
	}

	allAttempts = append(allAttempts, iter.Attempts()...)
	if shouldReturnToOriginalGroup(routeResult, triedReturnGroup) {
		triedReturnGroup = true
		fallbackGroup, err := op.GroupGetEnabledMap(requestModel, ctx)
		if err != nil {
			lastErr = err
		} else {
			fallbackGroup = enrichGroupForSmartRouting(ctx, fallbackGroup, true)
			stickyEnabled = routeStickyEnabled(fallbackGroup.Mode, clientSession.Source)
			fallbackIter := balancer.NewIteratorWithSession(fallbackGroup, apiKeyID, requestModel, clientSession.Key, stickyEnabled)
			fallbackIter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
			if fallbackIter.Len() > 0 {
				iter = fallbackIter
				goto runIterator
			}
		}
	}

	// 渠道级硬限流闸门：一整轮候选跑完仍全被拒、且本请求还没排过队时，先排队——预算取
	// 候选渠道里最大的 QueueTimeoutMs（ChannelGateQueueBudget，QueueSize=0 则不排），每
	// 25ms 探一遍被跳过的渠道是否有任一空位；有就重跑一轮候选（只重跑一次）。等不到或
	// 客户端断开，走下面的 429 终态。实时连接按当前请求的 ctx 探（升级前先看够不够第一份），
	// 终态同 relay.go。
	if !gateRequeued && lastErr == nil && gateSkippedCount > 0 && !c.Writer.Written() {
		gateRequeued = true
		if balancer.ChannelGateWaitAnyOpen(ctx, gateSkippedChannels, balancer.ChannelGateQueueBudget(gateSkippedChannels), func() bool { return ctx.Err() != nil }) {
			iter = balancer.NewIteratorWithSession(group, apiKeyID, requestModel, clientSession.Key, stickyEnabled)
			iter.SeedCount(len(allAttempts)) // pack-1128 D: 接力迭代器序号连续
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
	publicStatus, publicCode := writeRawOpenAIHTTPError(c, finalErr, clientErrorScope{
		RequestModel: requestModel, Secrets: attemptSecrets, Terms: attemptTerms, RequestID: formatRelayRequestID(metrics.LogID),
	}, gateExhausted)
	metrics.setPublicError(publicStatus, publicCode)
	metrics.Save(ctx, false, finalErr, allAttempts)
}
