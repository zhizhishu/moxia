package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// 实时视图（管理台「实时」页）的契约测试：保留期、终态补齐、慢订阅、进度节流与权限脱敏。
// 这些都是纯内存状态，不需要 DB/网络；需要「时间」的地方用可替换时钟，不用 sleep 猜时序。

// withLiveStateClock 把实时状态时钟钉在 ptr 指向的时刻（测试可在中途推进）。
func withLiveStateClock(t *testing.T, ptr *time.Time) {
	t.Helper()
	previous := nowForLiveState
	nowForLiveState = func() time.Time { return *ptr }
	t.Cleanup(func() { nowForLiveState = previous })
}

// withFinishedRetentionForTest 注入终态保留秒数（生产读设置缓存，测试不碰 DB）。
func withFinishedRetentionForTest(t *testing.T, seconds int) {
	t.Helper()
	previous := liveFinishedRetentionSec.Load()
	liveFinishedRetentionSec.Store(int64(seconds))
	t.Cleanup(func() { liveFinishedRetentionSec.Store(previous) })
}

// withLiveProgressInterval 改写进度合并窗口（默认 1s）。
func withLiveProgressInterval(t *testing.T, interval time.Duration) {
	t.Helper()
	previous := liveProgressPublishInterval
	liveProgressPublishInterval = interval
	t.Cleanup(func() { liveProgressPublishInterval = previous })
}

// waitFrame 读一帧请求状态；超时即判失败（异步发送都有明确的等待上限，不用死等）。
// Reset（积压溢出要客户端重拉快照）不是状态帧，默认跳过。
func waitFrame(t *testing.T, updates <-chan StateFrame) *RequestState {
	t.Helper()
	for {
		select {
		case frame, ok := <-updates:
			if !ok {
				t.Fatalf("state channel closed unexpectedly")
			}
			if frame.Reset {
				continue
			}
			if frame.State == nil {
				t.Fatalf("state frame without state: %+v", frame)
			}
			return frame.State
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for a live state frame")
			return nil
		}
	}
}

// expectNoFrame 断言这段时间内没有任何新帧（用于证明「节流真的没发」）。
func expectNoFrame(t *testing.T, updates <-chan StateFrame, wait time.Duration) {
	t.Helper()
	select {
	case frame, ok := <-updates:
		if ok && frame.State != nil {
			t.Fatalf("unexpected frame %+v (id=%d)", frame.State, frame.State.ID)
		}
	case <-time.After(wait):
	}
}

// subscriptionFor 找到通道对应的订阅记录（包内测试用：断言队列硬上限）。
func subscriptionFor(t *testing.T, ch <-chan StateFrame) *stateSubscription {
	t.Helper()
	stateMu.Lock()
	defer stateMu.Unlock()
	for sub := range stateWatchers {
		if (<-chan StateFrame)(sub.out) == ch {
			return sub
		}
	}
	t.Fatalf("subscription for channel not found")
	return nil
}

func liveTextChunk(text string) *transformerModel.InternalLLMResponse {
	content := text
	return &transformerModel.InternalLLMResponse{
		Object: "chat.completion.chunk",
		Choices: []transformerModel.Choice{{
			Delta: &transformerModel.Message{Content: transformerModel.MessageContent{Content: &content}},
		}},
	}
}

func liveUsageChunk(completionTokens int64) *transformerModel.InternalLLMResponse {
	return &transformerModel.InternalLLMResponse{
		Object: "chat.completion.chunk",
		Usage:  &transformerModel.Usage{CompletionTokens: completionTokens},
	}
}

