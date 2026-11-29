package middleware

import (
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/utils/log"
)

// 「用户 × 方案 请求次数限制」的唯一闸门（next-1129b 第 2/3 件）。
//
// 口径（用户 2026-11-29 原话）：**N 分钟最多 M 次**，滑动窗口，按用户计数。
// 这不是渠道 RPM/TPM 那一层（balancer/channel_gate.go 一行都没动）：
//   - 渠道闸护的是上游额度，按「发往上游的尝试数」计；
//   - 这一层护的是下游调用方的调用次数，在**鉴权成功之后、渠道闸之前**判定，
//     超限回 429 + Retry-After，一次上游都不打，不熔断、不计渠道失败、不进救援。
//
// 三层配置，优先级 **用户例外 > 方案 > 全站默认**（解析见 resolveRequestLimit）：
//   1. users.request_limit_*（开关打开就无视方案与全站默认）；
//   2. access_plans.request_limit_requests / request_limit_success（0 = 跟随全站默认，
//      周期共用全站默认的 window_minutes）；
//   3. settings 的 user_request_limit JSON（model.RequestLimitConfig）。
//
// 计数键是 **(用户, 生效配置)**：同一个人切到另一个方案就是另一条窗口（用户原话
// 02:49 的「按用户计数，键组合（user, 生效配置）」），换 Key 不换方案则共用同一条窗口。
//
// 为什么放在中间件而不在 relay 主链：所有走出站转发的入口（chat/responses/messages/
// gemini、图片、视频、MJ、统一任务、实时语音、raw 协议）都挂在 APIKeyAuth 上，
// 挂在主链里只能覆盖 chat 一条路（SWE-2 高危 H1）。中间件是唯一一处「所有出口都过」的位置。
//
// 记录与可观测：
//   - 超限当场落一条请求日志（request_endpoint + error_code=request_limited，
//     error_strategy 带 billable=false;stats_counted=false），运营在日志页看得见；
//   - 被拒的请求**不消耗额度**：判定发生在 op.UserCanRelay / op.APIKeyReserve 之前，
//     连在途预留都没占；
//   - 失败请求不计「成功数」窗口（防刷失败消耗）：只有下游响应状态 < 400 才记一笔成功。

const (
	// requestLimitCode 是 429 的错误码（客户端与日志共用）。
	requestLimitCode = "request_limited"

	// 计数键里的「生效配置」部分：用户例外 / 方案 / 全站默认各一条窗口。
	requestLimitScopeUser   = "user"
	requestLimitScopeGlobal = "global"
	requestLimitScopePlan   = "plan:"

	// requestLimitSucceededMaxStatus 是「这次算成功」的上界：< 400 视为成功。
	// 流内错误（HTTP 200 + SSE error 帧）按成功计，属已知近似，见文件头。
	requestLimitSucceededMaxStatus = 400
)

// requestLimitNow 是时钟缝：测试把窗口拨过去（不必真等 N 分钟）。生产就是 time.Now。
var requestLimitNow = time.Now

// requestLimitLayer 是一次请求最终生效的那一层配置。
type requestLimitLayer struct {
	// scope 是计数键的「生效配置」部分（user / plan:<id> / global）。
	scope string
	// label 是 429 body 与请求日志里给人看的层名。
	label string
	// windowMinutes 是这一层生效的周期（分钟）。方案层与全站默认共用全站默认周期。
	windowMinutes int
	// maxRequests / maxSuccess 是生效的两个上限，0 = 这一项不限。
	maxRequests int
	maxSuccess  int
}

// unlimited 报告这一层是否等于「什么都不限」：闸门因此连时钟都不读、一个表项都不建。
func (l requestLimitLayer) unlimited() bool {
	return l.windowMinutes <= 0 || (l.maxRequests <= 0 && l.maxSuccess <= 0)
}

func (l requestLimitLayer) window() time.Duration {
	return time.Duration(l.windowMinutes) * time.Minute
}

// requestLimitSettingCache 缓存「上一次解析过的 settings 原文 → 配置」：这条路径每个转发
// 请求都会走，命中率是 100%（设置一变原文就变），没必要每请求都 JSON 解一遍。
var requestLimitSettingCache struct {
	mu    sync.Mutex
	raw   string
	cfg   model.RequestLimitConfig
	err   error
	valid bool
}

