package relay

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
)

// 下游限速：按 API Key / 按用户的每分钟请求数硬闸门（next-1129b 第 1 件）。
//
// 这是**渠道 RPM 闸之外**的另一层，作用对象是**下游调用方**而不是上游渠道：
//   - per-key：每把下游 Key 自己的 RPM 上限（api_keys.max_rpm 列）；
//   - per-user：每个下游用户全 Key 合计的 RPM 上限（users.max_rpm 列，new-api 式）。
//
// 两层同时生效、互不替代：Key 这一层过了但用户合计满了，照样拒——照抄 sub2api
// backend/internal/service/billing_cache_service.go:925-1013 的 checkRPM
// 「(用户,分组) 与 user 级并行，任一超限即拒」，以及 claude-code-hub-learning
// src/app/v1/_lib/proxy/rate-limit-guard.ts:39-230 的 ProxyRateLimitGuard
// 「Key 层 → User 层 在同一道 guard 里逐层判」。
//
// 口径照抄（都是滑动 60 秒窗口，与渠道 RPM 闸同一口径）：
//   - 记账与判定照 claude-code-hub-learning src/lib/rate-limit/service.ts:1461-1524 的
//     checkUserRPM：zremrangebyscore(key, "-inf", now-60000) 清窗 → zcard 数当前条数
//     → 到上限就拒 → 没到就 zadd 记当次。落地成单进程内存 ring（他们是 Redis），
//     与 balancer/channel_gate.go 的 rpmWindow 同一套 prune/append 写法。
//     他们 Redis 不可用时 fail-open；我们内存实现没有这个故障域，语义 fail-closed。
//   - 判定位置照 claude-code-hub-learning src/app/v1/_lib/proxy/rate-limit-guard.ts:39-230：
//     鉴权之后、转发上游之前——请求连候选渠道都不选，一次上游都不打。
//   - 429 + Retry-After 照 claude-code-hub-learning src/app/v1/_lib/proxy/error-handler.ts:600-668
//     的 buildRateLimitResponse / calculateRetryAfter：秒数向上取整；滚动窗口没有确定的
//     重置时刻，所以按「窗口里最早那笔记账滑出去还要多久」算（同函数对固定窗口算
//     resetTime-now 的做法）。头名与状态码同时对齐 new-api-learning
//     middleware/rate-limit.go:140-146 的 writeRateLimited（429 + Retry-After）与
//     :219-247 的 userRateLimitFactory（按已认证的 user id 计数，不是按 IP）。
//
// 语义边界（用户拍板）：
//   - 超限**不熔断**：这里根本不碰渠道/熔断状态，上游一次都没被打；
//   - 不计渠道失败、**不进救援换渠道**：判定发生在 selectRouteGroup 之前，
//     请求没走到候选迭代器/救援链就 429 收口；
//   - **0 = 不限**：这一层直接放行，且连计数都不记（不占内存、不计数）；
//   - 记账发生在**准入那一刻**（new-api/sub2api 的「判定即 INCR」同口径）：准入之后
//     转发失败也不退还——这一层管的是「调用频率」，不是「成功次数」。
const (
	// downstreamRPMWindow 是两层共用的滑动窗口长度：60 秒，与渠道 RPM 闸
	// （balancer.channelGateWindowNanos）同一口径。
	downstreamRPMWindow = 60 * time.Second

	// 超限终态：429 + rate_limit_error，code 区分是哪一层挡的，方便日志/客户端分辨
	// 「换把 Key 就行」还是「换个用户/等一等」。
	downstreamRPMKeyCode   = "key_rpm_limit_exceeded"
	downstreamRPMUserCode  = "user_rpm_limit_exceeded"
	downstreamRPMLimitType = "rate_limit_error"
)

