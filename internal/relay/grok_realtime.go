package relay

import (
	"crypto/sha256"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/zhizhishu/octopus/internal/helper"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/price"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/relay/errorjudge"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"github.com/zhizhishu/octopus/internal/utils/xurl"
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
		if mapped, ok := channel.ModelMapping[item.ModelName]; ok && mapped != "" {
			item.ModelName = mapped
			iter.RemapCurrentModel(mapped)
		}
		availableKeys := channel.GetAvailableChannelKeys()
		if len(availableKeys) == 0 {
			iter.Skip(channel.ID, 0, channel.Name, "no available key")
			continue
		}
		availableKeys = balancer.PrioritizeChannelKeysByHealth(availableKeys, channel.ID, item.ModelName, iter.StickyKeyIDForCurrentChannel(channel.ID))

		for _, usedKey := range availableKeys {
			attemptSecrets = append(attemptSecrets, attemptSecretValues(channel, usedKey.ChannelKey)...)
			if iter.SkipCircuitBreak(channel.ID, usedKey.ID, channel.Name) {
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
				span.End(model.AttemptFailed, recordStatusCode, auditErrorMessage(dialErr))
				breakerCounted := shouldRecordBreakerFailure(recordStatusCode, dialErr)
				if breakerCounted {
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
				balancer.SetStickyWithSessionKey(apiKeyID, requestModel, clientSession.Key, channel.ID, usedKey.ID)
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
			finalErr = fmt.Errorf("channel gate: all candidates busy (%s), no upstream attempt was sent", gateSkipReason)
		} else {
			finalErr = routeSelectionErrorFromAttempts(allAttempts)
		}
	}
	metrics.Save(ctx, false, finalErr, allAttempts)
	errStatus, errCode, errMessage := relayErrorResponse(finalErr, attemptSecrets...)
	if gateExhausted {
		c.Header("Retry-After", strconv.Itoa(channelRateLimitedRetryAfterSeconds))
		errStatus, errCode, errMessage = http.StatusTooManyRequests, channelRateLimitedCode, channelRateLimitedMessage
	}
	resp.ErrorWithCode(c, errStatus, errCode, errMessage)
}

// grokRealtimeAllowsChannel：OpenAI 线协议的渠道（xAI 本身就是 OpenAI 兼容 base URL）。
// 自定义完整 URL 的 chat 渠道没有 base URL 可拼 /v1/realtime；embedding 渠道不承接对话。
func grokRealtimeAllowsChannel(channelType outbound.OutboundType) bool {
	switch channelType {
	case outbound.OutboundTypeOpenAIChat, outbound.OutboundTypeOpenAIResponse:
		return true
	default:
		return false
	}
}

// grokRealtimeTargetURL 把渠道 base URL 拼成 ws(s)://…/v1/realtime，并带上 model 与客户端其余查询参数
// （例如 xAI 会话续接用的 conversation_id）。
func grokRealtimeTargetURL(channel *model.Channel, upstreamModel string, clientQuery url.Values) (string, error) {
	httpURL, err := xurl.JoinOpenAIPath(channel.GetBaseUrl(), "/v1/realtime")
	if err != nil {
		return "", err
	}
	u, err := url.Parse(httpURL)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("unsupported base url scheme %q for realtime", u.Scheme)
	}
	q := u.Query()
	for k, values := range clientQuery {
		if strings.EqualFold(k, "model") {
			continue
		}
		for _, v := range values {
			q.Add(k, v)
		}
	}
	q.Set("model", upstreamModel)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// dialGrokRealtimeUpstream 构造并发出上游 WS 握手。gateTicket 是调用方持有的渠道闸门票：
// 封口点就在这里、紧贴真实 DialContext（握手成败/立刻断开都算一次上游尝试）；构造失败或
// 拨号前 ctx 已结束时不封口，由调用方的 Release 按 seq 退还 RPM/TPM 预占。
func dialGrokRealtimeUpstream(ctx context.Context, c *gin.Context, channel *model.Channel, channelKey string, upstreamModel string, gateTicket *balancer.GateAdmission) (*websocket.Conn, int, error) {
	target, err := grokRealtimeTargetURL(channel, upstreamModel, c.Request.URL.Query())
	if err != nil {
		return nil, 0, fmt.Errorf("failed to build realtime url: %w", err)
	}
	proxyURL, err := helper.ChannelProxyURL(channel)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to resolve channel proxy: %w", err)
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+channelKey)
	for _, h := range channel.CustomHeader {
		if grokRealtimeHandshakeHeader(h.HeaderKey) {
			continue
		}
		header.Set(h.HeaderKey, h.HeaderValue)
	}
	if header.Get("User-Agent") == "" {
		header.Set("User-Agent", genericUAForChannel(channel))
	}
	dialCtx, cancel := context.WithTimeout(ctx, grokRealtimeDialTimeout)
	defer cancel()
	dialer := grokRealtimeDialer(proxyURL)
	// 字节出门口（dial 即上行）：握手 URL/查询参数、鉴权与自定义头、代理、拨号超时都已构造完，
	// 剩下这一下就是真实握手。封口后名额不退（feat/rpm-tpm，握手成败/立刻断开都算一次尝试）；
	// dialCtx 已经结束（客户端断开/整次请求到点/拨号预算已过）时一个字节也发不出去，票留在
	// 未封口，由调用方收尾的 Release 按 seq 退还 RPM/TPM 预占。nil 票（闸门不接管）是空操作。
	if dialCtx.Err() == nil {
		gateTicket.Seal()
	}
	conn, httpResp, err := dialer.DialContext(dialCtx, target, header)
	if err != nil {
		if httpResp != nil {
			body := []byte(nil)
			if httpResp.Body != nil {
				body, _ = io.ReadAll(io.LimitReader(httpResp.Body, upstreamErrorBodyLimit))
				_ = httpResp.Body.Close()
			}
			if httpResp.StatusCode >= 400 {
				return nil, httpResp.StatusCode, newUpstreamError(httpResp.StatusCode, body)
			}
			return nil, httpResp.StatusCode, fmt.Errorf("realtime upstream handshake failed (status %d): %w", httpResp.StatusCode, err)
		}
		return nil, 0, fmt.Errorf("realtime upstream dial failed: %w", err)
	}
	conn.SetReadLimit(grokRealtimeReadLimit)
	return conn, http.StatusSwitchingProtocols, nil
}