// parseRequestLimitSetting 解析 settings 里的 user_request_limit（按原文缓存结果）。
func parseRequestLimitSetting(raw string) (model.RequestLimitConfig, error) {
	requestLimitSettingCache.mu.Lock()
	defer requestLimitSettingCache.mu.Unlock()
	if requestLimitSettingCache.valid && requestLimitSettingCache.raw == raw {
		return requestLimitSettingCache.cfg, requestLimitSettingCache.err
	}
	cfg, err := model.ParseRequestLimitConfig(raw)
	requestLimitSettingCache.raw = raw
	requestLimitSettingCache.cfg = cfg
	requestLimitSettingCache.err = err
	requestLimitSettingCache.valid = true
	return cfg, err
}

// resolveRequestLimit 按 **用户例外 > 方案 > 全站默认** 解析这次请求生效的那一层。
//
// 读不到全站默认（设置键缺失/JSON 坏了）或整层没启用时返回零值层 = 不限，
// 闸门直接放行：一个读配置的抖动不该变成「所有请求 429」。
//
// 方案层解析失败（例如请求头点名了一个这把 Key 用不了的方案）同样退到全站默认，
// 让 relay 那条原有路径去回它自己的 403/400 —— 这里不抢着用错的错误码。
func resolveRequestLimit(c *gin.Context, apiKey model.APIKey, owner model.User) requestLimitLayer {
	raw, err := op.SettingGetString(model.SettingKeyUserRequestLimit)
	if err != nil {
		return requestLimitLayer{}
	}
	global, err := parseRequestLimitSetting(raw)
	if err != nil {
		log.Warnf("request limit: invalid setting %s, treated as disabled: %v", model.SettingKeyUserRequestLimit, err)
		return requestLimitLayer{}
	}
	if !global.Enabled {
		return requestLimitLayer{}
	}
	globalWindow := global.WindowMinutes
	if globalWindow < model.RequestLimitMinWindowMinutes {
		// 开关打开却没有合法周期（只可能来自直接改库）：按最小周期兜底，不静默变成「不限」。
		globalWindow = model.RequestLimitMinWindowMinutes
	}

	// 1) 单用户例外：开关打开就无视方案与全站默认。周期没填（0）时回退到全站默认周期。
	if owner.RequestLimitEnabled {
		windowMinutes := owner.RequestLimitWindowMinutes
		if windowMinutes < model.RequestLimitMinWindowMinutes {
			windowMinutes = globalWindow
		}
		return requestLimitLayer{
			scope:         requestLimitScopeUser,
			label:         "user exception",
			windowMinutes: windowMinutes,
			maxRequests:   owner.RequestLimitRequests,
			maxSuccess:    owner.RequestLimitSuccess,
		}
	}

	// 2) 方案覆盖：0 = 这一项跟随全站默认；两项都是 0 = 这一层没做覆盖，落到全站默认。
	if plan := requestLimitPlanForRequest(c, apiKey.ID); plan != nil {
		override := model.RequestLimitLayerCounts{Requests: plan.RequestLimitRequests, Success: plan.RequestLimitSuccess}
		if override.Overrides() {
			layer := requestLimitLayer{
				scope:         requestLimitScopePlan + strconv.Itoa(plan.ID),
				label:         "plan " + plan.DisplayName,
				windowMinutes: globalWindow,
				maxRequests:   override.Requests,
				maxSuccess:    override.Success,
			}
			if layer.maxRequests <= 0 {
				layer.maxRequests = global.MaxRequests
			}
			if layer.maxSuccess <= 0 {
				layer.maxSuccess = global.MaxSuccess
			}
			return layer
		}
	}

	// 3) 全站默认。
	return requestLimitLayer{
		scope:         requestLimitScopeGlobal,
		label:         "site default",
		windowMinutes: globalWindow,
		maxRequests:   global.MaxRequests,
		maxSuccess:    global.MaxSuccess,
	}
}