// 终态按**服务端完成时间 + 保留期**过期：T−1tick 可见、恰到期不可见，ExpiresAt 与设置一致。
func TestFinishedStateExpiresAfterServerFinishTime(t *testing.T) {
	for _, retentionSeconds := range []int{30, 45, 60} {
		t.Run(fmt.Sprintf("retention=%ds", retentionSeconds), func(t *testing.T) {
			resetRequestStateForTest()
			t.Cleanup(resetRequestStateForTest)
			withFinishedRetentionForTest(t, retentionSeconds)
			retention := time.Duration(retentionSeconds) * time.Second
			now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
			withLiveStateClock(t, &now)

			state := newRequestState("model-a", "responses", 11, 101)
			state.markSuccess()

			visible := GetRequestStateSnapshotForUser(11, false)
			if len(visible) != 1 || visible[0].Status != "success" {
				t.Fatalf("finished state = %+v, want the success summary", visible)
			}
			if visible[0].ExpiresAt == nil || !visible[0].ExpiresAt.Equal(now.Add(retention)) {
				t.Fatalf("expires_at = %v, want %v", visible[0].ExpiresAt, now.Add(retention))
			}

			// 保留期内最后一纳秒仍然可见：过期口径只看服务端完成时间，不看「又收到了几帧」。
			now = now.Add(retention - time.Nanosecond)
			if got := GetRequestStateSnapshotForUser(11, false); len(got) != 1 {
				t.Fatalf("state disappeared before expiry: %+v", got)
			}
			now = now.Add(time.Nanosecond)
			if got := GetRequestStateSnapshotForUser(11, false); len(got) != 0 {
				t.Fatalf("state survived past expiry: %+v", got)
			}
		})
	}
}

// 保留期内不能只剩「最近 100 条」：短请求突发 150 条，全都必须还在实时视图里。
func TestFinishedStatesKeepMoreThanLegacyHundred(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withFinishedRetentionForTest(t, 45)

	for i := 0; i < 150; i++ {
		state := newRequestState("model-a", "responses", 11, 101)
		state.markSuccess()
	}
	if got := len(GetRequestStateSnapshotForUser(0, true)); got != 150 {
		t.Fatalf("retained finished states = %d, want 150", got)
	}
}

// 慢订阅者（积压不超过硬上限）：中间进度可以合并，但终态帧必须补齐——
// 老实现「通道满了就静默丢」正是缺陷。
func TestSlowSubscriberStillReceivesTerminalFrame(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	ctx, cancel := context.WithCancel(context.Background())
	updates := SubscribeRequestState(ctx)
	defer func() {
		UnsubscribeRequestState(updates)
		cancel()
	}()

	// 故意一条都不读：先让成帧通道与积压队列长起来（但保持在条数上限以内），再让最早那条请求结束。
	states := make([]*RequestState, 0, 100)
	for i := 0; i < 100; i++ {
		state := newRequestState("model-a", "responses", 11, 101)
		state.startRound("channel-1", "upstream-model")
		states = append(states, state)
	}
	target := states[0]
	target.markFailed("upstream exploded")

	// 开始消费：终态帧必须在有界的积压之后出现，且不能先回退成 running。
	deadline := time.After(10 * time.Second)
	for {
		select {
		case frame, open := <-updates:
			if !open || frame.State == nil {
				if frame.Reset {
					// 积压没超限时不应出现重置信号：这条用例锁的就是「不丢终态」。
					t.Fatal("unexpected reset frame while the backlog is under the hard cap")
				}
				continue
			}
			if frame.State.ID != target.ID {
				continue
			}
			// 积压里那条更早的 running 帧完全合法（它先入队）：只认这一条请求的**终态**帧，
			// 并断言结论正确。“终态之后不许回退”由 TestTerminalStateNeverRevertsToRunning 覆盖。
			if !stateIsTerminal(frame.State.Status) {
				continue
			}
			if frame.State.Status != "failed" {
				t.Fatalf("terminal state = %q, want failed", frame.State.Status)
			}
			if frame.State.Error != "upstream exploded" {
				t.Fatalf("terminal frame error = %q, want upstream exploded", frame.State.Error)
			}
			return
		case <-deadline:
			t.Fatal("slow subscriber never received the terminal frame")
		}
	}
}

