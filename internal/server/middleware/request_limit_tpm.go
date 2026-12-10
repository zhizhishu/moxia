package middleware

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
)

// TPM（每分钟 Token 数）窗口。
//
// 口径：**固定 60 秒滑动窗口**，按 (用户, 有效方案 ID) 记账，与请求数 / 成功数窗口同一套桶
// 身份（见 request_limit.go 文件头 R10/R18）：换 Key 不换方案 = 同一条窗口，换方案分桶，
// 绝不把两个方案或两个人的 token 串到一起。0 = 不限（一个表项都不建）。
//
// 三层都可以配 TPM（users.request_limit_tpm / access_plans.request_limit_tpm / 全站默认的
// max_tpm）：它与其他三档一样，方案里 > 0 的覆盖全站默认，用户层开着就盖住前两层。用户层是
// 完整配置：全站总开关关着、设置读不出来都不影响它（快路径在 request_limit.go 的
// resolveRequestLimit；TPM-only 的层也绕不过去，因为 requestLimitLayer.unlimited() 认 maxTPM）。
//
// 记账走「准入时只判、终态时按真实用量记账」：准入（APIKeyAuth 出口）不知道这次要用多少
// token，只有在响应回来、拿到 usage 之后才知道 —— 所以 request_limit.go 里只有一个挂载点
// admitRequestLimitTokens，真实用量由 relay 的终态记账调 RequestLimitRecordTokens
// （metrics_persist.go / raw_protocol_log.go，紧挨 RequestLimitSettleTerminal）。
//
// 进程内表：重启清零、多副本不合计，上限按副本数放大 —— 与请求数窗口、渠道闸同一条既有
// 架构口径，不在这里另起一套 Redis（报告 R12）。
//
// 本文件还住了两段从 request_limit.go 挪出来的逻辑（那个文件有 archguard 1366 行上限，
// 不能再堆新代码）：用户层配置的构造 userRequestLimitLayer、以及 429/日志共用的文案
// requestLimitMessage（TPM 与并发两档的措辞在这里补上）。RPM 与成功数的措辞逐字未改。

const (
	// requestLimitTPMWindow 是 TPM 的固定窗口：60 秒。与界面上的「每分钟 Token 数」一致，
	// 不跟用户自己的统计周期（分钟）走 —— TPM 本来就是「每分钟」。
	requestLimitTPMWindow = time.Minute

	// requestLimitTPMPurgeInterval 是「扫一遍过期 token 记账」的最小间隔：清理是顺带的，
	// 不必每个请求都全表扫一遍（与 requestLimitPurgeInterval 同一条取舍）。
	requestLimitTPMPurgeInterval = time.Minute

	// requestLimitTPMMaxBuckets 是 token 表的上限：到顶后淘汰「最久没动」的桶。
	// fail-open 的理由与请求数窗口一致：表满就 429 全站，比让被淘汰的那个桶从头计数
	// （最多多给一个窗口的额度）糟糕得多。
	requestLimitTPMMaxBuckets = requestLimitMaxBuckets
)

// requestLimitKindTokens 是「被 TPM 挡下」的判定类型（429 文案与请求日志用）。
const requestLimitKindTokens = "tokens"

// userRequestLimitLayer 构造「用户独立限速」这一层（原先写在 request_limit.go 的
// resolveRequestLimit 里，挪到这里与 TPM 的默认口径放在一起看）。
//
// 调用方已经判过 owner.RequestLimitEnabled：开着就无视方案与全站默认、也不看全站总开关，
// 只按用户自己这几项。统计周期没填（0）时分两种情形：**配了 RPM / TPM / 最大并发** 的新形态
// 把 0 读成「每分钟」= 1 分钟（界面上也只填这几项）；旧形态（只配成功数 / 什么都没配）保持既有
// 口径，回退全站默认周期（globalWindow，调用方保证 >= RequestLimitMinWindowMinutes），
// 不把旧人的窗口惄惄变严。
func userRequestLimitLayer(owner model.User, globalWindow int) requestLimitLayer {
	windowMinutes := owner.RequestLimitWindowMinutes
	if windowMinutes < model.RequestLimitMinWindowMinutes {
		if owner.RequestLimitRequests > 0 || owner.RequestLimitTPM > 0 || owner.RequestLimitMaxConcurrent > 0 {
			windowMinutes = model.RequestLimitMinWindowMinutes
		} else {
			windowMinutes = globalWindow
		}
	}
	return requestLimitLayer{
		label:         "user exception",
		windowMinutes: windowMinutes,
		maxRequests:   owner.RequestLimitRequests,
		maxSuccess:    owner.RequestLimitSuccess,
		maxTPM:        owner.RequestLimitTPM,
		maxConcurrent: owner.RequestLimitMaxConcurrent,
	}
}

