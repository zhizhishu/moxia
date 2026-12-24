package relay

import (
	"context"
	"sort"
)

// 实时状态的发布/订阅层。
//
// 为什么要从 request_state.go 拆出来（并换掉「按订阅者开 len(stateRequests)+64 的通道、
// 满了就静默丢」的老做法）：
//  1. 老做法把「中间进度」和「业务终态」当成同一种帧：慢订阅者的最后一条终态可能被丢掉，
//     而且丢的时候没有任何缺口信号——UI 就永远停在 "running"；
//  2. 每个订阅者固定缓冲 = 订阅时刻的全站请求数 + 64，订阅之后再涌进来的更新照样溢出；
//  3. 快照是在持全局锁的情况下同步塞进通道的，占的是热点路径。
//
// 现在每个订阅者只有一个**固定 1 槽的唤醒信号** + 一份按 ID 合并的待发队列：
// 同一请求只保留最新一帧（中间进度可以合并丢弃），终态一旦入队就不再被更旧的 running
// 覆盖；发送由订阅者自己的 pump 从队列里成批取，慢订阅者只拖慢自己，绝不在发布路径上
// 阻塞别的订阅者或上游发送。
//
// 积压有**条数与字节双硬上限**（C02）：慢订阅者撞上限时不再「丢掉最早的非终态帧、再把
// 整队重建一遍」（那在全是终态时等于原地打转，而且每次都要在全局锁里 O(n) 拷贝），
// 而是整队清空 + 一个 Reset 信号；客户端收到后丢弃本地缓存、重新拉一次快照（快照本身
// 是权威的，保留期内的终态一定补得回来）。于是队列长度有界、溢出处理是 O(1)。
const (
	subscribeDeliveryBuffer = 64      // 交给 SSE handler 的成帧通道
	maxPendingPerSubscriber = 512     // 未消费积压条数上限
	maxPendingBytesPerSub   = 1 << 20 // 未消费积压字节上限（粗估，只用于背压计量）
)

// StateFrame 是实时订阅的下发帧：要么是一条请求快照，要么是「积压溢出，请重拉快照」。
type StateFrame struct {
	State *RequestState
	// Reset 为 true 表示这个订阅者的积压超过了硬上限、被整体丢弃：
	// 客户端必须丢掉本地缓存并重新拉 GET /api/v1/log/state-snapshot（不是「少了一行」，
	// 而是「这一段可能全缺」，只有快照能补全）。
	Reset bool
}

type stateSubscription struct {
	allow   func(*RequestState) bool
	out     chan StateFrame
	wake    chan struct{}
	done    chan struct{}
	pending []*RequestState
	index   map[uint64]int
	// pendingBytes 是待发帧的粗略字节数：条数上限挡不住「几百条各自带 UA/错误串」的积压，
	// 内存压力还得靠字节数。所有增减都在 stateMu 内完成。
	pendingBytes int
	// resetPending 表示「已经决定丢弃整队，等 pump 发 Reset」；它是粘性的：
	// pump 之前再来多少帧都只是重新排队，不会再触发第二次 O(n) 整理。
	resetPending bool
	closed       bool
}

var stateWatchers = make(map[*stateSubscription]struct{})

// stateIsTerminal 判定「这一帧是不是业务终态」。终态帧不允许被后续进度覆盖。
func stateIsTerminal(status string) bool {
	return status != "running"
}

// buildStateSnapshot 生成下发给订阅者的不可变快照。
//
// Attempts 必须复制（调用方/订阅者都可能持有指针）；进度字段复制成**定值**，
// 快照本身不带原子量指针——所以序列化时不会读到一个还在变的半帧，也不会在
// handler 里二次 build 时又从活计数器读到更晚的值（C10）。
func buildStateSnapshot(state *RequestState) *RequestState {
	snapshot := *state
	snapshot.cancel = nil
	snapshot.attemptCancel = nil
	snapshot.progress = nil
	snapshot.Attempts = append([]AttemptSnapshot(nil), state.Attempts...)
	// 已定格（终态）的请求直接沿用定值字段：它们就是结论，不许再被计数器覆盖。
	if !state.outputFrozen && state.progress != nil {
		sample := state.progress.sample(state.StartedAt)
		snapshot.OutputTokens = sample.Tokens
		snapshot.OutputTokenSource = sample.Source
		snapshot.FirstOutputMs = sample.FirstMs
		snapshot.FirstOutputKnown = sample.FirstKnown
	}
	return &snapshot
}

