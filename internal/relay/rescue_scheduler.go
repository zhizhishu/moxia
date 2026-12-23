package relay

import (
	"errors"
	"math/rand/v2"
	"time"

	"github.com/zhizhishu/moxia/internal/relay/intervention"
)

// 三档（direct / gentle / standard）统一的自动救援调度器。
//
// 为什么要有它：救援节奏原先分散在三处，各算一套等待——rescue_retry_pacing.go 的固定
// 1s 轮次、relay_entry_retry.go 里「只有非无熔断才守 Retry-After floor」的例外、
// plan_rescue_pacing.go 的档内成员恢复等待；谁先算谁就把别人的下限覆盖掉（档内等待
// 直接替换 backoff，无熔断渠道直接跳过 floor）。这里只保留一个决策点：
//
//  1. 名义等待 min(8s, 500ms×2^(round-1))，叠加 [0,20%] 的非负抖动（可注入 0）；
//  2. 上游 Retry-After 收到时换算成**绝对** not-before 时刻保存，一律参与取 max，不分渠道
//     熔断档位；它落在窗口截止或之后就不再派发，直接按最终失败收尾（重打只会再吃一次拒绝）；
//  3. 本地恢复等待（档内成员冷却/熔断剩余）同样参与取 max，同样只在窗口内等到点；
//  4. 名义等待触及截止且 D 前还剩 ≥500ms 时，最后一次收紧到 D-200ms 与上游 not-before
//     中较晚的时刻；不足 500ms 就按窗口耗尽收尾（禁止再派 ≠ 已经到点）；
//  5. 截止 D = min(首失败时刻 S + 救援窗口, 请求总截止) 是绝对时刻。任何重入都不得用
//     「现在还剩多少」重新折算（旧实现是 S+min(窗口, 现在剩余)，重入时把已经过去的
//     时长又扣一次，等于提前收窗）；
//  6. 救援轮次（rounds）只在真正发出上游请求时 +1（noteDispatch），等待/建迭代器/
//     候选全被本地准入跳过都只推进 decisionSeq，不进 rounds（A13/C13）。
//
// 五种停手由 next() 一次判完：客户端断开、已写业务内容、窗口/总钟用完、错误确定不可救、
// 管理员关闭救援（relay_intervention_enabled=false 或预算=0）。停手原因不是「需要上游
// 未受理证据」之类的额外闸门——纯推理重发是用户明确接受的代价。
const (
	// rescueBaseWait 是第一轮救援的名义等待，之后每轮翻倍。
	rescueBaseWait = 500 * time.Millisecond
	// rescueMaxWait 是本地退避上限；它只管本地退避，绝不截短上游 Retry-After。
	rescueMaxWait = 8 * time.Second
	// rescueJitterRatio 是叠加在名义等待上的抖动上限（非负、有界）。
	rescueJitterRatio = 0.2
	// rescueFinalAttemptMinRemaining / rescueFinalAttemptLead 是「最后一次机会」的收紧口径：
	// 下一次名义退避越过截止 D 时，只要 D 之前还剩 ≥500ms，就把最后一次等待收紧到
	// D-200ms 再发一次，而不是把窗口内的最后一次机会白白扔掉；不足 500ms 才直接收尾。
	rescueFinalAttemptMinRemaining = 500 * time.Millisecond
	rescueFinalAttemptLead         = 200 * time.Millisecond
)

// rescueJitterSource 是抖动源，返回 [0,1)。测试注入 0 即可得到可断言的精确退避轨迹；
// 默认均匀分布，保证同一批成员的等待不会永远对齐。
var rescueJitterSource = rand.Float64

// rescueStopReason 是「为什么不再派发」的唯一枚举，供日志与测试断言。
type rescueStopReason string

const (
	rescueStopAdminDisabled   rescueStopReason = "admin_disabled"
	rescueStopClientGone      rescueStopReason = "client_gone"
	rescueStopCommitted       rescueStopReason = "business_committed"
	rescueStopUnrecoverable   rescueStopReason = "unrecoverable"
	rescueStopNoTarget        rescueStopReason = "no_dispatchable_target"
	rescueStopWindowExhausted rescueStopReason = "window_exhausted"
	rescueStopRetryAfterLate  rescueStopReason = "retry_after_past_deadline"
)