// 下游限速用的上下文键：APIKeyAuth 写、relay 主链读。
// 与 middleware.APIKeyRPMLimitContextKey / middleware.UserRPMLimitContextKey 同值
// （downstream_rpm_test.go 里有断言，改名不会静默失联）。值是 int，0 = 不限。
const (
	apiKeyRPMLimitContextKey = "api_key_rpm_limit"
	userRPMLimitContextKey   = "user_rpm_limit"
)

// downstreamRPMNow 是时钟缝：测试把 60 秒窗口拨过去（不必真等一分钟），生产就是 time.Now。
var downstreamRPMNow = time.Now

// downstreamRPMWindowRing 是一个实体（一把 Key / 一个用户）的滑动窗口记账。
// marks 按时间单调追加，prune 从头部摘掉滑出窗口的记录——与 channelGate.rpmWindow
// 同一个形状，也与 service.ts 的 zremrangebyscore+zadd 等价。
type downstreamRPMWindowRing struct {
	marks []int64 // unix nano
}

// prune 清掉 <= cutoff 的记账（调用方保证 60 秒窗口外的都 <= cutoff）。
func (w *downstreamRPMWindowRing) prune(cutoff int64) {
	trim := 0
	for trim < len(w.marks) && w.marks[trim] <= cutoff {
		trim++
	}
	if trim > 0 {
		w.marks = append([]int64(nil), w.marks[trim:]...)
	}
}

// retryAfter 返回「窗口里最早那笔记账滑出窗口还要多久」：这就是这次被拒后最早能再来的
// 时间。滚动窗口没有固定重置点，只能按最早那笔算（同 error-handler.ts:665-672 的
// 「离重置还有多少秒」）。至少 1 秒，别给客户端一个可以立刻重试的 0。
func (w *downstreamRPMWindowRing) retryAfter(now int64) time.Duration {
	if len(w.marks) == 0 {
		return time.Second
	}
	wait := time.Duration(w.marks[0] + int64(downstreamRPMWindow) - now)
	if wait < time.Second {
		return time.Second
	}
	return wait
}

// downstreamRPMLimiter 是一层限速的全部窗口：键是实体 ID（apiKeyID 或 userID）。
// 只给配了 >0 上限的实体建表项：0=不限的 key/user 一个字节都不占。
type downstreamRPMLimiter struct {
	mu      sync.Mutex
	windows map[int]*downstreamRPMWindowRing
}

func newDownstreamRPMLimiter() *downstreamRPMLimiter {
	return &downstreamRPMLimiter{windows: make(map[int]*downstreamRPMWindowRing)}
}

// downstreamRPMDecision 是一次判定的结果（拒绝时带上 current/limit/retryAfter 供文案用）。
type downstreamRPMDecision struct {
	allowed    bool
	current    int
	limit      int
	retryAfter time.Duration
}

// admit 在同一把锁里做完「清窗 → 数数 → 判定 → 记账」：并发请求不会一起挤过上限。
// limit<=0 表示这一层不限：直接放行且不建表项、不记账。
//
// 拒绝时**不**记账：被挡的请求不占名额，否则一个一直重试的客户端会把窗口永远撑满，
// 越重试越出不来（这也与 sub2api/new-api 的「够数就拒、不再 INCR」一致）。
func (l *downstreamRPMLimiter) admit(id, limit int, now time.Time) downstreamRPMDecision {
	if l == nil || id <= 0 || limit <= 0 {
		return downstreamRPMDecision{allowed: true}
	}
	nowNano := now.UnixNano()
	cutoff := nowNano - int64(downstreamRPMWindow)

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = make(map[int]*downstreamRPMWindowRing)
	}
	window, ok := l.windows[id]
	if !ok {
		window = &downstreamRPMWindowRing{}
		l.windows[id] = window
	}
	window.prune(cutoff)
	if len(window.marks) >= limit {
		return downstreamRPMDecision{current: len(window.marks), limit: limit, retryAfter: window.retryAfter(nowNano)}
	}
	window.marks = append(window.marks, nowNano)
	return downstreamRPMDecision{allowed: true, current: len(window.marks), limit: limit}
}