// liveStateFrameBytes 粗略估算一帧的字节量（只做背压计量，不求精确）。
func liveStateFrameBytes(state *RequestState) int {
	if state == nil {
		return 0
	}
	size := 192 + len(state.Model) + len(state.Endpoint) + len(state.UserName) +
		len(state.APIKeyName) + len(state.ClientLabel) + len(state.RequestUserAgent) +
		len(state.Error) + len(state.ErrorCode) + len(state.RequestID) + len(state.InterventionID) +
		len(state.TargetChannel) + len(state.TargetModel)
	for _, attempt := range state.Attempts {
		size += 96 + len(attempt.ChannelName) + len(attempt.UpstreamModel) + len(attempt.ErrorMsg)
	}
	return size
}

// publishStateLocked 向所有 SSE/快照订阅者投递一帧（调用前必须已持有 stateMu）。
func publishStateLocked(state *RequestState) {
	state.RowVersion++
	if len(stateWatchers) == 0 {
		return
	}
	snapshot := buildStateSnapshot(state)
	for sub := range stateWatchers {
		sub.enqueueLocked(snapshot)
	}
}

// enqueueLocked 把一帧放进订阅者的待发队列（调用前必须已持有 stateMu）。
func (sub *stateSubscription) enqueueLocked(snapshot *RequestState) {
	if sub.closed || (sub.allow != nil && !sub.allow(snapshot)) {
		return
	}
	cost := liveStateFrameBytes(snapshot)
	if cost > maxPendingBytesPerSub {
		sub.dropForResetLocked()
		return
	}
	if position, ok := sub.index[snapshot.ID]; ok {
		existing := sub.pending[position]
		if stateIsTerminal(existing.Status) {
			// 终态不回退成 running，也不被后到的进度帧替换；同状态只接受更新的终止细节。
			if !stateIsTerminal(snapshot.Status) {
				return
			}
			if existing.FinishedAt != nil && snapshot.FinishedAt == nil {
				return
			}
		}
		replaced := liveStateFrameBytes(existing)
		if sub.pendingBytes-replaced+cost > maxPendingBytesPerSub {
			// 替换也会长胖（错误串/UA 变长）：一样按溢出处理。
			sub.dropForResetLocked()
			return
		}
		sub.pendingBytes += cost - replaced
		sub.pending[position] = snapshot
		sub.signal()
		return
	}
	if len(sub.pending)+1 > maxPendingPerSubscriber || sub.pendingBytes+cost > maxPendingBytesPerSub {
		// 慢订阅者撞上限：整队丢弃（O(1)），只留一个 Reset 信号让客户端拉快照。
		sub.dropForResetLocked()
	}
	sub.index[snapshot.ID] = len(sub.pending)
	sub.pending = append(sub.pending, snapshot)
	sub.pendingBytes += cost
	sub.signal()
}

// dropForResetLocked 清空待发队列并要求 pump 发一个 Reset（调用前必须已持有 stateMu）。
// 不做任何「保留终态/重建索引」的整理：那条路在积压全是终态时不会收敛，而且每次溢出
// 都要在全局锁里整队拷贝一遍——慢订阅者不该拿全站的热路径当自己的缓冲。
func (sub *stateSubscription) dropForResetLocked() {
	sub.pending = nil
	sub.index = make(map[uint64]int)
	sub.pendingBytes = 0
	sub.resetPending = true
	// signal 只写一个容量 1 的唤醒槽，在锁内调用不会阻塞；不叫醒 pump 就等于
	// 「reset 永远发不出去」（替换路径没有别的 signal 机会）。
	sub.signal()
}