// requestLimitTokenMark 是一笔 token 记账：什么时候（unix nano）花掉多少 token。
// 只增不改：滑窗按时间淘汰整笔，不做部分扣减。
type requestLimitTokenMark struct {
	at     int64
	tokens int64
}

// requestLimitTokenWindow 是一个 (用户, 有效方案) 桶的 60 秒滑窗。
//
// 与请求数窗口同构（marks 按时间单调追加、只从头部摘过期记录），但记的是 token 数而不是
// 笔数：准入看 usedTokens >= maxTPM，记账发生在请求终态（拿到真实 input + output）之后。
// lastTouch 只为「过期桶清理 + 表满淘汰」服务，不参与判定。
type requestLimitTokenWindow struct {
	marks     []requestLimitTokenMark
	lastTouch int64
}

// prune 摘掉滑出窗口的记账（cutoff 之前的都过期）。
func (w *requestLimitTokenWindow) prune(cutoff int64) {
	trim := 0
	for trim < len(w.marks) && w.marks[trim].at <= cutoff {
		trim++
	}
	if trim > 0 {
		w.marks = append([]requestLimitTokenMark(nil), w.marks[trim:]...)
	}
}

// usedTokens 是窗口里还剩多少 token（调用方保证已经 prune 过）。
func (w *requestLimitTokenWindow) usedTokens() int64 {
	total := int64(0)
	for _, mark := range w.marks {
		total += mark.tokens
	}
	return total
}

// retryAfter 是「最早一笔滑出还要多久」：滚动窗口没有固定重置点，只能按记账时刻算。
// 至少 1 秒（与请求数窗口同口径）：客户端按 0 秒重试没有意义。
func (w *requestLimitTokenWindow) retryAfter(now int64) time.Duration {
	if len(w.marks) == 0 {
		return time.Second
	}
	wait := time.Duration(w.marks[0].at + int64(requestLimitTPMWindow) - now)
	if wait < time.Second {
		return time.Second
	}
	return wait
}

// requestLimitTokenLimiter 是进程内唯一的一份 token 窗口表（重启清零，见文件头）。
type requestLimitTokenLimiter struct {
	mu        sync.Mutex
	buckets   map[requestLimitCounterKey]*requestLimitTokenWindow
	lastPurge int64
}

func newRequestLimitTokenLimiter() *requestLimitTokenLimiter {
	return &requestLimitTokenLimiter{buckets: make(map[requestLimitCounterKey]*requestLimitTokenWindow)}
}

// requestLimitTokens 是进程内唯一的一份 token 表；ResetRequestLimits 会一并清空它。
var requestLimitTokens = newRequestLimitTokenLimiter()

// reset 清空全部 token 窗口（测试防串味用；生产不调用）。
func (l *requestLimitTokenLimiter) reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buckets = make(map[requestLimitCounterKey]*requestLimitTokenWindow)
	l.lastPurge = 0
}