// 慢订阅者积压超过硬上限（条数/字节）时：整队丢弃 + 一个 Reset 信号，而不是无限排队；
// 队列本身始终有界（不会每次添行都重建整队、也不会持锁做 O(n) 整理）。
func TestSlowSubscriberOverflowEmitsResetWithBoundedBacklog(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withFinishedRetentionForTest(t, 45)

	// 首批快照比输出缓冲多两帧。读第一帧证明 pump 已取走整批；剩余帧仍比缓冲多一帧，
	// 所以恢复消费前 pump 不可能取走下一批。积压只由下面的发布决定，与调度快慢无关。
	for i := 0; i < subscribeDeliveryBuffer+2; i++ {
		newRequestState("warmup", "responses", 22, 202)
	}
	ctx, cancel := context.WithCancel(context.Background())
	updates := SubscribeRequestState(ctx)
	defer func() {
		UnsubscribeRequestState(updates)
		cancel()
	}()
	if first := waitFrame(t, updates); first.Model != "warmup" {
		t.Fatalf("first frame = %+v, want a warmup snapshot", first)
	}
	sub := subscriptionFor(t, updates)

	// 同一 ID 的终态替换 running，只占一槽；先精确填满，再加一个不同的 ID。
	lost := newRequestState("model-a", "responses", 11, 101)
	lost.markFailed("upstream exploded")
	for i := 1; i < maxPendingPerSubscriber; i++ {
		newRequestState("model-b", "responses", 22, 202)
	}
	stateMu.Lock()
	pending, pendingBytes, reset := len(sub.pending), sub.pendingBytes, sub.resetPending
	stateMu.Unlock()
	if pending != maxPendingPerSubscriber || pendingBytes <= 0 || pendingBytes >= maxPendingBytesPerSub || reset {
		t.Fatalf("at count cap: pending=%d bytes=%d reset=%t, want full count below byte cap without reset", pending, pendingBytes, reset)
	}

	newRequestState("model-b", "responses", 22, 202)
	stateMu.Lock()
	pending, pendingBytes, reset = len(sub.pending), sub.pendingBytes, sub.resetPending
	stateMu.Unlock()
	if !reset || pending > maxPendingPerSubscriber || pendingBytes > maxPendingBytesPerSub {
		t.Fatalf("past count cap: pending=%d bytes=%d reset=%t, want bounded backlog and reset", pending, pendingBytes, reset)
	}

	// 已交给 pump 的首批可以先到；被丢弃的下一批不能越过 Reset 提前送达。
	deadline := time.After(10 * time.Second)
	resetDelivered := false
	for !resetDelivered {
		select {
		case frame, open := <-updates:
			if !open {
				t.Fatal("state channel closed before the reset frame")
			}
			if frame.Reset {
				if frame.State != nil {
					t.Fatal("reset unexpectedly carried request state")
				}
				resetDelivered = true
			} else if frame.State == nil || frame.State.Model != "warmup" {
				t.Fatalf("unexpected frame before reset: %+v", frame)
			}
		case <-deadline:
			t.Fatal("overflowing subscriber never received a reset frame")
		}
	}

	// 被清掉的是真正已结束的请求。普通用户重拉只补回自己的终态，其他用户的行和上游错误都不可见。
	snapshot := GetRequestStateSnapshotForUser(11, false)
	if len(snapshot) != 1 || snapshot[0].ID != lost.ID || snapshot[0].Status != "failed" ||
		snapshot[0].FinishedAt == nil || snapshot[0].Error != "" {
		t.Fatalf("resynced user snapshot = %+v, want only the retained, redacted failure for %d", snapshot, lost.ID)
	}
}

// 字节上限也要生效：少量但很重的帧（长 UA / 长错误串）一样能顶到上限。
func TestSlowSubscriberByteCapTriggersReset(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	ctx, cancel := context.WithCancel(context.Background())
	updates := SubscribeRequestState(ctx)
	defer func() {
		UnsubscribeRequestState(updates)
		cancel()
	}()

	heavy := strings.Repeat("客", 4096)
	for i := 0; i < 400; i++ {
		state := newRequestState("model-a", "responses", 11, 101)
		state.startRound("channel-1", "upstream-model")
		state.finishRound(heavy, 12)
	}
	sub := subscriptionFor(t, updates)
	stateMu.Lock()
	pendingBytes := sub.pendingBytes
	stateMu.Unlock()
	if pendingBytes > maxPendingBytesPerSub {
		t.Fatalf("pending backlog bytes = %d, want <= %d", pendingBytes, maxPendingBytesPerSub)
	}
	for {
		select {
		case frame, open := <-updates:
			if !open {
				t.Fatal("state channel closed before the reset frame")
			}
			if frame.Reset {
				return
			}
		case <-time.After(10 * time.Second):
			t.Fatal("heavy backlog never produced a reset frame")
		}
	}
}