// grokRealtimeHandshakeHeader：这些头由拨号器自己生成，渠道自定义头里出现会让 gorilla 直接报错。
func grokRealtimeHandshakeHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "upgrade", "connection", "sec-websocket-key", "sec-websocket-version",
		"sec-websocket-extensions", "sec-websocket-protocol", "host", "content-length":
		return true
	}
	return false
}

// grokRealtimeUpgrader 回一个客户端提出过的子协议（浏览器发了子协议、服务端却不回，
// 握手会被浏览器判失败）。优先 "realtime"（OpenAI SDK / new-api 口径）；
// 只发了带 key 的那一个（xAI 浏览器写法 xai-client-secret.<token>）时就回它本身。
func grokRealtimeUpgrader(r *http.Request) *websocket.Upgrader {
	offered := websocket.Subprotocols(r)
	var chosen []string
	for _, p := range offered {
		if p == "realtime" {
			chosen = []string{p}
			break
		}
	}
	if chosen == nil && len(offered) > 0 {
		chosen = []string{offered[0]}
	}
	return &websocket.Upgrader{
		ReadBufferSize:  32 << 10,
		WriteBufferSize: 32 << 10,
		Subprotocols:    chosen,
		// 与 new-api 一致不校验 Origin：鉴权靠 API key，不靠 cookie，跨站页面拿不到用户的 key。
		CheckOrigin: func(*http.Request) bool { return true },
	}
}

// grokRealtimeSession 汇总一次会话里计费与日志需要的事实。
type grokRealtimeSession struct {
	Started        time.Time
	Duration       time.Duration
	ClientMessages int64
	UpstreamMsgs   int64
	AudioObserved  bool
	ResponsesDone  int64
	// ResponseTerminal 是会话里**最近一次**回复的业务终态（M1 返工）：成功数结算只认它，
	// 见 requestLimitSuccessTerminal。
	ResponseTerminal grokRealtimeResponseTerminal
	Usage            imagesUsage
	UsageSeen        bool
	CloseCode        int
	CloseSide        string
	CloseText        string
	// Cutoff 非空表示是因为余额 / key 花费上限用完被服务端断开的。
	Cutoff *grokRealtimeCutoff
}

// grokRealtimeResponseTerminal 是实时会话里「一次回复」的业务终态（M1 返工）。
//
// 协议里唯一能证明一次回复真的跑完的帧是 response.done，而且它自己带 response.status
// （completed / failed / cancelled / incomplete）。session.created、session.updated 这类
// 建立帧只证明握手成功，一帧都不证明有哪次回复跑完了；response.failed 则是一次明确的失败
// 终态 —— 它们后面再跟一个 1000/1001 正常关闭，也改不了这次会话没有成功终态的事实。
// 终态口径与 responses 家族的 responsesSSEFailedPayload/responsesSSETerminalPayload 对齐
// （incomplete 属于「截断收尾」，不算跑完）。
type grokRealtimeResponseTerminal int

const (
	// grokRealtimeResponseNone：会话里一次回复都没结束过（只握手、只发帧就断）。
	grokRealtimeResponseNone grokRealtimeResponseTerminal = iota
	// grokRealtimeResponseCompleted：最近一次回复以 completed 收场。
	grokRealtimeResponseCompleted
	// grokRealtimeResponseUnsuccessful：最近一次回复是 failed / cancelled / incomplete。
	grokRealtimeResponseUnsuccessful
)

func (t grokRealtimeResponseTerminal) String() string {
	switch t {
	case grokRealtimeResponseCompleted:
		return "completed"
	case grokRealtimeResponseUnsuccessful:
		return "unsuccessful"
	default:
		return "none"
	}
}