// rescueScheduler 是一次请求内的救援节奏状态。只在 handler 主 goroutine 上读写：
// 它不是跨请求共享的预算，也不是熔断器，跨请求的准入仍由 episode/gate 负责。
type rescueScheduler struct {
	// startedAt 是首个可恢复失败时刻 S，窗口的唯一原点；零值表示窗口还没开始。
	startedAt time.Time
	// requestDeadline 是整次请求的绝对总截止（第三道钟）；零值表示没开总钟。
	requestDeadline time.Time
	// window/windowActive 是救援窗口（relay_no_breaker_retry_budget_seconds，现场重读）。
	window       time.Duration
	windowActive bool
	// decisionSeq 是「第几次调度决策」，只决定下一个名义退避等级（500ms×2^(n-1)）。
	// 它与 rounds 分离：等待、建迭代器、候选全被本地准入跳过都不算真实派发。
	decisionSeq int
	// rounds 是已派发的救援轮次（真实发出过上游请求的轮次，由 noteDispatch 记）。
	rounds int
	// upstreamNotBefore 是上游 Retry-After 换算出的**绝对** not-before 时刻：收到时钉一次，
	// 切轮/重入/重新选组都以它为准，绝不拿 now 把同一个时长再支付一遍。
	upstreamNotBefore time.Time
}

func newRescueScheduler(requestDeadline time.Time) *rescueScheduler {
	return &rescueScheduler{requestDeadline: requestDeadline}
}

// begin 钉住窗口原点：只在第一次生效，重入/换渠道/切档都不得移动它。
func (s *rescueScheduler) begin(at time.Time) {
	if s == nil || at.IsZero() || !s.startedAt.IsZero() {
		return
	}
	s.startedAt = at
}

// setWindow 写入本轮生效的救援窗口（配置预算现场重读，收紧只用不改原点）。
func (s *rescueScheduler) setWindow(budget time.Duration, active bool) {
	if s == nil {
		return
	}
	s.window, s.windowActive = budget, active
}

// deadlineWithWindow 用给定窗口算绝对截止，不改变调度器状态（供 hold 之前的
// in-flight 尝试上死线用）。
func (s *rescueScheduler) deadlineWithWindow(budget time.Duration, active bool) time.Time {
	if s == nil || s.startedAt.IsZero() {
		return time.Time{}
	}
	return rescueWindowDeadline(s.startedAt, budget, active, s.requestDeadline)
}

// deadline 是当前生效的绝对截止 D=min(S+窗口, 请求总截止)。
func (s *rescueScheduler) deadline() time.Time {
	if s == nil {
		return time.Time{}
	}
	return s.deadlineWithWindow(s.window, s.windowActive)
}

// noteUpstreamRetryAfter 把「刚收到的上游等待要求」交给调度器钉成绝对 not-before：
// 调用点在拿到 attempt 结果时（≈ 收到拒绝的时刻），所以切轮/重入不再以 now 重新起算。
func (h *relayHandlerPhases) noteUpstreamRetryAfter(wait time.Duration) {
	if h == nil {
		return
	}
	h.rescueScheduler.noteUpstreamRetryAfter(wait, time.Now())
}

// noteDispatch 记一轮「真的发出了上游请求」。等待、建迭代器、候选全被本地准入跳过都
// 不调用它——管理端看到的救援轮次必须等于真实派发次数（A13/C13）。
func (s *rescueScheduler) noteDispatch() {
	if s == nil {
		return
	}
	s.rounds++
}