// 进度节流：同一请求 1s 窗口内多次增量只发一帧；窗口外（或窗口被压到 0）才有新帧。
func TestLiveProgressIsCoalescedWithinOneSecond(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	ctx, cancel := context.WithCancel(context.Background())
	updates := SubscribeRequestState(ctx)
	defer func() {
		UnsubscribeRequestState(updates)
		cancel()
	}()

	state := newRequestState("model-a", "responses", 11, 101)
	if frame := waitFrame(t, updates); frame.ID != state.ID || frame.Status != "running" {
		t.Fatalf("first frame = %+v, want running %d", frame, state.ID)
	}

	withLiveProgressInterval(t, time.Hour)
	for i := 0; i < 50; i++ {
		state.observeDeliveredStreamChunk(liveTextChunk("abcdefgh"))
	}
	// 第一个增量立即发一帧（2 token），之后 49 次增量都被窗口吃掉，不允许各自成帧。
	progressFrame := waitFrame(t, updates)
	if progressFrame.ID != state.ID || progressFrame.OutputTokens != 2 {
		t.Fatalf("first progress frame tokens = %d, want 2", progressFrame.OutputTokens)
	}
	expectNoFrame(t, updates, 200*time.Millisecond)

	// 窗口一过，下一帧带的是**累计**值（第 51 个 chunk 之后：51 × 2 = 102 token）。
	withLiveProgressInterval(t, 0)
	state.observeDeliveredStreamChunk(liveTextChunk("abcdefgh"))
	next := waitFrame(t, updates)
	if next.OutputTokens != 102 {
		t.Fatalf("coalesced tokens = %d, want 102 (51 x 2)", next.OutputTokens)
	}
}

// 输出 token 三态：估算累加、上游累计覆盖、未知保持为空（0 不能冒充「已知」）。
func TestLiveOutputTokenSources(t *testing.T) {
	for _, tc := range []struct {
		name       string
		chunks     []*transformerModel.InternalLLMResponse
		wantTokens int64
		wantSource string
	}{
		{
			name:       "估算累加（8 字节文本 = 2 token，两段 = 4）",
			chunks:     []*transformerModel.InternalLLMResponse{liveTextChunk("abcdefg"), liveTextChunk("abcdefg")},
			wantTokens: 4,
			wantSource: liveOutputSourceEstimated,
		},
		{
			name: "上游累计值覆盖而非相加（3,3,7,7 → 7）",
			chunks: []*transformerModel.InternalLLMResponse{
				liveUsageChunk(3), liveUsageChunk(3), liveUsageChunk(7), liveUsageChunk(7),
			},
			wantTokens: 7,
			wantSource: liveOutputSourceUpstream,
		},
		{
			name:       "只有开场/空增量：未知而不是 0",
			chunks:     []*transformerModel.InternalLLMResponse{{Object: "chat.completion.chunk"}},
			wantTokens: 0,
			wantSource: liveOutputSourceUnavailable,
		},
		{
			name:       "上游实报优先于后到的估算",
			chunks:     []*transformerModel.InternalLLMResponse{liveUsageChunk(9), liveTextChunk("abcdefg")},
			wantTokens: 9,
			wantSource: liveOutputSourceUpstream,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetRequestStateForTest()
			t.Cleanup(resetRequestStateForTest)
			withLiveProgressInterval(t, 0)

			state := newRequestState("model-a", "responses", 11, 101)
			for _, chunk := range tc.chunks {
				state.observeDeliveredStreamChunk(chunk)
			}
			snapshot := GetRequestStateSnapshotForUser(11, false)
			if len(snapshot) != 1 {
				t.Fatalf("snapshot = %+v, want one running state", snapshot)
			}
			if snapshot[0].OutputTokens != tc.wantTokens || snapshot[0].OutputTokenSource != tc.wantSource {
				t.Fatalf("output tokens = %d/%q, want %d/%q",
					snapshot[0].OutputTokens, snapshot[0].OutputTokenSource, tc.wantTokens, tc.wantSource)
			}
		})
	}
}