// reset 清空整层（测试防串味用）。
func (l *downstreamRPMLimiter) reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.windows = make(map[int]*downstreamRPMWindowRing)
}

// 两层各一份进程内窗口：Key 层与 User 层互不共享计数。
var (
	downstreamKeyRPMLimiter  = newDownstreamRPMLimiter()
	downstreamUserRPMLimiter = newDownstreamRPMLimiter()
)

// ResetDownstreamRPMLimits 清空两层内存窗口。生产代码不调用；测试用它避免用例互相串味
// （同 balancer.ResetChannelGates）。
func ResetDownstreamRPMLimits() {
	downstreamKeyRPMLimiter.reset()
	downstreamUserRPMLimiter.reset()
}

// rejectDownstreamRPMLimit 是 relay 主链的下游限速准入点：**鉴权之后、选渠道之前**
// 调一次（见 handlerImpl）。返回 true 表示已经拒了——429 响应（含 Retry-After 头
// 和 body 里的秒数）已经写好，调用方立刻 return，不要再选渠道、不要进救援链。
//
// 上限来自 APIKeyAuth 写进上下文的 api_keys.max_rpm / users.max_rpm：中间件本来就把
// Key 和 owner 读在手上，不必为每个请求再查一次库。两侧都没配（都是 0）时连时钟都不读。
//
// 两层都按「发起的请求」计数：Key 层记了账但 User 层拒了的那一次，Key 那一笔留在窗口里
// （sub2api billing_cache_service.go:956-1000 也是先增 group 计数再判 user 级），所以
// 一直硬撞用户上限的客户端会连自己的 Key 名额一起用掉——两层口径一致，恢复靠窗口滑动。
func rejectDownstreamRPMLimit(c *gin.Context, inboundType inbound.InboundType) bool {
	if c == nil {
		return false
	}
	keyLimit := c.GetInt(apiKeyRPMLimitContextKey)
	userLimit := c.GetInt(userRPMLimitContextKey)
	if keyLimit <= 0 && userLimit <= 0 {
		return false
	}
	now := downstreamRPMNow()
	// Key 层先判（更细、更快换掉就能过），再判 User 层（全 Key 合计的天花板）。
	if decision := downstreamKeyRPMLimiter.admit(c.GetInt("api_key_id"), keyLimit, now); !decision.allowed {
		writeDownstreamRPMRejection(c, inboundType, "API key", downstreamRPMKeyCode, decision)
		return true
	}
	if decision := downstreamUserRPMLimiter.admit(c.GetInt("user_id"), userLimit, now); !decision.allowed {
		writeDownstreamRPMRejection(c, inboundType, "user", downstreamRPMUserCode, decision)
		return true
	}
	return false
}

// writeDownstreamRPMRejection 写 429：响应头 Retry-After（秒）+ body 里同一个秒数。
// body 也带秒数是因为不是每个客户端都读头（error-handler.ts:600-668 的
// buildRateLimitResponse 同样把 current/limit/reset 这些信息放进 body）。
//
// 头只在没提交过任何字节时写得出（与 relay.go 里 channel_rate_limited 同一个约束）；
// 本函数只在进入转发之前被调用，所以实际永远写得出来。
func writeDownstreamRPMRejection(c *gin.Context, inboundType inbound.InboundType, scope, code string, decision downstreamRPMDecision) {
	seconds := int((decision.retryAfter + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	if !c.Writer.Written() {
		c.Header("Retry-After", strconv.Itoa(seconds))
	}
	message := fmt.Sprintf("%s rpm limit exceeded (%d/%d requests in the last %ds), retry after %ds",
		scope, decision.current, decision.limit, int(downstreamRPMWindow/time.Second), seconds)
	writeRelayErrorPreStream(c, inboundType, http.StatusTooManyRequests, downstreamRPMLimitType, code, message)
}