// noteUpstreamRetryAfter 把上游要求的等待换算成绝对时刻保存：Retry-After 是「从收到拒绝
// 那一刻起」的下限，不是「从现在起」——扫描候选/重新选组花掉的时间不许重新起算（A06）。
// 多次记录取最晚时刻，已过期的旧记录不会把新的更晚下限拉回来。
func (s *rescueScheduler) noteUpstreamRetryAfter(wait time.Duration, at time.Time) {
	if s == nil || wait <= 0 {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	if notBefore := at.Add(wait); notBefore.After(s.upstreamNotBefore) {
		s.upstreamNotBefore = notBefore
	}
}

// upstreamRemaining 是上游 not-before 相对 now 的剩余等待（已到点或没记录时为 0）。
func (s *rescueScheduler) upstreamRemaining(now time.Time) time.Duration {
	if s == nil || s.upstreamNotBefore.IsZero() || !s.upstreamNotBefore.After(now) {
		return 0
	}
	return s.upstreamNotBefore.Sub(now)
}

// clearUpstreamFloor 在等待已经覆盖该下限之后清掉它，避免下一轮重复支付同一段等待。
func (s *rescueScheduler) clearUpstreamFloor() {
	if s == nil {
		return
	}
	s.upstreamNotBefore = time.Time{}
}

// dispatchable 回答「此刻还允许派发吗」：到点后一个都不补发。
func (s *rescueScheduler) dispatchable(now time.Time) bool {
	if s == nil || s.startedAt.IsZero() {
		return false
	}
	deadline := s.deadline()
	return !deadline.IsZero() && now.Before(deadline)
}

// nominalWait 是第 round 轮（1-based）的名义等待：500ms 起、每轮翻倍、8s 封顶。
func (s *rescueScheduler) nominalWait(round int) time.Duration {
	if round < 1 {
		round = 1
	}
	wait := rescueBaseWait
	for i := 1; i < round && wait < rescueMaxWait; i++ {
		wait *= 2
	}
	if wait > rescueMaxWait {
		wait = rescueMaxWait
	}
	return wait
}

// jitteredWait 在名义等待上叠加非负、有界（≤20%）的抖动。只加不减：抖动绝不会让派发
// 早于名义下限，所以「不每秒炮击」的断言在零抖动与任意抖动下都成立。
func (s *rescueScheduler) jitteredWait(round int) time.Duration {
	wait := s.nominalWait(round)
	level := 0.0
	if rescueJitterSource != nil {
		level = rescueJitterSource()
	}
	if level < 0 {
		level = 0
	}
	if level > 1 {
		level = 1
	}
	return wait + time.Duration(float64(wait)*rescueJitterRatio*level)
}

// rescueScheduleInput 是一次调度决策的全部事实。调度器不重新判定失败原因、不猜执行情况，
// 只按调用方给出的既有判定算「下一步能不能发、等多久」。
type rescueScheduleInput struct {
	Now time.Time
	// RetryAfter 是本轮**上游**明确要求的等待下限（Retry-After 头族，0=没给）。handler 正常
	// 路径不传它：收到拒绝时就用 noteUpstreamRetryAfter 钉成绝对时刻（A06），这里只留给
	// 「刚拿到、还没有绝对时刻」的调用方；它与已钉的绝对下限取 max，不相互覆盖。
	RetryAfter time.Duration
	// LocalRecovery 是本轮已知的本地恢复等待：档内成员冷却/熔断剩余（0=没有）。
	LocalRecovery time.Duration
	// PlanMembersOnly + PlanRetryable 是档内硬边界：档内没有可派发成员就只能停。
	PlanMembersOnly bool
	PlanRetryable   bool
	// PlanImmediate 表示档内还有没试过、此刻就能发的成员：立刻换人，不吃本地退避。
	PlanImmediate bool
	// 以下四条对应「必须停手」的请求级事实（第五个停点是 PlanMembersOnly 无目标，见上）。
	ClientGone        bool
	BusinessCommitted bool
	Unrecoverable     bool
	AdminDisabled     bool
}

// rescueScheduleDecision 是调度结论。Dispatch=false 时 StopReason 说明停手原因；Wait 是
// 派发前要睡的时长（0=现在就能发）。
type rescueScheduleDecision struct {
	Wait       time.Duration
	Dispatch   bool
	StopReason rescueStopReason
}

// next 是 ONLY 决策点：算出下一轮该不该发、等多久。停手判定按「不可逆的请求级事实优先」
// 排序，避免在客户端已经走掉之后还排一轮无意义的等待。
func (s *rescueScheduler) next(in rescueScheduleInput) rescueScheduleDecision {
	if in.AdminDisabled {
		return rescueScheduleDecision{StopReason: rescueStopAdminDisabled}
	}
	if in.ClientGone {
		return rescueScheduleDecision{StopReason: rescueStopClientGone}
	}
	if in.BusinessCommitted {
		return rescueScheduleDecision{StopReason: rescueStopCommitted}
	}
	if in.Unrecoverable {
		return rescueScheduleDecision{StopReason: rescueStopUnrecoverable}
	}
	if s == nil || s.startedAt.IsZero() {
		return rescueScheduleDecision{StopReason: rescueStopWindowExhausted}
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	deadline := s.deadline()
	if deadline.IsZero() || !now.Before(deadline) {
		return rescueScheduleDecision{StopReason: rescueStopWindowExhausted}
	}
	if in.PlanMembersOnly && !in.PlanRetryable {
		return rescueScheduleDecision{StopReason: rescueStopNoTarget}
	}
	local := s.jitteredWait(s.decisionSeq + 1)
	// 上游下限两路取 max：本轮显式传入的时长 + 之前收到时已钉成绝对时刻的那一份。
	upstreamFloor := max(in.RetryAfter, s.upstreamRemaining(now))
	if upstreamFloor < 0 {
		upstreamFloor = 0
	}
	wait := local
	if in.LocalRecovery > wait {
		wait = in.LocalRecovery
	}
	if upstreamFloor > wait {
		wait = upstreamFloor
	}
	if remaining := deadline.Sub(now); wait >= remaining {
		switch {
		case upstreamFloor >= remaining:
			// 上游最早允许的时刻已经触及 D，即使本地名义等待更长也不能再派发。
			return rescueScheduleDecision{StopReason: rescueStopRetryAfterLate}
		case in.LocalRecovery > local:
			// 成员要到窗口之外才恢复：在窗口内等到点再收尾（不空转、不提前失败、更不在
			// 窗口外补发）。这一轮不计入救援轮次——它不会真的发出上游请求。
			return rescueScheduleDecision{Wait: deadline.Sub(now), Dispatch: true}
		default:
			// 本地名义退避本身已经超出窗口。禁止再派 ≠ 已经到点：D 前还剩 ≥500ms 时把最后
			// 一次等待收紧到 D-200ms；仍须等到上游允许的时刻，不足 500ms 则直接收尾。
			if remaining < rescueFinalAttemptMinRemaining {
				return rescueScheduleDecision{StopReason: rescueStopWindowExhausted}
			}
			wait = max(remaining-rescueFinalAttemptLead, upstreamFloor)
		}
	}
	s.decisionSeq++
	return rescueScheduleDecision{Wait: wait, Dispatch: true}
}

// rescueAdminAllowed 是三档统一的总闸。管理员关掉救援（relay_intervention_enabled=false）
// 或把预算设成 0（relay_no_breaker_retry_budget_seconds=0）时，direct/gentle/standard
// 一律不再自动重发；direct 不再有特权，人工 preempt 分支不归这里管。
func rescueAdminAllowed(budget time.Duration) bool {
	return budget > 0 && intervention.Enabled()
}

// localRecoveryWait 取 relay 自己算出来的恢复等待（例如「候选全在熔断/冷却」时的最早恢复
// 时刻）。它只用于窗口内等待，绝不能被当成上游 floor：否则一次熔断恢复就会被读成
// 「Retry-After 落在窗口外」，把该等的窗口变成立即失败。
func localRecoveryWait(err error) time.Duration {
	if err == nil || upstreamRetryAfter(err) > 0 {
		return 0
	}
	var localErr *localRelayError
	if errors.As(err, &localErr) && localErr != nil {
		return localErr.retryAfter
	}
	return 0
}