// 首字只认真实业务输出：心跳/开场不算，且一旦设下不会被下一轮重置或覆写。
func TestFirstOutputIgnoresHeartbeatsAndIsSetOnce(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withLiveProgressInterval(t, 0)
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	withLiveStateClock(t, &now)

	state := newRequestState("model-a", "responses", 11, 101)
	// 心跳 / 空开场：没有任何业务文本，不许算首字。
	state.observeDeliveredStreamChunk(&transformerModel.InternalLLMResponse{Object: "chat.completion.chunk"})
	if got := GetRequestStateSnapshotForUser(11, false)[0].FirstOutputMs; got != 0 {
		t.Fatalf("heartbeat-only chunk set first output = %dms", got)
	}

	now = now.Add(1500 * time.Millisecond)
	state.observeDeliveredStreamChunk(liveTextChunk("abcdefg"))
	if got := GetRequestStateSnapshotForUser(11, false)[0].FirstOutputMs; got != 1500 {
		t.Fatalf("first output = %dms, want 1500ms", got)
	}

	// 换轮：本轮 token 归零，但首字属于整个请求，不能被覆写。
	now = now.Add(2 * time.Second)
	state.startRound("channel-2", "upstream-model-2")
	state.observeDeliveredStreamChunk(liveTextChunk("abc"))
	snapshot := GetRequestStateSnapshotForUser(11, false)[0]
	if snapshot.FirstOutputMs != 1500 {
		t.Fatalf("first output was overwritten on a new round: %dms", snapshot.FirstOutputMs)
	}
	if snapshot.OutputTokens != 1 {
		t.Fatalf("round token counter did not restart: %d", snapshot.OutputTokens)
	}
}

// 救援轮数只在真正进入一轮派发时累加；普通用户看不到这个调度细节。
func TestRescueRoundsAreCountedPerDispatchAndAdminOnly(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	state := newRequestState("model-a", "responses", 11, 101)
	state.noteRescueRoundStarted()
	state.noteRescueRoundStarted()

	admin := GetRequestStateSnapshotForUser(11, true)[0]
	if admin.RescueRounds != 2 {
		t.Fatalf("admin rescue rounds = %d, want 2", admin.RescueRounds)
	}
	user := GetRequestStateSnapshotForUser(11, false)[0]
	if user.RescueRounds != 0 {
		t.Fatalf("normal user saw dispatch detail: rescue rounds = %d", user.RescueRounds)
	}
}

// 重连空档：连接断开期间开始并结束的短请求，重新订阅时的首批快照必须带上它（保留期内）。
func TestSubscribeSnapshotCarriesRetainedTerminalAcrossReconnect(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withFinishedRetentionForTest(t, 45)
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	withLiveStateClock(t, &now)

	// 没有任何订阅者时开始并结束（正是 1–15s 重连空档的样子）。
	state := newRequestState("model-a", "responses", 11, 101)
	state.startRound("channel-1", "upstream-model")
	state.finishRound("upstream timeout", 900)
	state.markFailed("upstream timeout")

	ctx, cancel := context.WithCancel(context.Background())
	updates := SubscribeRequestState(ctx)
	frame := waitFrame(t, updates)
	if frame.ID != state.ID || frame.Status != "failed" {
		t.Fatalf("reconnect snapshot frame = %+v, want failed request %d", frame, state.ID)
	}
	UnsubscribeRequestState(updates)
	cancel()

	// 过了保留期：快照与新的订阅都不再包含它（有界保留，不是无损审计流）。
	now = now.Add(45 * time.Second)
	if got := GetRequestStateSnapshotForUser(11, false); len(got) != 0 {
		t.Fatalf("expired terminal still in snapshot: %+v", got)
	}
	ctx, cancel = context.WithCancel(context.Background())
	updates = SubscribeRequestState(ctx)
	expectNoFrame(t, updates, 200*time.Millisecond)
	UnsubscribeRequestState(updates)
	cancel()
}

// 终态不回退：结束后再来的进度/再标记都不许把行改回 running 或覆盖结论。
func TestTerminalStateNeverRevertsToRunning(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withLiveProgressInterval(t, 0)

	state := newRequestState("model-a", "responses", 11, 101)
	state.startRound("channel-1", "upstream-model")
	state.observeDeliveredStreamChunk(liveTextChunk("abcdefg"))
	state.markSuccess()

	// 迟到的进度（例如最后一个 chunk 与终态竞争）与重复终态都必须被忽略。
	state.observeDeliveredStreamChunk(liveTextChunk("late output"))
	state.markFailed("late failure")

	snapshot := GetRequestStateSnapshotForUser(11, true)
	if len(snapshot) != 1 {
		t.Fatalf("snapshot = %+v, want one finished state", snapshot)
	}
	if snapshot[0].Status != "success" || snapshot[0].Error != "" {
		t.Fatalf("terminal state changed: status=%q error=%q", snapshot[0].Status, snapshot[0].Error)
	}
}

