package balancer

import (
	"sync"
	"testing"
	"time"
)

// 让真实读写入口与全局 map 重置同时运行，由 -race 检测未同步的访问。
// 并发阶段不要求 map 内容固定；所有 worker 完成后单独验证清空结果。

// resetRaceBarrier 起 n 个 worker：每个先报到，再一起等同一道栅栏放行，最后等全部
// 结束。开始与完成都由显式同步给出，不靠时长猜测。
func resetRaceBarrier(t *testing.T, n int, work func(index int)) {
	t.Helper()
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		go func(index int) {
			defer done.Done()
			ready.Done()
			<-start
			work(index)
		}(i)
	}
	ready.Wait() // 全部 worker 已就位
	close(start) // 解除统一起跑栅栏
	done.Wait()  // 等全部收工
}

// countSyncMapEntries 数一份 sync.Map 当前的条目数。只在本用例的静默阶段（没有并发
// 写入）用作终态断言。
func countSyncMapEntries(m *sync.Map) int {
	count := 0
	m.Range(func(_, _ any) bool {
		count++
		return true
	})
	return count
}

// TestRuntimeTelemetryResetIsConcurrencySafe：ResetRuntimeTelemetry 与真实转发形状的
// BeginRuntimeAttempt / RecordRuntimeSuccess / MarkRuntimeSelection，以及快照读取并发
// 进行时不得出现数据竞争或损坏；静默清空后必须一条记录都不剩。
func TestRuntimeTelemetryResetIsConcurrencySafe(t *testing.T) {
	ResetRuntimeTelemetry()
	defer ResetRuntimeTelemetry()

	const (
		channelID = 9411
		keyID     = 9412
		modelName = "reset-race-runtime"
		workers   = 8
		rounds    = 100
	)
	tuple := circuitKey(channelID, keyID, modelName)
	t.Cleanup(func() {
		circuitProbeTraffic.Delete(tuple)
		circuitProbeStreak.Delete(tuple)
	})

	resetRaceBarrier(t, workers, func(index int) {
		if index == 0 {
			// 唯一的 reset 车道：反复清空，制造 reset vs 读写的真实重叠。
			for i := 0; i < rounds; i++ {
				ResetRuntimeTelemetry()
			}
			return
		}
		for i := 0; i < rounds; i++ {
			// 写侧：与真实转发同序——选路预占、begin、成功记录、收尾释放。
			MarkRuntimeSelection(channelID, modelName)
			release := BeginRuntimeAttempt(channelID, keyID, modelName)
			RecordRuntimeSuccess(channelID, keyID, modelName, AttemptRuntimeMetrics{
				Duration:     2 * time.Millisecond,
				FirstToken:   time.Millisecond,
				OutputTokens: 16,
				Stream:       true,
			})
			release()
			// 触发与重置并发的渠道和键快照读取。
			_ = SnapshotRoutingRuntime(channelID, modelName, nil, false)
			_ = SnapshotKeyRuntime(channelID, keyID, modelName)
		}
	})

	// 写入确定存在的一条记录，再验证清空。
	MarkRuntimeSelection(channelID, modelName)
	ResetRuntimeTelemetry()
	if got := countSyncMapEntries(&globalRuntimeTelemetry); got != 0 {
		t.Fatalf("runtime telemetry still holds %d entries right after a quiet reset, want 0", got)
	}
	if _, ok := loadRuntimeEntry(channelID, 0, modelName); ok {
		t.Fatalf("channel aggregate entry for channel %d model %q survived reset", channelID, modelName)
	}
	if _, ok := loadRuntimeEntry(channelID, keyID, modelName); ok {
		t.Fatalf("key entry for channel %d key %d model %q survived reset", channelID, keyID, modelName)
	}
	snap := SnapshotRoutingRuntime(channelID, modelName, nil, false)
	if snap.HasRuntime || snap.Attempts != 0 || snap.InFlight != 0 || snap.PendingSelections != 0 ||
		snap.RequestSuccess != 0 || snap.RequestFailed != 0 || snap.RecentRequestCount != 0 {
		t.Fatalf("snapshot after reset = %+v, want zeroed adaptive routing data", snap)
	}
}

// TestChannelGateResetIsConcurrencySafe：ResetChannelGates 与 channelGateFor 的
// LoadOrStore、真实预占/归还、以及渠道页的只读读数（CurrentRPM/CurrentTPM/HasRoom）
// 并发进行时不得出现数据竞争或损坏；静默清空后必须一条闸门状态都不剩。
func TestChannelGateResetIsConcurrencySafe(t *testing.T) {
	ResetChannelGates()
	defer ResetChannelGates()

	const (
		channelID = 9421
		workers   = 8
		rounds    = 100
	)

	resetRaceBarrier(t, workers, func(index int) {
		if index == 0 {
			// 唯一的 reset 车道：反复清空，制造 reset vs 读写（含 LoadOrStore 建条目）
			// 的真实重叠。
			for i := 0; i < rounds; i++ {
				ResetChannelGates()
			}
			return
		}
		for i := 0; i < rounds; i++ {
			// 写侧：与 AdmitChannelGate 同一个 channelGateFor 入口，再走一次真实预占/归还。
			gate := channelGateFor(channelID)
			if admission, reason := gate.tryAcquire(0, 0, 0, 8, time.Now()); reason == "" {
				if i%2 == 0 {
					admission.Seal() // 字节已出门：RPM/TPM 名额留到自然滑出
				}
				admission.Release()
			}
			// 读侧：渠道页那两个只读读数与空位探测也都在读同一张全局 map。
			_ = ChannelGateCurrentRPM(channelID)
			_ = ChannelGateCurrentTPM(channelID)
			_ = ChannelGateHasRoom(channelID, 4, 0, 0)
		}
	})

	// 写入确定存在的一条记录，再验证清空。
	channelGateFor(channelID)
	ResetChannelGates()
	if got := countSyncMapEntries(&globalChannelGates); got != 0 {
		t.Fatalf("channel gates still hold %d entries right after a quiet reset, want 0", got)
	}
	if got := ChannelGateCurrentRPM(channelID); got != 0 {
		t.Fatalf("current RPM after reset = %d, want 0", got)
	}
	if got := ChannelGateCurrentTPM(channelID); got != 0 {
		t.Fatalf("current TPM after reset = %d, want 0", got)
	}
	gate := channelGateFor(channelID)
	gate.mu.Lock()
	inFlight, waiters, rpmMarks, tpmMarks := gate.inFlight, gate.waiters, len(gate.rpmWindow), len(gate.tpmWindow)
	gate.mu.Unlock()
	if inFlight != 0 || waiters != 0 || rpmMarks != 0 || tpmMarks != 0 {
		t.Fatalf("gate state after reset = inFlight %d / waiters %d / rpm marks %d / tpm marks %d, want all zero",
			inFlight, waiters, rpmMarks, tpmMarks)
	}
}