// requestLimitPlanForRequest 解析这次请求实际上会走的方案（与 relay.selectRouteGroup 同源：
// Key 绑定的默认方案 + X-Octopus-Plan / X-Octopus-Group 头点名）。
//
// 出错只返回 nil（见 resolveRequestLimit 的说明），这里不写响应。
func requestLimitPlanForRequest(c *gin.Context, apiKeyID int) *model.AccessPlan {
	if c == nil || c.Request == nil {
		return nil
	}
	plan, err := op.AccessPlanSelect(apiKeyID, requestLimitHeaderPlan(c), c.Request.Context())
	if err != nil {
		return nil
	}
	return plan
}

// requestLimitHeaderPlan 与 relay.accessPlanHeader 同口径（同一组头名的同一个优先级）。
func requestLimitHeaderPlan(c *gin.Context) string {
	if value := strings.TrimSpace(c.GetHeader("X-Octopus-Plan")); value != "" {
		return value
	}
	return strings.TrimSpace(c.GetHeader("X-Octopus-Group"))
}

// requestLimitCounterKey 是计数键：**(用户, 生效配置)**。同一用户换方案 = 另一条窗口；
// 换 Key 但方案没变 = 同一条窗口（用户 02:49「按用户计数」）。
type requestLimitCounterKey struct {
	userID int
	scope  string
}

// requestLimitWindow 是一个计数键的滑动窗口记账：marks 按时间单调追加，
// prune 从头部摘掉滑出窗口的记录（与 balancer channelGate.rpmWindow 同一形状）。
type requestLimitWindow struct {
	marks []int64 // unix nano
}

func (w *requestLimitWindow) prune(cutoff int64) {
	trim := 0
	for trim < len(w.marks) && w.marks[trim] <= cutoff {
		trim++
	}
	if trim > 0 {
		w.marks = append([]int64(nil), w.marks[trim:]...)
	}
}

// retryAfter 返回「窗口里最早那笔记账滑出去还要多久」：滚动窗口没有固定重置点，
// 只能按最早那笔算（同 error-handler 的「离重置还有多少秒」）。至少 1 秒。
func (w *requestLimitWindow) retryAfter(now int64, window time.Duration) time.Duration {
	if len(w.marks) == 0 {
		return time.Second
	}
	wait := time.Duration(w.marks[0] + int64(window) - now)
	if wait < time.Second {
		return time.Second
	}
	return wait
}

// requestLimitDecision 是一次判定的结果（拒绝时带 current/limit/retryAfter 供 429 与日志用）。
type requestLimitDecision struct {
	allowed    bool
	current    int
	limit      int
	retryAfter time.Duration
	// kind 是「哪一档」挡的：requests = 请求数，success = 成功数。
	kind string
}

const (
	requestLimitKindRequests = "requests"
	requestLimitKindSuccess  = "success"
)

// requestLimitLimiter 是进程内的全部窗口：请求数窗口与成功数窗口各一张表。
//
// 只给真的配了 >0 上限的 (用户, 生效配置) 建表项：不限的请求一个字节都不占。
// 单进程内存 = 单实例部署的硬上限（与渠道闸同构）；多副本时上限按副本数放大，
// 这是本项目既有的架构口径，不在这里另起一套 Redis。
type requestLimitLimiter struct {
	mu       sync.Mutex
	requests map[requestLimitCounterKey]*requestLimitWindow
	success  map[requestLimitCounterKey]*requestLimitWindow
}

func newRequestLimitLimiter() *requestLimitLimiter {
	return &requestLimitLimiter{
		requests: make(map[requestLimitCounterKey]*requestLimitWindow),
		success:  make(map[requestLimitCounterKey]*requestLimitWindow),
	}
}

// guardSuccess 只看不记：窗口里已记的成功数到顶就拒。
//
// 先看成功数再记请求数：被「成功数」挡下的请求不该再吃掉一个请求数名额。
func (l *requestLimitLimiter) guardSuccess(key requestLimitCounterKey, limit int, window time.Duration, now time.Time) requestLimitDecision {
	if l == nil || limit <= 0 {
		return requestLimitDecision{allowed: true}
	}
	nowNano := now.UnixNano()
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.success[key]
	if entry == nil {
		return requestLimitDecision{allowed: true}
	}
	entry.prune(nowNano - int64(window))
	if len(entry.marks) >= limit {
		return requestLimitDecision{current: len(entry.marks), limit: limit, retryAfter: entry.retryAfter(nowNano, window), kind: requestLimitKindSuccess}
	}
	return requestLimitDecision{allowed: true}
}