// 非管理员的进度字段：只给 token 计数与时间，不给渠道/上游模型/attempts/救援轮。
func TestLiveProgressRedactionKeepsOnlyCountersForNormalUsers(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withLiveProgressInterval(t, 0)
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	withLiveStateClock(t, &now)

	state := newRequestState("model-a", "responses", 11, 101)
	state.startRound("channel-secret", "upstream-secret")
	now = now.Add(time.Second)
	state.observeDeliveredStreamChunk(liveTextChunk("abcdefg"))
	state.noteRescueRoundStarted()
	state.markFailed("upstream secret detail")

	user := GetRequestStateSnapshotForUser(11, false)[0]
	if user.OutputTokens != 2 || user.OutputTokenSource != liveOutputSourceEstimated || user.FirstOutputMs != 1000 {
		t.Fatalf("normal user progress = %d/%q/%dms, want 2/estimated/1000ms",
			user.OutputTokens, user.OutputTokenSource, user.FirstOutputMs)
	}
	if user.TargetChannel != "" || user.TargetModel != "" || user.Attempts != nil || user.Error != "" || user.RescueRounds != 0 || user.InterventionID != "" {
		t.Fatalf("routing/dispatch detail leaked to normal user: %+v", user)
	}

	admin := GetRequestStateSnapshotForUser(11, true)[0]
	if admin.TargetChannel != "channel-secret" || admin.RescueRounds != 1 || admin.Error != "upstream secret detail" {
		t.Fatalf("admin detail lost: %+v", admin)
	}
}

