package relay

import (
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 「刚结束」终态在实时视图里留多久、能留多少。
//
// 用户拍板：按**服务端完成时间**过期，默认 45s（设置键 relay_live_finished_retention_seconds，
// 合法 30–60）。保留是给「观察——刚跑完那条到底成功还是失败」用的，不是审计存储：
// 所以另有硬上限兜底，极端突发也不让内存无界。历史审计永远走落库日志，实时环不复制正文。
var (
	finishedQueue             []uint64 // 终态 ID，按服务端完成时间先后排列
	maxFinishedTerminalStates = 4096   // 硬上限：保留期内也不想留无限条终态摘要
	liveFinishedRetentionSec  atomic.Int64
	liveSweepTimer            *time.Timer
	nextFinishedExpiry        time.Time
	// nowForLiveState 是实时状态的时钟入口：测试替换它来验证「按服务端完成时间过期」，
	// 生产就是 time.Now（不需要假时钟线程、也不给热路径多一层间接调用成本）。
	nowForLiveState = time.Now
)

// finishedStateRetention 返回当前生效的终态保留时长。
//
// 读取口径：测试注入优先；否则读设置缓存（缺失/脏值由 model.Normalize 收敛到 30–60）。
// 这里每次调用都读缓存而不是缓存到包变量：管理员改完设置，运行中的实例下一轮清扫就按新值，
// 不必重启（缩短保留期要尽快回收，调长不复活已经被淘汰的对象）。
func finishedStateRetention() time.Duration {
	if seconds := liveFinishedRetentionSec.Load(); seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	raw, err := op.SettingGetString(model.SettingKeyRelayLiveFinishedRetentionSec)
	if err != nil {
		return model.DefaultRelayLiveFinishedRetentionSeconds * time.Second
	}
	return time.Duration(model.NormalizeRelayLiveFinishedRetentionSeconds(raw)) * time.Second
}

// markFinishedLocked 记录终态时刻与过期时刻（调用前必须持有 stateMu）。
// ExpiresAt 是下发口径：前端只读它，不自己猜 TTL，重连/刷新都不会续期。
func markFinishedLocked(state *RequestState, now time.Time) {
	state.FinishedAt = &now
	state.TotalLatency = now.Sub(state.StartedAt).Milliseconds()
	expires := now.Add(finishedStateRetention())
	state.ExpiresAt = &expires
}

// enqueueFinishedLocked 登记一条终态并按「完成时间 + 保留期」清扫（调用前必须持有 stateMu）。
func enqueueFinishedLocked(state *RequestState) {
	finishedQueue = append(finishedQueue, state.ID)
	if state.ExpiresAt != nil && (nextFinishedExpiry.IsZero() || state.ExpiresAt.Before(nextFinishedExpiry)) {
		nextFinishedExpiry = *state.ExpiresAt
	}
	// 统一走 nowForLiveState：完成时刻与过期判定必须是同一只时钟（测试注入假钟时不打架）。
	pruneFinishedStatesLocked(nowForLiveState())
	if overflow := len(finishedQueue) - maxFinishedTerminalStates; overflow > 0 {
		// 容量先到：淘汰最旧的终态（它们本来就是最早过期的），并如实留下容量上限语义。
		for _, id := range finishedQueue[:overflow] {
			if old := stateRequests[id]; old != nil {
				for sub := range stateWatchers {
					if sub.allow != nil && sub.allow(old) {
						sub.enqueueLocked(&RequestState{
							ID: id, RowVersion: old.RowVersion + 1, removed: true,
							UserID: old.UserID, APIKeyID: old.APIKeyID, Endpoint: old.Endpoint, Model: old.Model,
							Status: old.Status, FinishedAt: old.FinishedAt,
						})
					}
				}
			}
			delete(stateRequests, id)
		}
		finishedQueue = finishedQueue[overflow:]
	}
	scheduleFinishedSweepLocked()
}

// Freeze the retention of each row at completion. New shorter TTLs may expire
// before older rows: scan only once the earliest deadline has arrived.
func pruneFinishedStatesLocked(now time.Time) {
	if !nextFinishedExpiry.IsZero() && now.Before(nextFinishedExpiry) {
		return
	}
	nextFinishedExpiry = time.Time{}
	kept := finishedQueue[:0]
	for _, id := range finishedQueue {
		state := stateRequests[id]
		if state == nil || state.ExpiresAt == nil || !now.Before(*state.ExpiresAt) {
			delete(stateRequests, id)
			continue
		}
		kept = append(kept, id)
		if nextFinishedExpiry.IsZero() || state.ExpiresAt.Before(nextFinishedExpiry) {
			nextFinishedExpiry = *state.ExpiresAt
		}
	}
	finishedQueue = kept
}

// scheduleFinishedSweepLocked 在「还有终态在环里」时挂一只共享清扫定时器（调用前必须持有 stateMu）。
//
// 空闲进程不该永久留行；但也不能给每条终态配一只定时器。这里只保留一只，清扫后再按需续挂，
// 环空了就自然停下（没有常驻 goroutine、没有空转 tick）。
func scheduleFinishedSweepLocked() {
	if liveSweepTimer != nil || len(finishedQueue) == 0 {
		return
	}
	delay := finishedStateRetention() / 4
	if delay < time.Second {
		delay = time.Second
	}
	if delay > 5*time.Second {
		delay = 5 * time.Second
	}
	liveSweepTimer = time.AfterFunc(delay, func() {
		stateMu.Lock()
		liveSweepTimer = nil
		pruneFinishedStatesLocked(nowForLiveState())
		scheduleFinishedSweepLocked()
		stateMu.Unlock()
	})
}

// stopFinishedSweepLocked 停掉清扫定时器（调用前必须持有 stateMu；测试重置与进程收尾用）。
func stopFinishedSweepLocked() {
	nextFinishedExpiry = time.Time{}
	if liveSweepTimer != nil {
		liveSweepTimer.Stop()
		liveSweepTimer = nil
	}
}
