package middleware

import (
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
)

// 最大并发（同时在途的请求数）——「用户 × 方案 请求次数限制」的第四档，也是 admitRequestLimit
// 里的**第一道**闸。
//
// 口径：**按 (用户, 有效方案 ID) 计在途位**，与请求数 / 成功数 / TPM 窗口同一套桶身份
// （见 request_limit.go 文件头 R10/R18）：换 Key 不换方案 = 同一条在途计数，换方案分桶，
// 绝不把两个方案或两个人的并发算到一起。0 = 不限（一个位都不占）。
//
// 为什么在进程内用互斥锁而不是 Redis：与请求数 / 成功数 / TPM 三张表同一条既有架构口径
// （报告 R12）——单实例内存就是硬上限，重启清零、多副本不合计，上限按副本数放大。参考实现
// （reference/repos/sub2api-learning 的 concurrency_service.go）用 Redis 有序集合是为了跨副本
// 合计与进程崩溃后的槽位过期清理；本仓没有 Redis，也没有「跨副本合计」这条需求。
//
// 位为什么不需要过期清理：在途位有确定的借还点（准入占位、handler 返回归还），不像滑窗记账
// 要等时间滑出。表里只在「还有在途请求」时留条目，归零即删（见 release），所以既不需要
// 桶数上限，也不需要后台清扫；进程崩了就是进程没了，重启后 map 本来就是空的。
//
// 借用/归还的五条路径都必须回到 0（见 admitRequestLimit 与 auth.go 的 defer）：
// 正常返回、业务失败、客户端取消、handler panic、以及被后面几道闸（TPM / 请求数 / 成功数）
// 挡下时的当场回滚。漏一条就是把位永久漏掉，慢慢把这个人（这个方案）锁死。

// requestLimitKindConcurrent 是「被最大并发挡下」的判定类型（429 文案与请求日志用）。
const requestLimitKindConcurrent = "concurrent"

// requestLimitConcurrencyLimiter 是进程内唯一的一份在途位表（重启清零，见文件头）。
type requestLimitConcurrencyLimiter struct {
	mu       sync.Mutex
	inFlight map[requestLimitCounterKey]int
	// gen 是「表被整体重置过几次」的代次：reset 之后旧槽位的 release 一律作废，不能去减
	// 新一轮里别人刚占下的位（ResetRequestLimits 只给测试用，但漏减比多减更难查）。
	gen uint64
}

func newRequestLimitConcurrencyLimiter() *requestLimitConcurrencyLimiter {
	return &requestLimitConcurrencyLimiter{inFlight: make(map[requestLimitCounterKey]int)}
}

// requestLimitConcurrency 是进程内唯一的一份在途位表；ResetRequestLimits 会一并清空它。
var requestLimitConcurrency = newRequestLimitConcurrencyLimiter()

// reset 清空全部在途位（测试防串味用；生产不调用）。
func (l *requestLimitConcurrencyLimiter) reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inFlight = make(map[requestLimitCounterKey]int)
	l.gen++
}

// inFlightOf 只读地取一个桶当前的在途数（用例断言泄漏用）。
func (l *requestLimitConcurrencyLimiter) inFlightOf(key requestLimitCounterKey) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inFlight[key]
}

// acquire 占一个并发位：桶里在途数 >= max 就拒（retryAfter 固定 1 秒：腾位靠别人的请求
// 返回，不是等某一笔记账到期，窗口算式给不出意义）。max<=0 = 这一层不限，直接放行且不占位。
func (l *requestLimitConcurrencyLimiter) acquire(key requestLimitCounterKey, max int) (requestLimitDecision, *requestLimitConcurrencySlot) {
	if l == nil || max <= 0 {
		return requestLimitDecision{allowed: true}, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inFlight == nil {
		l.inFlight = make(map[requestLimitCounterKey]int)
	}
	current := l.inFlight[key]
	if current >= max {
		return requestLimitDecision{
			current:    current,
			limit:      max,
			retryAfter: time.Second,
			kind:       requestLimitKindConcurrent,
		}, nil
	}
	l.inFlight[key] = current + 1
	return requestLimitDecision{allowed: true, current: current + 1, limit: max, kind: requestLimitKindConcurrent},
		&requestLimitConcurrencySlot{limiter: l, key: key, gen: l.gen}
}

// requestLimitConcurrencySlot 是一次「并发位」的在途预留。
//
// 与成功位（requestLimitSuccessSlot）同一种一次性对象，但持有的是**在途计数**而不是成功数：
// 无论成败，请求结束时都必须归还，所以它被合进 requestLimitFinish 的收口里。
type requestLimitConcurrencySlot struct {
	limiter *requestLimitConcurrencyLimiter
	key     requestLimitCounterKey
	gen     uint64
	once    sync.Once
}

// release 归还在途位（幂等、nil 安全）：重复归还、reset 之后归还都是空操作。
func (s *requestLimitConcurrencySlot) release() {
	if s == nil || s.limiter == nil {
		return
	}
	s.once.Do(func() {
		s.limiter.release(s.key, s.gen)
	})
}

// release 减一个在途位：归零即删表项（文件头：表里只留还在途的桶），绝不记负数。
func (l *requestLimitConcurrencyLimiter) release(key requestLimitCounterKey, gen uint64) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if gen != l.gen {
		// 这一位是 reset 之前占的：表已经换了一轮，减它就是减别人刚占的位。
		return
	}
	current, ok := l.inFlight[key]
	if !ok {
		// 表项已经不在了（未建过桶，或 reset 清过）：不凭空造桶，也不记负数。
		return
	}
	if current <= 1 {
		delete(l.inFlight, key)
		return
	}
	l.inFlight[key] = current - 1
}

// admitRequestLimitConcurrency 是并发的**唯一**挂载点（request_limit.go 只留一处薄调用）。
//
// 调用顺序是「先并发、再 TPM、最后请求数/成功数」：被前一道挡下的这一发不该顺带吃掉后面
// 任何一道的名额（被拒的请求不消耗额度，报告 R1）。所以这里的拒绝直接写 429 返回，调用方
// 不再往下走；反过来，后面几道拒了之后调用方必须把这里的位还回来（admitRequestLimit 里的
// concurrency.release()）。
//
// 返回 true = 已经写好 429（Retry-After + body + 请求日志），调用方立刻 Abort + return。
func admitRequestLimitConcurrency(c *gin.Context, key requestLimitCounterKey, layer requestLimitLayer, planID int, apiKey model.APIKey, owner model.User) (*requestLimitConcurrencySlot, bool) {
	if c == nil || c.Request == nil || layer.maxConcurrent <= 0 {
		return nil, false
	}
	decision, slot := requestLimitConcurrency.acquire(key, layer.maxConcurrent)
	if decision.allowed {
		return slot, false
	}
	writeRequestLimitRejection(c, layer, decision, planID, apiKey, owner)
	return nil, true
}

// requestLimitFinish 把「成功位结算」与「并发位归还」合成 handler 返回时的那一次收口。
//
// 两个都 nil 时返回 nil：调用方（auth.go）保持既有的「不需要收口就没有回调」形状，既有
// 零上限 / 闸关着 / 不计数那些路径一个字节都没变。
func requestLimitFinish(c *gin.Context, state *requestLimitTerminalState, slot *requestLimitConcurrencySlot) func() {
	if state == nil && slot == nil {
		return nil
	}
	return func() {
		if state != nil {
			state.settleAuto(c)
		}
		slot.release()
	}
}