// admit 判一次准入：窗口里已经用掉 >= maxTPM 就拒。它不建桶、不记账 —— 桶由记账那一步
// （终态拿到真实 token 之后）才建，准入只看已经发生的事实。
//
// 时间在锁内取（与请求数窗口同口径）：并发下「谁先记账」与「谁的时间戳更早」一定同序。
func (l *requestLimitTokenLimiter) admit(key requestLimitCounterKey, maxTPM int) (requestLimitDecision, bool) {
	if l == nil || maxTPM <= 0 {
		return requestLimitDecision{allowed: true}, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := requestLimitNow().UnixNano()
	l.purgeLocked(now)
	allowed := requestLimitDecision{allowed: true, limit: maxTPM, kind: requestLimitKindTokens}
	entry := l.buckets[key]
	if entry == nil {
		return allowed, true
	}
	entry.lastTouch = now
	entry.prune(now - int64(requestLimitTPMWindow))
	used := entry.usedTokens()
	if used >= int64(maxTPM) {
		return requestLimitDecision{
			current:    int(used),
			limit:      maxTPM,
			retryAfter: entry.retryAfter(now),
			kind:       requestLimitKindTokens,
		}, false
	}
	allowed.current = int(used)
	return allowed, true
}

// record 记一笔真实用量：窗口里追加 (now, tokens)，并顺手清掉过期记录。
//
// 重复上报挡在 requestLimitTokenSink 那一层（一次请求只记一笔）；桶身份是
// (用户, 有效方案 ID)，与请求数窗口同一口径。
func (l *requestLimitTokenLimiter) record(key requestLimitCounterKey, tokens int64) {
	if l == nil || tokens <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := requestLimitNow().UnixNano()
	l.purgeLocked(now)
	if l.buckets == nil {
		l.buckets = make(map[requestLimitCounterKey]*requestLimitTokenWindow)
	}
	entry := l.buckets[key]
	if entry == nil {
		for len(l.buckets) >= requestLimitTPMMaxBuckets {
			l.evictOldestLocked()
		}
		entry = &requestLimitTokenWindow{}
		l.buckets[key] = entry
	}
	entry.lastTouch = now
	entry.prune(now - int64(requestLimitTPMWindow))
	entry.marks = append(entry.marks, requestLimitTokenMark{at: now, tokens: tokens})
}

// purgeLocked 每 requestLimitTPMPurgeInterval 扫一遍表，把「窗口里一笔都不剩」的桶删掉：
// 进程内表不能无限长（与请求数窗口同一套清理，报告 R12）。调用方必须已持有 l.mu。
func (l *requestLimitTokenLimiter) purgeLocked(now int64) {
	if now-l.lastPurge < int64(requestLimitTPMPurgeInterval) {
		return
	}
	l.lastPurge = now
	for key, entry := range l.buckets {
		entry.prune(now - int64(requestLimitTPMWindow))
		if len(entry.marks) == 0 {
			delete(l.buckets, key)
		}
	}
}

// evictOldestLocked 在表满时淘汰「最久没动」的桶。调用方必须已持有 l.mu。
func (l *requestLimitTokenLimiter) evictOldestLocked() {
	var oldestKey requestLimitCounterKey
	var oldest int64
	found := false
	for key, entry := range l.buckets {
		if !found || entry.lastTouch < oldest {
			oldestKey, oldest, found = key, entry.lastTouch, true
		}
	}
	if !found {
		return
	}
	delete(l.buckets, oldestKey)
}

// requestLimitTokenCtxKey 是**请求上下文**里的 token 记账口：准入时写一次（见
// admitRequestLimitTokens），relay 的终态记账只有 ctx，靠这个键把 (用户, 方案) 桶传出去
// （与成功位的 requestLimitTerminalCtxKey 同一种送达方式）。
type requestLimitTokenCtxKey struct{}

// requestLimitTokenSink 是一条请求的 token 记账口。
//
// 记账必须在一次请求里只生效一次：token 是在**响应**里拿到的（真实 input + output），而终态
// 记账可能被两条路径各报一遍，重复上报会把同一次用量记两遍。所以这里和成功位一样是
// 「一次性」对象：先抢到的那一次为准，后到的直接丢掉。
type requestLimitTokenSink struct {
	key requestLimitCounterKey
	mu  sync.Mutex
	// settled 只在本锁内读写：「只记一笔」这个判断必须在同一把锁里做。
	settled bool
}

// record 记一次（幂等）：只有第一次真的写进窗口。
func (s *requestLimitTokenSink) record(tokens int64) {
	if s == nil || tokens <= 0 {
		return
	}
	s.mu.Lock()
	if s.settled {
		s.mu.Unlock()
		return
	}
	s.settled = true
	s.mu.Unlock()
	// 不持 sink.mu 去拿 limiter.mu：两把锁不同时持有。
	requestLimitTokens.record(s.key, tokens)
}

// RequestLimitRecordTokens 由 relay 的终态记账调（metrics_persist.go 与 raw_protocol_log.go，
// 紧挨 RequestLimitSettleTerminal），用**这次请求真实的** input + output token 记账。
//
//   - tokens <= 0 或这次请求没有本次限速上下文（闸关、用户没配 TPM、端点不产生 token）→ 空操作；
//   - 一次请求只记一笔（见 requestLimitTokenSink），重复调用幂等，不会把同一次用量记两遍；
//   - 桶是 (用户, 有效方案 ID)，与请求数 / 成功数窗口同一口径，不串桶。
func RequestLimitRecordTokens(ctx context.Context, tokens int64) {
	if tokens <= 0 || ctx == nil {
		return
	}
	sink, ok := ctx.Value(requestLimitTokenCtxKey{}).(*requestLimitTokenSink)
	if !ok {
		return
	}
	sink.record(tokens)
}

// admitRequestLimitTokens 是 TPM 在 admitRequestLimit 里的**唯一**挂载点
// （request_limit.go 只留一处薄调用，逻辑全在这里）。
//
// 调用顺序是「先 TPM、后请求数/成功数」：被 TPM 挡下的这一发不该顺带吃掉一个请求数名额
// （被拒的请求不消耗额度，报告 R1）。
//
// 返回 true = 已经写好 429（Retry-After + body + 请求日志），调用方立刻 Abort + return；
// 返回 false = 放进来了：把这次请求的 token 记账口挂到**请求上下文**上，等终态记账上报真实
// 用量。即使 maxSuccess<=0（没有成功位、slot==nil）也必须挂：TPM 与成功数是两条独立的账。
func admitRequestLimitTokens(c *gin.Context, key requestLimitCounterKey, layer requestLimitLayer, planID int, apiKey model.APIKey, owner model.User) bool {
	if c == nil || c.Request == nil || layer.maxTPM <= 0 {
		return false
	}
	if decision, allowed := requestLimitTokens.admit(key, layer.maxTPM); !allowed {
		// 429 文案里的窗口固定写 1 分钟：TPM 的窗口就是 60 秒，不跟用户的统计周期走。
		layer.windowMinutes = model.RequestLimitMinWindowMinutes
		writeRequestLimitRejection(c, layer, decision, planID, apiKey, owner)
		return true
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestLimitTokenCtxKey{}, &requestLimitTokenSink{key: key}))
	return false
}