// admit 在同一把锁里做完「清窗 → 数数 → 判定 → 记账」：并发请求不会一起挤过上限。
// 被拒的请求**不**记账（否则一直重试的客户端会把窗口永远撑满，越重试越出不来）。
func (l *requestLimitLimiter) admit(key requestLimitCounterKey, limit int, window time.Duration, now time.Time) requestLimitDecision {
	if l == nil || limit <= 0 {
		return requestLimitDecision{allowed: true}
	}
	nowNano := now.UnixNano()
	cutoff := nowNano - int64(window)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.requests == nil {
		l.requests = make(map[requestLimitCounterKey]*requestLimitWindow)
	}
	entry := l.requests[key]
	if entry == nil {
		entry = &requestLimitWindow{}
		l.requests[key] = entry
	}
	entry.prune(cutoff)
	if len(entry.marks) >= limit {
		return requestLimitDecision{current: len(entry.marks), limit: limit, retryAfter: entry.retryAfter(nowNano, window), kind: requestLimitKindRequests}
	}
	entry.marks = append(entry.marks, nowNano)
	return requestLimitDecision{allowed: true, current: len(entry.marks), limit: limit, kind: requestLimitKindRequests}
}

// recordSuccess 在请求**成功**之后记一笔成功数窗口（失败不计，防刷失败消耗）。
func (l *requestLimitLimiter) recordSuccess(key requestLimitCounterKey, limit int, window time.Duration, now time.Time) {
	if l == nil || limit <= 0 {
		return
	}
	nowNano := now.UnixNano()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.success == nil {
		l.success = make(map[requestLimitCounterKey]*requestLimitWindow)
	}
	entry := l.success[key]
	if entry == nil {
		entry = &requestLimitWindow{}
		l.success[key] = entry
	}
	entry.prune(nowNano - int64(window))
	entry.marks = append(entry.marks, nowNano)
}

// reset 清空全部窗口（测试防串味用；生产不调用）。
func (l *requestLimitLimiter) reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = make(map[requestLimitCounterKey]*requestLimitWindow)
	l.success = make(map[requestLimitCounterKey]*requestLimitWindow)
}

// requestLimiter 是进程内唯一的一份窗口。
var requestLimiter = newRequestLimitLimiter()

// ResetRequestLimits 清空窗口。生产代码不调用；测试用它避免用例互相串味
// （同 balancer.ResetChannelGates 的用法）。
func ResetRequestLimits() {
	requestLimiter.reset()
	requestLimitSettingCache.mu.Lock()
	requestLimitSettingCache.valid = false
	requestLimitSettingCache.mu.Unlock()
}

// admitRequestLimit 是「用户 × 方案 请求次数限制」的统一闸门，由 APIKeyAuth 在
// **鉴权成功后**调一次（不按路径接线，所有出口自动覆盖）。
//
// 返回值：
//   - rejected=true：已经写好 429（含 Retry-After 头与 body，并落了请求日志），
//     调用方立刻 Abort + return，不要再往下走任何闸门；
//   - finish 非 nil：这次请求已被准入，调用方在 handler 跑完之后调它一次（记成功数窗口）。
func admitRequestLimit(c *gin.Context, apiKey model.APIKey, owner model.User) (finish func(), rejected bool) {
	if c == nil || c.Request == nil {
		return nil, false
	}
	// 控制台自助接口（/api/*）与模型清单（GET /v1/models*）不算「转发请求」，不进这道闸：
	// 前者是查用量/用 Key 登录，后者只读本地模型表、一次上游都不打。
	if !requestLimitAppliesToPath(c.Request.URL.Path) {
		return nil, false
	}
	layer := resolveRequestLimit(c, apiKey, owner)
	if layer.unlimited() {
		return nil, false
	}
	key := requestLimitCounterKey{userID: owner.ID, scope: layer.scope}
	if key.userID <= 0 {
		// 没有用户身份的请求（理论上过不了鉴权）不该被一条共享窗口误伤，直接放行。
		return nil, false
	}
	now := requestLimitNow()
	if decision := requestLimiter.guardSuccess(key, layer.maxSuccess, layer.window(), now); !decision.allowed {
		writeRequestLimitRejection(c, layer, decision, apiKey, owner)
		return nil, true
	}
	if decision := requestLimiter.admit(key, layer.maxRequests, layer.window(), now); !decision.allowed {
		writeRequestLimitRejection(c, layer, decision, apiKey, owner)
		return nil, true
	}
	if layer.maxSuccess <= 0 {
		return nil, false
	}
	// 成功数窗口只在准入之后记：状态码由 HTTP 层判定（<400 = 成功；流内错误按成功计）。
	window := layer.window()
	return func() {
		if c.Writer.Status() >= requestLimitSucceededMaxStatus {
			return
		}
		requestLimiter.recordSuccess(key, layer.maxSuccess, window, requestLimitNow())
	}, false
}