// B08 + C03：普通用户拿到的实时 DTO 是**字段白名单**——不是「拼完再清零」。
// 真实调度（round/sending/目标渠道/上游模型/attempts/救援轮数/救援关联）连 JSON 键都不出现，
// 这样以后往 RequestState 加调度字段时不会默认漏给普通用户。
func TestNormalUserLiveDTOIsFieldAllowlist(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withLiveProgressInterval(t, 0)
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	withLiveStateClock(t, &now)

	state := newRequestState("model-a", "responses", 11, 101)
	state.BindRequestID("1234567890")
	state.startRound("channel-secret", "upstream-secret")
	state.startRound("channel-secret-2", "upstream-secret-2")
	state.noteRescueRoundStarted()
	state.BindInterventionID("iv-secret")
	now = now.Add(700 * time.Millisecond)
	state.observeDeliveredStreamChunk(liveTextChunk("abcdefg"))

	payload, err := json.Marshal(RedactRequestState(state, false))
	if err != nil {
		t.Fatalf("marshal user snapshot: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("unmarshal user snapshot: %v", err)
	}
	for _, forbidden := range []string{
		"round", "sending", "target_channel", "target_model", "attempts",
		"rescue_rounds", "intervention_id", "rescuable", "error", "business_committed",
	} {
		if _, ok := fields[forbidden]; ok {
			t.Fatalf("normal user DTO leaked dispatch field %q: %s", forbidden, payload)
		}
	}
	// 允许的公开字段仍在：状态/模型/时间/进度/公开 request id。
	for _, allowed := range []string{"id", "request_id", "status", "started_at", "model", "endpoint", "output_tokens", "output_token_source", "first_output_ms"} {
		if _, ok := fields[allowed]; !ok {
			t.Fatalf("normal user DTO lost public field %q: %s", allowed, payload)
		}
	}
	if fields["request_id"] != "1234567890" {
		t.Fatalf("request_id = %v, want 1234567890", fields["request_id"])
	}
	if fields["output_tokens"] != float64(2) || fields["first_output_ms"] != float64(700) {
		t.Fatalf("user progress = %v/%v, want 2/700", fields["output_tokens"], fields["first_output_ms"])
	}

	// 管理员仍然拿全部真相（round/sending/attempts/救援轮数/原始错误）。
	admin := RedactRequestState(state, true)
	if admin.Round != 2 || !admin.Sending || len(admin.Attempts) != 2 || admin.RescueRounds != 1 || admin.InterventionID != "iv-secret" {
		t.Fatalf("admin detail lost: %+v", admin)
	}
}

// C10 + C14：终态把这些计数**定格**——晚到的 chunk 不许再改 token/首字；
// 没有观察到任何输出的终态行 source 保持未知（UI 据此显示「未交付」而不是「等待首字」）。
func TestTerminalFrameFreezesOutputCounters(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withLiveProgressInterval(t, 0)
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	withLiveStateClock(t, &now)

	state := newRequestState("model-a", "responses", 11, 101)
	now = now.Add(1500 * time.Millisecond)
	state.observeDeliveredStreamChunk(liveTextChunk("abcdefg"))
	state.markSuccess()

	frozen := GetRequestStateSnapshotForUser(11, false)[0]
	if frozen.OutputTokens != 2 || frozen.OutputTokenSource != liveOutputSourceEstimated || frozen.FirstOutputMs != 1500 {
		t.Fatalf("frozen progress = %d/%q/%dms, want 2/estimated/1500ms",
			frozen.OutputTokens, frozen.OutputTokenSource, frozen.FirstOutputMs)
	}

	// 终态之后迟到的 chunk：既不许改计数，也不许把帧重新发布出去。
	now = now.Add(2 * time.Second)
	state.observeDeliveredStreamChunk(liveTextChunk("late output after the request finished"))
	after := GetRequestStateSnapshotForUser(11, false)[0]
	if after.OutputTokens != 2 || after.FirstOutputMs != 1500 {
		t.Fatalf("late chunk changed the frozen terminal progress: %d/%dms", after.OutputTokens, after.FirstOutputMs)
	}

	// 从未观察到输出的失败请求：未知就是未知（0 token / 空来源 / 0 首字），不冒充「0 输出」。
	silent := newRequestState("model-a", "responses", 11, 101)
	silent.markFailedProjectedAs(errors.New("upstream exploded"), 429, "channel_rate_limited")
	finished := findSnapshotByID(t, GetRequestStateSnapshotForUser(11, false), silent.ID)
	if finished.OutputTokens != 0 || finished.OutputTokenSource != liveOutputSourceUnavailable || finished.FirstOutputMs != 0 {
		t.Fatalf("silent terminal progress = %d/%q/%dms, want 0/unknown/0ms",
			finished.OutputTokens, finished.OutputTokenSource, finished.FirstOutputMs)
	}
}

// findSnapshotByID 从快照里取指定请求（快照顺序来自 map 遍历，不能靠下标）。
func findSnapshotByID(t *testing.T, snapshot []*RequestState, id uint64) *RequestState {
	t.Helper()
	for _, state := range snapshot {
		if state.ID == id {
			return state
		}
	}
	t.Fatalf("snapshot %+v is missing request %d", snapshot, id)
	return nil
}

// C07：统一公开投影按「非空即定稿」写入——后续没有新投影的收尾不得把它抹成 0/""。
func TestTerminalPublicProjectionIsWriteOnce(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	state := newRequestState("model-a", "responses", 11, 101)
	state.markFailedProjectedAs(errors.New("channel gate: all candidates busy"), 429, "channel_rate_limited")
	state.markFailedWithProjection("late cleanup without projection", 0, "", 0, "")

	admin := GetRequestStateSnapshotForUser(11, true)[0]
	if admin.ErrorStatus != 429 || admin.ErrorCode != "channel_rate_limited" {
		t.Fatalf("public projection = %d/%q, want 429/channel_rate_limited", admin.ErrorStatus, admin.ErrorCode)
	}
	user := GetRequestStateSnapshotForUser(11, false)[0]
	if user.ErrorStatus != 429 || user.ErrorCode != "channel_rate_limited" {
		t.Fatalf("user public projection = %d/%q, want 429/channel_rate_limited", user.ErrorStatus, user.ErrorCode)
	}
}

// C15：开始时刻与首字/终态共用注入时钟，断言不再依赖真实钟。
func TestLiveStateTimestampsShareInjectedClock(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withLiveProgressInterval(t, 0)
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	withLiveStateClock(t, &now)

	state := newRequestState("model-a", "responses", 11, 101)
	if !state.StartedAt.Equal(now) {
		t.Fatalf("started_at = %v, want the injected clock %v", state.StartedAt, now)
	}
	now = now.Add(900 * time.Millisecond)
	state.observeDeliveredStreamChunk(liveTextChunk("abcdefg"))
	now = now.Add(100 * time.Millisecond)
	state.markSuccess()

	snapshot := GetRequestStateSnapshotForUser(11, false)[0]
	if snapshot.FirstOutputMs != 900 {
		t.Fatalf("first output = %dms, want 900ms", snapshot.FirstOutputMs)
	}
	if snapshot.FinishedAt == nil || !snapshot.FinishedAt.Equal(now) || snapshot.TotalLatency != 1000 {
		t.Fatalf("finished_at/total_latency = %v/%d, want %v/1000", snapshot.FinishedAt, snapshot.TotalLatency, now)
	}
}