func (sub *stateSubscription) signal() {
	select {
	case sub.wake <- struct{}{}:
	default:
	}
}

// pump 是每个订阅者唯一的发送者：从待发队列成批取帧写进 out，慢消费者只在这里等。
// out 也只由 pump 关闭——只写一方关通道，Unsubscribe 再急也不会撞上「向已关通道发送」。
func (sub *stateSubscription) pump(ctx context.Context) {
	defer func() {
		stateMu.Lock()
		sub.unregisterLocked()
		stateMu.Unlock()
		close(sub.out)
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.done:
			return
		case <-sub.wake:
		}
		for {
			stateMu.Lock()
			reset := sub.resetPending
			sub.resetPending = false
			batch := sub.pending
			sub.pending = nil
			sub.index = make(map[uint64]int, len(batch))
			sub.pendingBytes = 0
			stateMu.Unlock()
			if reset {
				// Reset 必须在（新一轮）数据帧之前：客户端拿到它就知道「先前的增量不可信」。
				select {
				case sub.out <- StateFrame{Reset: true}:
				case <-ctx.Done():
					return
				case <-sub.done:
					return
				}
			}
			if len(batch) == 0 {
				break
			}
			for _, snapshot := range batch {
				select {
				case sub.out <- StateFrame{State: snapshot}:
				case <-ctx.Done():
					return
				case <-sub.done:
					return
				}
			}
		}
	}
}

func (sub *stateSubscription) unregisterLocked() {
	if sub.closed {
		return
	}
	sub.closed = true
	delete(stateWatchers, sub)
	sub.pending = nil
	sub.index = nil
	sub.pendingBytes = 0
	close(sub.done)
}

// SubscribeRequestState 注册一个 SSE 订阅者，返回接收通道。
//
// 首帧 = 当前全部状态（含仍在保留期内的终态）：这正是「重连空档里开始并结束的短请求」
// 能补回来的原因——快照按用户/管理员权限域下发，且不再被「最近 100 条 FIFO」挤掉未过期行。
func SubscribeRequestState(ctx context.Context) <-chan StateFrame {
	sub := &stateSubscription{
		out:   make(chan StateFrame, subscribeDeliveryBuffer),
		wake:  make(chan struct{}, 1),
		done:  make(chan struct{}),
		index: make(map[uint64]int),
	}
	stateMu.Lock()
	// 读时校验：已经过了保留期的终态不再进入快照（清扫定时器之外的兜底）。
	pruneFinishedStatesLocked(nowForLiveState())
	ids := make([]uint64, 0, len(stateRequests))
	for id := range stateRequests {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		snapshot := buildStateSnapshot(stateRequests[id])
		sub.index[id] = len(sub.pending)
		sub.pending = append(sub.pending, snapshot)
		sub.pendingBytes += liveStateFrameBytes(snapshot)
	}
	// 首帧快照本身就超限（极端突发）：直接按溢出处理，让客户端从 HTTP 快照端点补。
	if len(sub.pending) > maxPendingPerSubscriber || sub.pendingBytes > maxPendingBytesPerSub {
		sub.dropForResetLocked()
	}
	stateWatchers[sub] = struct{}{}
	stateMu.Unlock()

	sub.signal()
	go sub.pump(ctx)
	if ctx.Err() != nil {
		UnsubscribeRequestState(sub.out)
	}
	return sub.out
}

// UnsubscribeRequestState 取消订阅：摘表、叫停 pump、关掉接收通道。
func UnsubscribeRequestState(ch <-chan StateFrame) {
	stateMu.Lock()
	defer stateMu.Unlock()
	for sub := range stateWatchers {
		if (<-chan StateFrame)(sub.out) == ch {
			sub.unregisterLocked()
			return
		}
	}
}