// requestLimitSuccessTerminal 报告这次实时会话是否以「正常终态」结束，供「用户×方案」
// 成功数结算（M1，next-1130）用。
//
// 口径（M1 返工后）：业务终态只认 response.done —— 必须**真的观察到一次以 completed 收场
// 的回复**（会话里最近一次回复的终态就是它），同时对端用正常关闭码（1000 正常关闭 /
// 1001 对端离开）收场、服务端也没有因为它自己的原因（余额或 Key 花费上限用完，即 Cutoff）
// 断开，才算成功。
//
// 只看「收到过帧 + 正常关闭」是不够的（返工前的反例）：
//   - 只收到 session.created（或任何建立帧/心跳）就关：一次回复都没跑完，不算成功；
//   - response.failed（或 status=failed/cancelled/incomplete 的 response.done）之后再以
//     1000/1001 正常关闭：正常关闭码只说明双方收场干净，不说明业务成功，不算成功；
//   - 服务端 cutoff：会话是被我们打断的，不是“正常完成”；
//   - 1005/1006 这类“没有关闭帧就消失”（对端崩溃、断网、TCP 被断）：协议失败；
//   - 其它非正常关闭码。
//
// 反向冗余：一次会话里先有 cancelled/incomplete（比如用户打断）再有一次 completed 收场，
// 按「最近一次终态」算成功 —— 打断是实时语音的常态，不该把整场会话判成失败。
func (s *grokRealtimeSession) requestLimitSuccessTerminal() bool {
	if s == nil || s.Cutoff != nil {
		return false
	}
	if s.ResponseTerminal != grokRealtimeResponseCompleted {
		return false
	}
	switch s.CloseCode {
	case websocket.CloseNormalClosure, websocket.CloseGoingAway:
	default:
		return false
	}
	return true
}

func (s *grokRealtimeSession) logContent() string {
	type sessionLog struct {
		Protocol         string       `json:"protocol"`
		DurationMS       int64        `json:"duration_ms"`
		ClientMessages   int64        `json:"client_messages"`
		UpstreamMessage  int64        `json:"upstream_messages"`
		ResponsesDone    int64        `json:"responses_done"`
		ResponseTerminal string       `json:"response_terminal"`
		AudioObserved    bool         `json:"audio_observed"`
		Usage            *imagesUsage `json:"usage,omitempty"`
		ClosedBy         string       `json:"closed_by,omitempty"`
		CloseCode        int          `json:"close_code,omitempty"`
		CloseReason      string       `json:"close_reason,omitempty"`
		CutoffCode       string       `json:"cutoff,omitempty"`
		Note             string       `json:"note"`
	}
	obj := sessionLog{
		Protocol:         grokRealtimeProtocol,
		DurationMS:       s.Duration.Milliseconds(),
		ClientMessages:   s.ClientMessages,
		UpstreamMessage:  s.UpstreamMsgs,
		ResponsesDone:    s.ResponsesDone,
		ResponseTerminal: s.ResponseTerminal.String(),
		AudioObserved:    s.AudioObserved,
		ClosedBy:         s.CloseSide,
		CloseCode:        s.CloseCode,
		CloseReason:      truncateString(s.CloseText, 256), // pack-1128：关闭帧文本原样保留
		Note:             "realtime events and audio omitted for storage",
	}
	if s.UsageSeen {
		u := s.Usage
		obj.Usage = &u
	}
	if s.Cutoff != nil {
		obj.CutoffCode = s.Cutoff.Code
	}
	b, _ := json.Marshal(obj)
	return string(b)
}

func grokRealtimeRequestLog(requestModel string, query url.Values) string {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	b, _ := json.Marshal(map[string]any{
		"protocol":  grokRealtimeProtocol,
		"transport": "websocket",
		"model":     requestModel,
		"query":     q.Encode(),
	})
	return string(b)
}

// grokRealtimeEvent 只解析计费、业务终态和政策拒绝归因需要的字段。
type grokRealtimeEvent struct {
	Type     string `json:"type"`
	Delta    string `json:"delta"`
	Audio    string `json:"audio"`
	Response *struct {
		// Status 是那一次回复的终态（response.done/failed 带）：completed / failed /
		// cancelled / incomplete。缺省（老上游只发 {"type":"response.done"}）按 completed 算。
		ID            string             `json:"id"`
		Status        string             `json:"status"`
		Usage         *grokRealtimeUsage `json:"usage"`
		Error         json.RawMessage    `json:"error"`
		StatusDetails json.RawMessage    `json:"status_details"`
	} `json:"response"`
	Error json.RawMessage `json:"error"`
}

// realtimeSessionFingerprintKeys 是计入重放指纹的会话配置键白名单（Fusion 18:26 点名
// instructions、tools，19:25 补 modalities；tool_choice 影响是否真正调工具，同属内容语义）。
// voice/温度这类呈现层或采样层配置不进指纹——政策拒绝裁定的是内容语义，
// 换个音色重发仍是同一请求（round 3 验收口径）。
var realtimeSessionFingerprintKeys = []string{"instructions", "tools", "tool_choice", "modalities"}