// requestLimitMessage 是给客户端与日志共用的一句话：写清是「哪一层、哪个桶、多少/上限、
// 多久后能再来」。
//
// 从 request_limit.go 挪到这里（那个文件有 1366 行上限，见本文件头）：TPM 与并发的 429 也用它，
// 而这两档的措辞属于本文件。RPM / 成功数三档的措辞与字段顺序逐字未改。
func requestLimitMessage(layer requestLimitLayer, decision requestLimitDecision, planID int, seconds int) string {
	what := "requests"
	window := " in " + strconv.Itoa(layer.windowMinutes) + "m"
	switch decision.kind {
	case requestLimitKindSuccess:
		what = "successful requests"
	case requestLimitKindSuccessInFlight:
		// 在途占满：已完成数还没到上限，当前数目是「已完成 + 在途」。
		what = "successful requests in flight"
	case requestLimitKindSuccessCapacity:
		what = "successful request windows"
	case requestLimitKindTokens:
		what = "tokens"
	case requestLimitKindConcurrent:
		// 并发不看周期：限制的是此刻同时在途的几个位，没有「多久滑出」这回事
		// （腾位靠别人的请求返回，Retry-After 固定 1 秒）。
		what = "concurrent"
		window = ""
	}
	return "request limit exceeded: " + what + " " + strconv.Itoa(decision.current) + "/" + strconv.Itoa(decision.limit) +
		window + " (" + layer.label + ", bucket " + requestLimitBucketLabel(planID) +
		"), retry after " + strconv.Itoa(seconds) + "s"
}