// requestLimitAppliesToPath 判断这条路径算不算「转发请求」。
//
// 挂在 APIKeyAuth 上的路由有两类：模型转发（/v1/*、/mj/*、/backend-api/codex/*、
// /responses* 等）与 Key 自助控制台（/api/v1/apikey/stats|login）。只有前者算次数：
// 客户端轮询 /api/v1/apikey/stats 或列模型不该吃掉用户的请求名额。
func requestLimitAppliesToPath(requestPath string) bool {
	cleaned := path.Clean("/" + strings.TrimSpace(requestPath))
	switch {
	case strings.HasPrefix(cleaned, "/api/"):
		return false
	case cleaned == "/v1/models" || strings.HasPrefix(cleaned, "/v1/models/"):
		return false
	}
	return true
}

// writeRequestLimitRejection 写 429：响应头 Retry-After（秒）+ body 里同一个秒数，
// 并落一条运营可见的请求日志（error_code=request_limited）。
//
// 头只在没写过任何字节时写得出；本函数只在进入转发之前被调用，所以实际永远写得出来。
func writeRequestLimitRejection(c *gin.Context, layer requestLimitLayer, decision requestLimitDecision, apiKey model.APIKey, owner model.User) {
	seconds := int((decision.retryAfter + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	if !c.Writer.Written() {
		c.Header("Retry-After", strconv.Itoa(seconds))
	}
	message := requestLimitMessage(layer, decision, seconds)
	requestLimitLogRejection(c, apiKey, owner, message)
	writeRequestLimitErrorBody(c, message)
}

// requestLimitMessage 是给客户端与日志共用的一句话：写清是「哪一层、多少/上限、多久后能再来」。
func requestLimitMessage(layer requestLimitLayer, decision requestLimitDecision, seconds int) string {
	what := "requests"
	if decision.kind == requestLimitKindSuccess {
		what = "successful requests"
	}
	return "request limit exceeded: " + what + " " + strconv.Itoa(decision.current) + "/" + strconv.Itoa(decision.limit) +
		" in " + strconv.Itoa(layer.windowMinutes) + "m (" + layer.label + "), retry after " + strconv.Itoa(seconds) + "s"
}

// writeRequestLimitErrorBody 按入站协议写 429 body：/responses（含 backend-api/codex）
// 走 OpenAI 的 {"error":{message,type,code}} 形状（cursor 的 responses 解析器只认这个），
// 其余维持 octopus 既有的 {code,error_code,message}（与 relay.writeRelayErrorPreStream 同口径）。
func writeRequestLimitErrorBody(c *gin.Context, message string) {
	if c != nil && c.Request != nil && c.Request.URL != nil && requestLimitResponsesPath(c.Request.URL.Path) {
		resp.OpenAIError(c, http.StatusTooManyRequests, "rate_limit_error", requestLimitCode, message)
		return
	}
	resp.ErrorWithCode(c, http.StatusTooManyRequests, requestLimitCode, message)
}

// requestLimitResponsesPath 与 relay.isResponsesInboundPath 同口径（不改 relay 那边，
// 中间件不能 import relay：relay 的测试 import 了本包，反向依赖会成环）。
func requestLimitResponsesPath(requestPath string) bool {
	cleaned := strings.TrimRight(strings.TrimSpace(requestPath), "/")
	if cleaned == "" {
		return false
	}
	return strings.HasSuffix(cleaned, "/responses") || strings.Contains(cleaned, "/responses/")
}

// requestLimitLogRejection 落一条「上游从未被触达」的请求日志（与 relay 的
// savePreRoutingFailureRelayLog 同一套词汇），运营在日志页能按 error_code 找到它。
//
// 行里刻意没有用量、没有渠道、没有上游身份：这次请求一次上游都没打，也不计入统计
// （error_strategy 带 stats_counted=false，op.relayLogExcludedFromModelTelemetry 认这个前缀）。
// 落库失败只记 warn：拒绝本身不能因为日志写不进去而变成 500。
func requestLimitLogRejection(c *gin.Context, apiKey model.APIKey, owner model.User, message string) {
	requestPath := ""
	if c.Request != nil && c.Request.URL != nil {
		requestPath = c.Request.URL.Path
	}
	// request_ip 在本中间件里比这道闸晚一步写进上下文（用户页「客户端指纹」那一段），
	// 所以这里自己解析一次同一口径的客户端 IP，别让日志行丢来源。
	requestIP := c.GetString("request_ip")
	if requestIP == "" {
		requestIP = ResolveClientIP(c)
	}
	relayLog := model.RelayLog{
		UserID:             c.GetInt("user_id"),
		APIKeyID:           c.GetInt("api_key_id"),
		RequestIP:          requestIP,
		Time:               time.Now().Unix(),
		RequestEndpoint:    requestLimitEndpointName(requestPath),
		RequestPath:        requestPath,
		Error:              message,
		ErrorCode:          model.RelayLogErrorCodeRequestLimited,
		ErrorStatus:        http.StatusTooManyRequests,
		ErrorStrategy:      model.RelayLogErrorStrategyLocalRequestLimit,
		UsageSource:        model.RelayLogUsageSourceNoUsage,
		UsageMissingReason: model.RelayLogUsageMissingReasonNoInternalResponse,
	}
	if c.Request != nil {
		relayLog.RequestUserAgent = requestLimitTruncateUserAgent(c.Request.UserAgent())
	}
	// 名字直接从手上这两个对象取（APIKeyAuth 已经把它们读进来了）：少两次缓存/库查询。
	relayLog.RequestAPIKeyName = apiKey.Name
	relayLog.UserName = owner.Username
	if err := op.RelayLogAdd(c.Request.Context(), relayLog); err != nil {
		log.Warnf("failed to save request limited relay log: %v", err)
	}
}

// requestLimitEndpointName 把路径映射成日志里的请求接口名：与 relay.endpointNameForInbound /
// cleanRelayEndpointName 同口径（认得的前几条给短名，其余去前缀后把 / 与 : 换成 _）。
func requestLimitEndpointName(requestPath string) string {
	cleaned := strings.TrimSpace(requestPath)
	switch {
	case cleaned == "/v1/chat/completions" || cleaned == "/chat/completions":
		return "chat"
	case cleaned == "/v1/responses" || cleaned == "/responses" || cleaned == "/backend-api/codex/responses":
		return "responses"
	case cleaned == "/v1/messages":
		return "messages"
	case cleaned == "/v1/embeddings":
		return "embeddings"
	case strings.HasPrefix(cleaned, "/v1beta/"):
		return "gemini_generate_content"
	}
	name := strings.TrimPrefix(cleaned, "/")
	name = strings.TrimPrefix(name, "v1/")
	name = strings.TrimPrefix(name, "v1beta/")
	name = strings.Trim(name, "/")
	name = strings.ReplaceAll(name, ":", "_")
	name = strings.ReplaceAll(name, "/", "_")
	if name == "" {
		return "unknown"
	}
	return name
}

// requestLimitTruncateUserAgent 按 rune 截断到 512（与 relay.truncateUserAgentForLog 同口径）。
func requestLimitTruncateUserAgent(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return ""
	}
	if r := []rune(ua); len(r) > 512 {
		return string(r[:512])
	}
	return ua
}