// realtimeSessionDeepMerge 把一次 session.update 的部分字段并入累计会话状态：
// session.update 是部分更新（SWE-2 19:25），没提到的键保持原值——
// 分两次 update 不丢前次的 instructions。map 递归合并，其余类型（数组/标量）整体替换。
// 显式 JSON null 是"复位这个键"而不是"把这个键设成空值"：按删除处理，state 里
// 不留该键（嵌套 map 同理），指纹也就不带 "key":null——"先设 instructions 再
// update 成 null"与从未设过等价。嵌套 map 被 null 删光时父键一并摘掉：空对象
// "tools":{} 与"从未设置"不等价，留着它会让指纹多一个含义不同的空壳。
func realtimeSessionDeepMerge(state, update map[string]any) {
	for key, value := range update {
		if value == nil {
			delete(state, key)
			continue
		}
		if valueMap, ok := value.(map[string]any); ok {
			stateMap, ok := state[key].(map[string]any)
			if !ok {
				// 之前没有 map 或类型不同：从空 map 起递归，这样这层里显式的 null
				// 同样被丢弃，不会借整体替换把 "key":null 带进指纹。
				stateMap = map[string]any{}
			}
			realtimeSessionDeepMerge(stateMap, valueMap)
			// 递归后这层被删光（嵌套键全是 null）= 这个父键从没设过：整键摘掉，
			// 不留空 map。还有兄弟键时照常写回，父键保留。
			if len(stateMap) == 0 {
				delete(state, key)
				continue
			}
			state[key] = stateMap
			continue
		}
		state[key] = value
	}
}

// realtimeSessionCanonical 把累计会话状态里白名单键规范化成稳定字节序：
// Go 的 json.Marshal 对 map 键排序，嵌套结构同序——同一配置恒定同一字节串。
// 白名单键一个都没有时返回 nil（指纹退回纯内容口径）。
func realtimeSessionCanonical(state map[string]any) []byte {
	if len(state) == 0 {
		return nil
	}
	picked := map[string]any{}
	for _, key := range realtimeSessionFingerprintKeys {
		if value, ok := state[key]; ok {
			picked[key] = value
		}
	}
	if len(picked) == 0 {
		return nil
	}
	canonical, err := json.Marshal(picked)
	if err != nil {
		return nil
	}
	return canonical
}

// realtimePolicyReplayRound accepts only self-contained response.create events.
// Session updates and fragments do not contribute to the digest; neither does
// the client event ID, which is used only to correlate a refusal.
// round 4（Fusion 18:26）：轮次指纹 = 当前生效会话配置（instructions/tools 等，
// 规范化顺序）+ 本轮完整有序内容——同一轮在不同会话上下文不再是同一请求。
func realtimePolicyReplayRound(msg []byte, userID, apiKeyID int, sessionConfig []byte) (string, string, *policyReplayPlan) {
	var event struct {
		Type     string          `json:"type"`
		EventID  json.RawMessage `json:"event_id"`
		Response json.RawMessage `json:"response"`
	}
	if json.Unmarshal(msg, &event) != nil {
		return "", "", nil
	}
	var eventID string
	if json.Unmarshal(event.EventID, &eventID) != nil || len(eventID) > 256 {
		eventID = ""
	}
	if event.Type != "response.create" {
		return event.Type, eventID, nil
	}
	var round struct {
		Conversation string `json:"conversation"`
		Input        []struct {
			Type string `json:"type"`
		} `json:"input"`
	}
	if json.Unmarshal(event.Response, &round) != nil || round.Conversation != "none" || len(round.Input) == 0 {
		return event.Type, eventID, nil
	}
	for _, item := range round.Input {
		if item.Type == "" || item.Type == "item_reference" {
			return event.Type, eventID, nil
		}
	}
	plan := loadPolicyReplayPlan(userID, apiKeyID, "application/json", event.Response)
	if plan != nil && len(sessionConfig) > 0 {
		// 会话配置进指纹：sha256(内容指纹 || 规范化会话配置)，两部分都是定长/规范化字节，
		// 无拼接歧义。无会话配置（还没收过 session.update）按原内容指纹，行为不回归。
		folded := sha256.Sum256(append(append([]byte{}, plan.digest[:]...), sessionConfig...))
		plan.digest = folded
	}
	return event.Type, eventID, plan
}

type realtimeReplayRound struct {
	eventID    string
	responseID string
	plan       *policyReplayPlan
}

// realtimeReplayRounds is shared by the two pumps. Retain ID tombstones so a
// duplicate terminal or reused ID cannot be attributed to a later response.
type realtimeReplayRounds struct {
	mu              sync.Mutex
	clientEvents    map[string]*realtimeReplayRound
	serverResponses map[string]*realtimeReplayRound
	pending         map[*realtimeReplayRound]struct{}
	implicitUnsafe  bool
}

const realtimeReplayIDLimit = 1024

func newRealtimeReplayRounds() *realtimeReplayRounds {
	return &realtimeReplayRounds{
		clientEvents:    make(map[string]*realtimeReplayRound),
		serverResponses: make(map[string]*realtimeReplayRound),
		pending:         make(map[*realtimeReplayRound]struct{}),
	}
}

func (r *realtimeReplayRounds) sent(eventType, eventID string, plan *policyReplayPlan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Audio may trigger a response via server VAD without a response.create.
	switch eventType {
	case "binary", "input_audio_buffer.append", "input_audio_buffer.commit":
		r.implicitUnsafe = true
	}
	var round *realtimeReplayRound
	if eventType == "response.create" {
		round = &realtimeReplayRound{eventID: eventID, plan: plan}
		if len(r.pending) < realtimeReplayIDLimit {
			r.pending[round] = struct{}{}
		} else {
			r.implicitUnsafe = true
		}
	}
	if eventID != "" {
		if _, used := r.clientEvents[eventID]; used {
			r.clientEvents[eventID] = nil
		} else if len(r.clientEvents) < realtimeReplayIDLimit {
			r.clientEvents[eventID] = round
		}
	}
}

func (r *realtimeReplayRounds) upstream(ev *grokRealtimeEvent, terminal grokRealtimeResponseTerminal) (*policyReplayPlan, json.RawMessage) {
	if ev.Type != "error" && ev.Type != "response.created" && terminal == grokRealtimeResponseNone {
		return nil, nil
	}
	detail := ev.Error
	responseID := ""
	if ev.Response != nil {
		responseID = ev.Response.ID
		if ev.Type == "response.failed" {
			var status struct {
				Error json.RawMessage `json:"error"`
			}
			_ = json.Unmarshal(ev.Response.StatusDetails, &status)
			if len(status.Error) != 0 && string(status.Error) != "null" {
				detail = status.Error
			} else if len(ev.Response.Error) != 0 && string(ev.Response.Error) != "null" {
				detail = ev.Response.Error
			}
		}
	}
	eventRef := func(raw json.RawMessage) string {
		var ref struct {
			EventID string `json:"event_id"`
		}
		if json.Unmarshal(raw, &ref) != nil {
			return ""
		}
		return ref.EventID
	}
	eventID, rootEventID := eventRef(detail), eventRef(ev.Error)
	if eventID != "" && rootEventID != "" && eventID != rootEventID {
		return nil, nil
	}
	if eventID == "" {
		eventID = rootEventID
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	var round *realtimeReplayRound
	byResponse, seen := r.serverResponses[responseID]
	switch {
	case eventID != "":
		round = r.clientEvents[eventID]
		if (seen && byResponse != round) || (round != nil && responseID != "" && round.responseID != "" && round.responseID != responseID) {
			return nil, nil
		}
	case ev.Type == "error":
		return nil, nil // An unqualified error may be about a non-business frame.
	case seen:
		round = byResponse
	case !r.implicitUnsafe && len(r.pending) == 1 && (responseID != "" || ev.Type != "response.created"):
		// Only a sole unbound round can be inferred without an explicit link.
		for candidate := range r.pending {
			if candidate.responseID == "" {
				round = candidate
			}
		}
	}
	if responseID != "" && !seen && (ev.Type != "response.created" || round != nil) {
		if len(responseID) <= 256 && len(r.serverResponses) < realtimeReplayIDLimit {
			r.serverResponses[responseID] = round
		} else {
			r.implicitUnsafe = true
		}
	}
	if round == nil {
		if !seen && eventID == "" && (len(r.pending) != 0 || ev.Type == "response.created") {
			// Future unqualified events could refer to this unknown response.
			r.implicitUnsafe = true
		}
		return nil, nil
	}
	if ev.Type == "response.created" {
		if responseID != "" {
			round.responseID = responseID
		}
		return nil, nil
	}
	delete(r.pending, round)
	if r.clientEvents[round.eventID] == round {
		r.clientEvents[round.eventID] = nil
	}
	if responseID != "" && r.serverResponses[responseID] == round {
		r.serverResponses[responseID] = nil
	}
	if round.responseID != "" && r.serverResponses[round.responseID] == round {
		r.serverResponses[round.responseID] = nil
	}
	if ev.Type == "error" || ev.Type == "response.failed" {
		return round.plan, detail
	}
	return nil, nil
}

// grokRealtimeResponseTerminalOf 把一条事件翻译成「那次回复的业务终态」（不是终态事件就返回 none）。
// 它是实时会话成功口径的唯一入口（见 grokRealtimeResponseTerminal / requestLimitSuccessTerminal）。
func grokRealtimeResponseTerminalOf(ev *grokRealtimeEvent) grokRealtimeResponseTerminal {
	if ev == nil {
		return grokRealtimeResponseNone
	}
	switch ev.Type {
	case "response.done":
		// response.done 是「这一次回复结束」的帧，它自己的 status 才是结论：
		// 缺省或 completed = 真的跑完了；failed / cancelled / incomplete 都不算。
		status := ""
		if ev.Response != nil {
			status = strings.ToLower(strings.TrimSpace(ev.Response.Status))
		}
		switch status {
		case "", "completed":
			return grokRealtimeResponseCompleted
		default:
			return grokRealtimeResponseUnsuccessful
		}
	case "response.failed", "response.cancelled", "response.incomplete":
		// 有些实现（xAI / responses 兼容层）不靠 response.done 的 status 传达结论，
		// 而是直接发一条单独的终态帧。
		return grokRealtimeResponseUnsuccessful
	default:
		return grokRealtimeResponseNone
	}
}

// grokRealtimeUsage 是 OpenAI Realtime response.done 的 usage 形态（xAI 兼容）。
type grokRealtimeUsage struct {
	TotalTokens       int `json:"total_tokens"`
	InputTokens       int `json:"input_tokens"`
	OutputTokens      int `json:"output_tokens"`
	InputTokenDetails struct {
		CachedTokens int `json:"cached_tokens"`
		TextTokens   int `json:"text_tokens"`
		AudioTokens  int `json:"audio_tokens"`
	} `json:"input_token_details"`
}

// grokRealtimeEventHasAudio 同 sub2api grokRealtimeEventHasAudio：type 含 audio、不是转写、
// 且 audio/delta 非空。二进制帧（audio transport=binary）在调用处直接算音频。
func grokRealtimeEventHasAudio(ev *grokRealtimeEvent) bool {
	t := strings.ToLower(ev.Type)
	if !strings.Contains(t, "audio") || strings.Contains(t, "transcript") {
		return false
	}
	return strings.TrimSpace(ev.Delta) != "" || strings.TrimSpace(ev.Audio) != ""
}

// runGrokRealtimeSession 双向转发直到任一端关闭，原样保留消息类型（文本/二进制）。
// 发往上游的数据帧只有客户端→上游这一个泵在写；发往客户端的数据帧由上游→客户端的泵与
// "用完断开"的 error 事件共用 clientWriteMu。收尾的 close 帧走 WriteControl（gorilla 允许并发）。
// biller 为 nil 时不做中途结算（没有用户可扣的场景），行为与以前一致。
func runGrokRealtimeSession(ctx context.Context, client, upstream *websocket.Conn, metrics *rawProtocolRelayMetrics, biller *grokRealtimeBiller, channelID int) *grokRealtimeSession {
	client.SetReadLimit(grokRealtimeReadLimit)
	s := &grokRealtimeSession{Started: time.Now()}
	var (
		clientMsgs, upstreamMsgs, responsesDone atomic.Int64
		audio                                   atomic.Bool
		// responseTerminal：会话里最近一次回复的业务终态（0 none / 1 completed / 2 unsuccessful，
		// 即 grokRealtimeResponseTerminal 的取值）。只有它能让这次会话记成成功：收过帧、正常
		// 关闭都不算，见 requestLimitSuccessTerminal。
		responseTerminal atomic.Int64
		usageMu          sync.Mutex
		firstOnce        sync.Once
		clientWriteMu    sync.Mutex
		rounds           = newRealtimeReplayRounds()
		// billKick 让结算 goroutine 立刻结一次（response.done、第一次出现音频）；容量 1、非阻塞，
		// 连着来的多次合并成一次即可，结算总是按"到此刻的累计"算。
		billKick = make(chan struct{}, 1)
	)
	kick := func() {
		select {
		case billKick <- struct{}{}:
		default:
		}
	}
	markAudio := func() {
		if !audio.Swap(true) {
			kick()
		}
	}

	type endReason struct {
		side string
		err  error
	}
	done := make(chan endReason, 2)

	// 上游 → 客户端
	go func() {
		for {
			mt, msg, err := upstream.ReadMessage()
			if err != nil {
				done <- endReason{"upstream", err}
				return
			}
			upstreamMsgs.Add(1)
			// 带 usage 的 response.done 先原样交给客户端、再结算：真要断开时，客户端先拿到这条回复，
			// 再拿到"余额用完"的 error 事件，顺序与事实一致。
			billAfterWrite := false
			firstOnce.Do(func() { metrics.SetFirstTokenTime(time.Now()) })
			if mt == websocket.BinaryMessage {
				markAudio()
			} else if mt == websocket.TextMessage {
				var ev grokRealtimeEvent
				if json.Unmarshal(msg, &ev) == nil {
					terminal := grokRealtimeResponseTerminalOf(&ev)
					if metrics.UserID > 0 {
						if plan, detail := rounds.upstream(&ev, terminal); plan != nil {
							code, typ := upstreamErrorFields(detail)
							plan.noteEvidence(errorjudge.Evidence{Code: code, Type: typ},
								http.StatusBadRequest, channelID, metrics.RequestModel, nil, time.Time{})
						}
					}
					if grokRealtimeEventHasAudio(&ev) {
						markAudio()
					}
					// 业务终态（M1 返工）：每次回复结束/失败都记下这一次的结论，最后一次为准。
					// 计数与结算分开：ResponsesDone 是日志里的「跑完过几次」，结算只认终态。
					if terminal != grokRealtimeResponseNone {
						responseTerminal.Store(int64(terminal))
					}
					if ev.Type == "response.done" {
						responsesDone.Add(1)
						if ev.Response != nil && ev.Response.Usage != nil {
							u := ev.Response.Usage
							usageMu.Lock()
							s.UsageSeen = true
							s.Usage.InputTokens += u.InputTokens
							s.Usage.OutputTokens += u.OutputTokens
							s.Usage.TotalTokens += u.TotalTokens
							if u.InputTokenDetails.CachedTokens > 0 {
								if s.Usage.InputTokensDetails == nil {
									s.Usage.InputTokensDetails = &imagesInputTokensDetails{}
								}
								s.Usage.InputTokensDetails.CachedTokens += u.InputTokenDetails.CachedTokens
							}
							usageMu.Unlock()
							billAfterWrite = true
						}
					}
				}
			}
			if mt == websocket.TextMessage && metrics != nil && ctx.Value(upstreamIdentityContextKey{}) != true {
				msg, err = rewriteIdentityJSON(msg, passthroughIdentity{alias: metrics.RequestModel, evidence: &metrics.passthroughIdentityEvidence})
				if err != nil {
					done <- endReason{"upstream", err}
					return
				}
			}
			clientWriteMu.Lock()
			err = client.WriteMessage(mt, msg)
			clientWriteMu.Unlock()
			if err != nil {
				done <- endReason{"client", err}
				return
			}
			if billAfterWrite {
				kick()
			}
		}
	}()

	// 客户端 → 上游
	var sessionConfig []byte
	sessionState := map[string]any{}
	go func() {
		for {
			mt, msg, err := client.ReadMessage()
			if err != nil {
				done <- endReason{"client", err}
				return
			}
			clientMsgs.Add(1)
			if mt == websocket.BinaryMessage {
				markAudio()
				if metrics.UserID > 0 {
					rounds.sent("binary", "", nil)
				}
			} else if mt == websocket.TextMessage {
				// 会话配置跟踪（round 4）：session.update 是部分更新，深合并进累计会话状态
				// 再取白名单键规范化——后续每个业务轮的指纹都折入它，分次 update 不丢前次配置。
				var envelope struct {
					Type    string          `json:"type"`
					Session json.RawMessage `json:"session"`
				}
				if json.Unmarshal(msg, &envelope) == nil && envelope.Type == "session.update" && len(envelope.Session) > 0 {
					var update map[string]any
					if json.Unmarshal(envelope.Session, &update) == nil {
						realtimeSessionDeepMerge(sessionState, update)
						sessionConfig = realtimeSessionCanonical(sessionState)
					}
				}
				if metrics.UserID > 0 {
					eventType, eventID, plan := realtimePolicyReplayRound(msg, metrics.UserID, metrics.APIKeyID, sessionConfig)
					if status, code, message, hit := plan.replayRejection(); hit {
						payload, _ := json.Marshal(gin.H{"type": "error", "error": gin.H{
							"type": policyReplayBlockedType, "status": status, "code": code,
							"message": message, "event_id": eventID,
						}})
						clientWriteMu.Lock()
						err := client.WriteMessage(websocket.TextMessage, payload)
						clientWriteMu.Unlock()
						if err != nil {
							done <- endReason{"client", err}
							return
						}
						continue
					}
					rounds.sent(eventType, eventID, plan)
				}
				if !audio.Load() {
					var ev grokRealtimeEvent
					if json.Unmarshal(msg, &ev) == nil && grokRealtimeEventHasAudio(&ev) {
						markAudio()
					}
				}
			}
			if err := upstream.WriteMessage(mt, msg); err != nil {
				done <- endReason{"upstream", err}
				return
			}
		}
	}()

	// 中途结算：只有这一个 goroutine 调 biller.settle（会写库扣费），泵里只做非阻塞的 kick。
	cutCh := make(chan *grokRealtimeCutoff, 1)
	stopBilling := make(chan struct{})
	billingDone := make(chan struct{})
	if biller != nil {
		go func() {
			defer close(billingDone)
			timer := time.NewTimer(grokRealtimeBillingInterval)
			defer timer.Stop()
			for {
				select {
				case <-stopBilling:
					return
				case <-billKick:
				case <-timer.C:
				}
				usageMu.Lock()
				usage, usageSeen := s.Usage, s.UsageSeen
				if usage.InputTokensDetails != nil {
					d := *usage.InputTokensDetails
					usage.InputTokensDetails = &d
				}
				usageMu.Unlock()
				cut, next := biller.settle(usage, usageSeen, audio.Load(), time.Since(s.Started))
				if cut != nil {
					cutCh <- cut
					return
				}
				timer.Stop()
				select {
				case <-timer.C:
				default:
				}
				timer.Reset(next)
			}
		}()
	} else {
		close(billingDone)
	}

	var (
		first  endReason
		cutoff *grokRealtimeCutoff
	)
	select {
	case first = <-done:
	case <-ctx.Done():
		first = endReason{"server", ctx.Err()}
	case cutoff = <-cutCh:
		first = endReason{"server", cutoff}
	}

	// 把关闭原因原样转给另一端，然后两边都关掉；另一个泵会因读错误退出。
	code, text := websocket.CloseNormalClosure, ""
	var ce *websocket.CloseError
	if errors.As(first.err, &ce) {
		code, text = ce.Code, ce.Text
	} else if first.err != nil {
		code, text = websocket.CloseGoingAway, "peer connection lost"
	}
	if code == websocket.CloseNoStatusReceived || code == websocket.CloseAbnormalClosure || code == websocket.CloseTLSHandshake {
		// 这几个保留码不能出现在 close 帧里。
		code = websocket.CloseGoingAway
	}
	deadline := time.Now().Add(grokRealtimeCloseGrace)
	msg := websocket.FormatCloseMessage(code, text)
	switch {
	case cutoff != nil:
		// 用完断开：先告诉客户端为什么，再 1008 关两边。
		log.Warnf("realtime session cut off by server: reason=%s %s", cutoff.Code, cutoff.Detail)
		grokRealtimeSendCutoff(client, upstream, &clientWriteMu, cutoff)
	case first.side == "upstream":
		_ = client.WriteControl(websocket.CloseMessage, msg, deadline)
	case first.side == "client":
		_ = upstream.WriteControl(websocket.CloseMessage, msg, deadline)
	default:
		_ = client.WriteControl(websocket.CloseMessage, msg, deadline)
		_ = upstream.WriteControl(websocket.CloseMessage, msg, deadline)
	}
	_ = upstream.Close()
	_ = client.Close()
	<-done // 等另一个泵退出，保证下面读到的计数是终值
	if cutoff != nil {
		<-done // 断开是服务端发起的，两个泵都还在跑，都要等
	}
	close(stopBilling)
	<-billingDone // 结算 goroutine 退出后 biller.Charged() 才是终值

	s.Duration = time.Since(s.Started)
	s.ClientMessages = clientMsgs.Load()
	s.UpstreamMsgs = upstreamMsgs.Load()
	s.ResponsesDone = responsesDone.Load()
	if terminal := responseTerminal.Load(); terminal > 0 {
		s.ResponseTerminal = grokRealtimeResponseTerminal(terminal)
	}
	s.AudioObserved = audio.Load()
	s.CloseSide = first.side
	if cutoff != nil {
		s.Cutoff = cutoff
		s.CloseCode, s.CloseText = websocket.ClosePolicyViolation, cutoff.CloseReason
	} else if ce != nil {
		s.CloseCode, s.CloseText = ce.Code, ce.Text
	} else if first.err != nil {
		s.CloseText = clientSafeMessage(first.err) // pack-1128：回下游打码
	}
	return s
}

// applyGrokRealtimeCost 见文件头"计费"一节。
func applyGrokRealtimeCost(metrics *rawProtocolRelayMetrics, actualModel string, s *grokRealtimeSession) {
	if metrics == nil || s == nil {
		return
	}
	if s.UsageSeen {
		// 先把 token 落账（日志里能看到用量），按分钟计费时再覆盖金额。
		metrics.SetUsage(actualModel, s.Usage)
	}
	snapshot := metrics.currentBillingSnapshot(actualModel)
	modelPrice := price.GetLLMPrice(snapshot.BillingModelName)
	if modelPrice == nil || modelPrice.PerCall <= 0 {
		if !s.UsageSeen {
			log.Warnf("realtime cost: model %q has no per_call (per-minute) price and upstream reported no usage, billing 0 for this session", snapshot.BillingModelName)
		}
		return
	}
	minutes := grokRealtimeBillableMinutes(s)
	multiplier := snapshot.FinalMultiplier
	if multiplier <= 0 {
		multiplier = 1
	}
	snapshot.FinalInputCost, snapshot.FinalCacheReadCost, snapshot.FinalCacheWriteCost = 0, 0, 0
	snapshot.FinalOutputCost = modelPrice.PerCall * minutes * multiplier
	metrics.BillingSnapshot = snapshot
	metrics.Stats.InputCost = 0
	metrics.Stats.OutputCost = snapshot.FinalOutputCost
}

// grokRealtimeBillableMinutes：会话里没出现过音频（例如只握手就断、或纯文本会话）→ 0 分钟，
// 与 sub2api grokRealtimeBillingResult 的 audioObserved 闸门一致；否则按实际时长（分钟，小数）。
func grokRealtimeBillableMinutes(s *grokRealtimeSession) float64 {
	if s == nil || !s.AudioObserved || s.Duration <= 0 {
		return 0
	}
	return math.Round(s.Duration.Minutes()*1e6) / 1e6
}
