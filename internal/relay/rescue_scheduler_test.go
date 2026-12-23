package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 本文件是三档统一救援调度器（rescue_scheduler.go）的验收：名义退避轨迹、Retry-After
// 不分档位取 max、绝对截止（双时钟回归）、五种停手，以及单成员/双成员/取消/已交付的端到端
// 行为。端到端一律注入零抖动，让退避下限可以被精确断言。

// withZeroRescueJitter 把抖动源固定成 0：测试要断言的是退避下限，不是随机序列。
func withZeroRescueJitter(t *testing.T) {
	t.Helper()
	prev := rescueJitterSource
	rescueJitterSource = func() float64 { return 0 }
	t.Cleanup(func() { rescueJitterSource = prev })
}

func TestRescueSchedulerNominalSchedule(t *testing.T) {
	withZeroRescueJitter(t)
	scheduler := newRescueScheduler(time.Time{})
	want := []time.Duration{
		500 * time.Millisecond,
		time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		8 * time.Second,
		8 * time.Second,
	}
	for round, wantWait := range want {
		if got := scheduler.jitteredWait(round + 1); got != wantWait {
			t.Fatalf("round %d wait = %v, want %v", round+1, got, wantWait)
		}
	}
	// 大轮次不溢出：指数饱和到 8s 而不是继续翻倍。
	if got := scheduler.jitteredWait(80); got != rescueMaxWait {
		t.Fatalf("round 80 wait = %v, want the %v ceiling", got, rescueMaxWait)
	}
	if got := scheduler.jitteredWait(0); got != rescueBaseWait {
		t.Fatalf("round 0 wait = %v, want the %v base", got, rescueBaseWait)
	}
}

// TestRescueSchedulerJitterIsBoundedAndNonNegative: 抖动只加不减、且有 20% 上限。
// 任何输入（包括越界的注入电平）都不得让派发早于名义下限，也不得突破封顶。
func TestRescueSchedulerJitterIsBoundedAndNonNegative(t *testing.T) {
	for _, level := range []float64{0, 0.01, 0.5, 1, 1.5, -1} {
		prev := rescueJitterSource
		rescueJitterSource = func() float64 { return level }
		t.Cleanup(func() { rescueJitterSource = prev })

		scheduler := newRescueScheduler(time.Time{})
		for round := 1; round <= 12; round++ {
			nominal := scheduler.nominalWait(round)
			got := scheduler.jitteredWait(round)
			if got < nominal {
				t.Fatalf("jitter level %v round %d: wait %v is below the nominal %v", level, round, got, nominal)
			}
			if ceiling := nominal + nominal/5; got > ceiling {
				t.Fatalf("jitter level %v round %d: wait %v exceeds the 20%% bound %v", level, round, got, ceiling)
			}
		}
	}
}

// TestRescueSchedulerRetryAfterFloorIsTierIndependent: 调度器的输入里根本没有「熔断档位」——
// Retry-After 对 direct/gentle/standard 一样是硬下限（旧的 !sawNoBreakerChannel 例外没有位置）。
func TestRescueSchedulerRetryAfterFloorIsTierIndependent(t *testing.T) {
	withZeroRescueJitter(t)
	now := time.Now()
	for _, tier := range []string{
		dbmodel.CircuitModeDirect,
		dbmodel.CircuitModeGentle,
		dbmodel.CircuitModeStandard,
	} {
		scheduler := newRescueScheduler(time.Time{})
		scheduler.setWindow(60*time.Second, true)
		scheduler.begin(now)
		decision := scheduler.next(rescueScheduleInput{Now: now, RetryAfter: 2 * time.Second})
		if !decision.Dispatch || decision.Wait != 2*time.Second {
			t.Fatalf("tier %s: decision = %+v, want a dispatch after the upstream floor 2s", tier, decision)
		}
	}
}

// TestRescueSchedulerRetryAfterPastDeadlineStops 是「Retry-After 落在窗口截止之后就不再派发」。
func TestRescueSchedulerRetryAfterPastDeadlineStops(t *testing.T) {
	withZeroRescueJitter(t)
	now := time.Now()
	scheduler := newRescueScheduler(time.Time{})
	scheduler.setWindow(2*time.Second, true)
	scheduler.begin(now)

	decision := scheduler.next(rescueScheduleInput{Now: now, RetryAfter: 5 * time.Second})
	if decision.Dispatch || decision.StopReason != rescueStopRetryAfterLate {
		t.Fatalf("decision = %+v, want a stop with reason %q", decision, rescueStopRetryAfterLate)
	}
	// 窗口内等得到的 floor 照常派发（不是一律拒绝 Retry-After）。
	decision = scheduler.next(rescueScheduleInput{Now: now, RetryAfter: time.Second})
	if !decision.Dispatch || decision.Wait != time.Second {
		t.Fatalf("decision = %+v, want a dispatch after 1s", decision)
	}
}

// TestRescueSchedulerReentryDoesNotCloseTheWindowEarly 锁死双时钟反例：
// 首失败 S、窗口 300s、请求总截止 S+200s；在 S+120s 重入时旧算法算出 S+min(300,200-120)=S+80s
// （已经过去）→ 提前收窗。正确值是绝对 min(S+300s, S+200s)=S+200s，任何重入都算它。
func TestRescueSchedulerReentryDoesNotCloseTheWindowEarly(t *testing.T) {
	withZeroRescueJitter(t)
	S := time.Unix(1_700_000_000, 0)
	requestDeadline := S.Add(200 * time.Second)
	scheduler := newRescueScheduler(requestDeadline)
	scheduler.begin(S)

	reentry := S.Add(120 * time.Second)
	if got := scheduler.deadline(); !got.Equal(requestDeadline) {
		t.Fatalf("deadline = %v, want the absolute %v", got, requestDeadline)
	}
	// 旧混算形状：S + min(autoRescueCap, 请求剩余 80s) = S+80s，在 S+120s 时已经过去。
	mixed := S.Add(80 * time.Second)
	if mixed.After(reentry) {
		t.Fatal("fixture does not reproduce the old mixed-clock shape")
	}
	if !scheduler.dispatchable(reentry) {
		t.Fatal("120s into a 200s deadline the window must still be open")
	}
	decision := scheduler.next(rescueScheduleInput{Now: reentry})
	if !decision.Dispatch {
		t.Fatalf("decision = %+v, want a dispatch: re-entry must not shorten the window", decision)
	}
	if !scheduler.dispatchable(reentry.Add(decision.Wait)) {
		t.Fatal("the next dispatch must still land inside the absolute deadline")
	}
}

// TestRescueSchedulerWaitsInsideWindowForLocalRecoveryPastDeadline: 成员要到窗口之外才恢复时，
// 在窗口内等到点再收尾——不空转、不提前失败，更不在窗口外补发（熔断/冷却全满的救援等待）。
func TestRescueSchedulerWaitsInsideWindowForLocalRecoveryPastDeadline(t *testing.T) {
	withZeroRescueJitter(t)
	now := time.Unix(1_700_000_000, 0)
	scheduler := newRescueScheduler(time.Time{})
	scheduler.setWindow(2*time.Second, true)
	scheduler.begin(now)

	decision := scheduler.next(rescueScheduleInput{Now: now, LocalRecovery: 30 * time.Second})
	if !decision.Dispatch || decision.Wait != 2*time.Second {
		t.Fatalf("decision = %+v, want a wait until the 2s window closes", decision)
	}
	if scheduler.dispatchable(now.Add(decision.Wait)) {
		t.Fatal("a dispatch at the deadline itself is forbidden")
	}
	stop := scheduler.next(rescueScheduleInput{Now: now.Add(decision.Wait)})
	if stop.Dispatch || stop.StopReason != rescueStopWindowExhausted {
		t.Fatalf("decision at the deadline = %+v, want a stop with reason %q", stop, rescueStopWindowExhausted)
	}
}

// TestRescueSchedulerNominalBackoffBeyondWindowStops: 本地退避本身已经超出窗口时直接收尾，
// 不像成员恢复那样把窗口睡满。
func TestRescueSchedulerNominalBackoffBeyondWindowStops(t *testing.T) {
	withZeroRescueJitter(t)
	now := time.Unix(1_700_000_000, 0)
	scheduler := newRescueScheduler(time.Time{})
	scheduler.setWindow(3*time.Second, true)
	scheduler.begin(now.Add(-2700 * time.Millisecond))

	decision := scheduler.next(rescueScheduleInput{Now: now})
	if decision.Dispatch || decision.StopReason != rescueStopWindowExhausted {
		t.Fatalf("decision = %+v, want a stop with reason %q", decision, rescueStopWindowExhausted)
	}
}

// TestRescueSchedulerStopsOnRequestLevelFacts 表驱动覆盖五个停点里不依赖时钟的四个，外加
// 「档内没有任何可派发成员」。
func TestRescueSchedulerStopsOnRequestLevelFacts(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cases := []struct {
		name   string
		mutate func(*rescueScheduleInput)
		want   rescueStopReason
	}{
		{name: "admin disabled", mutate: func(in *rescueScheduleInput) { in.AdminDisabled = true }, want: rescueStopAdminDisabled},
		{name: "client gone", mutate: func(in *rescueScheduleInput) { in.ClientGone = true }, want: rescueStopClientGone},
		{name: "business committed", mutate: func(in *rescueScheduleInput) { in.BusinessCommitted = true }, want: rescueStopCommitted},
		{name: "unrecoverable error", mutate: func(in *rescueScheduleInput) { in.Unrecoverable = true }, want: rescueStopUnrecoverable},
		{name: "plan without a target", mutate: func(in *rescueScheduleInput) {
			in.PlanMembersOnly = true
			in.PlanRetryable = false
		}, want: rescueStopNoTarget},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scheduler := newRescueScheduler(time.Time{})
			scheduler.setWindow(time.Minute, true)
			scheduler.begin(now)
			input := rescueScheduleInput{Now: now}
			tc.mutate(&input)
			decision := scheduler.next(input)
			if decision.Dispatch || decision.StopReason != tc.want {
				t.Fatalf("decision = %+v, want a stop with reason %q", decision, tc.want)
			}
		})
	}
}

// TestBreakerTierRecoveryWaitUsesResolvedMode 锁住 gentle 不被当成 direct：两者都带着旧的
// DisableCircuitBreaker=true，救援判定必须认 ResolveCircuitMode() 的真实档位。gentle 会记软
// 冷却/休息，若把它读成 direct（旧行为）就会把这段冷却整段跳过。
func TestBreakerTierRecoveryWaitUsesResolvedMode(t *testing.T) {
	setupRescueDeadlineDB(t)
	ctx := context.Background()
	const requestModel, upstreamModel = "tier-mode-request", "tier-mode-upstream"
	cases := []struct {
		name     string
		mode     string
		wantZero bool
	}{
		{name: "direct", mode: dbmodel.CircuitModeDirect, wantZero: true},
		{name: "gentle", mode: dbmodel.CircuitModeGentle},
		{name: "standard", mode: dbmodel.CircuitModeStandard},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			channel := rescueSchedulerTierChannel(t, ctx, "http://127.0.0.1:9", "tier-mode-"+tc.name, requestModel, upstreamModel, tc.mode)
			if channel.ResolveCircuitMode() != tc.mode {
				t.Fatalf("fixture: resolved mode = %q, want %q", channel.ResolveCircuitMode(), tc.mode)
			}
			if tc.mode != dbmodel.CircuitModeStandard && !channel.DisableCircuitBreaker {
				t.Fatalf("fixture: %s must also set the legacy DisableCircuitBreaker bool", tc.mode)
			}
			balancer.RecordRuntimeFailure(channel.ID, channel.Keys[0].ID, upstreamModel, http.StatusTooManyRequests, 0, 3*time.Second)
			item := dbmodel.GroupItem{ChannelID: channel.ID, ModelName: upstreamModel}
			wait := planMemberRecoveryWait(&channel, item, "chat", nil)
			if tc.wantZero {
				if wait != 0 {
					t.Fatalf("a direct channel records no health state, so its recovery wait must be 0, got %v", wait)
				}
				return
			}
			if wait <= 0 {
				t.Fatalf("a %s channel with a recorded soft cooldown must report a recovery wait, got %v", tc.mode, wait)
			}
		})
	}
}

// rescueSchedulerTierChannel 建档一条带明确熔断档位的普通渠道：走正常建档路径，档位由
// NormalizeCircuitProtection 落成 CircuitMode 与旧布尔的一致组合（gentle 也置旧布尔 true，
// 但绝不是 direct）。
func rescueSchedulerTierChannel(t *testing.T, ctx context.Context, upstreamURL, name, requestModel, upstreamModel, mode string) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:         name,
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		CircuitMode:  mode,
		Model:        upstreamModel,
		ModelMapping: map[string]string{requestModel: upstreamModel},
		Priority:     1,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "rescue-tier-key-" + name}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	balancer.ResetChannel(channel.ID)
	return channel
}

// rescueSchedulerUpstream 是可编排的假上游：前 failFirst 次按 failStatus（可带 Retry-After）
// 失败，之后返回一份真实内容；每次都记下到达时刻。
func rescueSchedulerUpstream(t *testing.T, failFirst, failStatus int, retryAfter, model string) (*httptest.Server, func() []time.Time) {
	t.Helper()
	var mu sync.Mutex
	var stamps []time.Time
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		hits++
		n := hits
		stamps = append(stamps, time.Now())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if failFirst < 0 || n <= failFirst {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(failStatus)
			_, _ = w.Write([]byte(`{"error":{"message":"fixture upstream busy","type":"server_error"}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"rescue-ok","object":"chat.completion","model":"` + model +
			`","choices":[{"index":0,"message":{"role":"assistant","content":"RESCUED"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return server, func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Time(nil), stamps...)
	}
}

// rescueDispatchGapsOK 断言同一目标连续两次派发的间隔不低于该轮的名义退避下限（零抖动）。
func rescueDispatchGapsOK(t *testing.T, stamps []time.Time) {
	t.Helper()
	rescueDispatchGapsOKUntil(t, stamps, time.Time{})
}

// rescueDispatchGapsOKUntil 同上，但允许「窗口内的最后一次机会」被有意收紧（A07：D 前
// 还剩 ≥500ms 时把最后一次等待收紧到 D-200ms）。放宽只适用于真正落在窗口末尾的那一发，
// 其它任何早于名义下限的派发仍然判失败；deadline 为零值时不允话任何收紧。
func rescueDispatchGapsOKUntil(t *testing.T, stamps []time.Time, deadline time.Time) {
	t.Helper()
	for i := 1; i < len(stamps); i++ {
		floor := rescueBaseWait
		for round := 1; round < i; round++ {
			floor *= 2
			if floor >= rescueMaxWait {
				floor = rescueMaxWait
				break
			}
		}
		gap := stamps[i].Sub(stamps[i-1])
		if gap >= floor-floor/50 {
			continue
		}
		if !deadline.IsZero() &&
			!stamps[i].Before(deadline.Add(-rescueFinalAttemptLead-400*time.Millisecond)) &&
			!stamps[i].After(deadline.Add(300*time.Millisecond)) {
			continue // 收紧后的最后一次机会：合法
		}
		t.Fatalf("dispatch %d came %s after the previous one; round %d must not fire earlier than %s (series=%v)",
			i+1, gap, i, floor, stamps)
	}
}

// TestSingleMemberPlanRescuesOnEveryBreakerTier：单成员档（一条渠道一把 key）在 direct /
// gentle / standard 三档都会被反复重试同一目标，直到成功；每次真实派发都不早于名义退避。
// direct 走完整的两轮退避；gentle/standard 会先等成员自己的软冷却（429 落地的 5s），
// 这是既有健康口径，断言只取下限。
func TestSingleMemberPlanRescuesOnEveryBreakerTier(t *testing.T) {
	cases := []struct {
		name      string
		mode      string
		failFirst int
	}{
		{name: "direct", mode: dbmodel.CircuitModeDirect, failFirst: 2},
		{name: "gentle", mode: dbmodel.CircuitModeGentle, failFirst: 1},
		{name: "standard", mode: dbmodel.CircuitModeStandard, failFirst: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, key, _, _ := tierRelayFixture(t)
			enableAutomaticRescue(t)
			withZeroRescueJitter(t)
			withAutoRescueCap(t, 30*time.Second)

			const upstreamModel = "tier-rescue-upstream"
			upstream, stamps := rescueSchedulerUpstream(t, tc.failFirst, http.StatusTooManyRequests, "", tierRequestModel)
			member := rescueSchedulerTierChannel(t, ctx, upstream.URL, "rescue-tier-"+tc.name, tierRequestModel, upstreamModel, tc.mode)
			withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, member)

			rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
			times := stamps()
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "RESCUED") {
				t.Fatalf("single-member %s plan must be rescued to a real answer, got %d %q (%d dispatches)",
					tc.name, rec.Code, rec.Body.String(), len(times))
			}
			if len(times) != tc.failFirst+1 {
				t.Fatalf("expected %d dispatches (failures + the successful retry), got %d", tc.failFirst+1, len(times))
			}
			rescueDispatchGapsOK(t, times)
		})
	}
}

// TestRetryAfterFloorDelaysTheNextDispatch: 上游 Retry-After: 2（普通渠道，非档内）时第二次
// 派发不得早于 2s——上限 8s 的本地退避绝不能把它截短。
func TestRetryAfterFloorDelaysTheNextDispatch(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 10*time.Second)

	const upstreamModel = "retry-after-floor-upstream"
	upstream, stamps := rescueSchedulerUpstream(t, 1, http.StatusTooManyRequests, "2", tierRequestModel)
	member := rescueSchedulerTierChannel(t, ctx, upstream.URL, "retry-after-floor", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, member)

	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
	times := stamps()
	if rec.Code != http.StatusOK || len(times) != 2 {
		t.Fatalf("expected one retry after the upstream floor, got %d %q (%d dispatches)", rec.Code, rec.Body.String(), len(times))
	}
	if gap := times[1].Sub(times[0]); gap < 1900*time.Millisecond {
		t.Fatalf("the second dispatch came %s after the first; Retry-After: 2 must not be shortened", gap)
	}
}

// TestRetryAfterPastWindowStopsInsteadOfRefiring: Retry-After 落在救援窗口之外时只发一次。
// 重打只会再吃一次拒绝，收尾要把上游真实状态码交给调用方。
func TestRetryAfterPastWindowStopsInsteadOfRefiring(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, time.Second)

	const upstreamModel = "retry-after-window-upstream"
	upstream, stamps := rescueSchedulerUpstream(t, -1, http.StatusTooManyRequests, "5", tierRequestModel)
	member := rescueSchedulerTierChannel(t, ctx, upstream.URL, "retry-after-window", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, member)

	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
	if got := len(stamps()); got != 1 {
		t.Fatalf("a Retry-After past the rescue window must not be re-dispatched, got %d dispatches", got)
	}
	if rec.Code == http.StatusOK {
		t.Fatalf("a request that never got content must not end as 200: %q", rec.Body.String())
	}
}

// TestPersistent429IsBoundedByTheWindow: 单成员 direct 持续 429（无 Retry-After）时，派发次数
// 由窗口与退避共同收口（3s 窗口内 0 / 0.5 / 1.5s 三发），到点收尾；不是每秒炮击，也不是无限重试。
func TestPersistent429IsBoundedByTheWindow(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 3*time.Second)

	const upstreamModel = "persistent-429-upstream"
	upstream, stamps := rescueSchedulerUpstream(t, -1, http.StatusTooManyRequests, "", tierRequestModel)
	member := rescueSchedulerTierChannel(t, ctx, upstream.URL, "persistent-429", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, member)

	startedAt := time.Now()
	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
	elapsed := time.Since(startedAt)

	times := stamps()
	if len(times) < 2 {
		t.Fatalf("the single member must be retried at least once, got %d dispatches", len(times))
	}
	if len(times) > 6 {
		t.Fatalf("a 3s window fired %d dispatches; the schedule must bound the round count", len(times))
	}
	if elapsed > 8*time.Second {
		t.Fatalf("the rescue must end at its window, took %s", elapsed)
	}
	if rec.Code == http.StatusOK {
		t.Fatalf("a request that never got content must not end as 200: %q", rec.Body.String())
	}
	// 窗口内的最后一次机会会被收紧到 D-200ms（A07），其余间隔仍必须守住名义下限。
	rescueDispatchGapsOKUntil(t, times, startedAt.Add(3*time.Second))
}

// TestRescueNeverReHitsTheSameMemberWithinTheBackoff 是 9fe8799a 的防回归：两个档内成员都
// 持续失败时，每个成员都不能在退避下限内被重打（旧实现按秒重扫同一批），且窗口到点收尾。
func TestRescueNeverReHitsTheSameMemberWithinTheBackoff(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 3*time.Second)

	const upstreamModel = "no-hammer-upstream"
	a, aStamps := rescueSchedulerUpstream(t, -1, http.StatusTooManyRequests, "", tierRequestModel)
	b, bStamps := rescueSchedulerUpstream(t, -1, http.StatusTooManyRequests, "", tierRequestModel)
	memberA := rescueSchedulerTierChannel(t, ctx, a.URL, "no-hammer-a", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	memberB := rescueSchedulerTierChannel(t, ctx, b.URL, "no-hammer-b", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, memberA, memberB)

	startedAt := time.Now()
	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
	timesA, timesB := aStamps(), bStamps()
	if rec.Code == http.StatusOK {
		t.Fatalf("two always-failing members must not end as 200: %q", rec.Body.String())
	}
	for name, series := range map[string][]time.Time{"a": timesA, "b": timesB} {
		if len(series) == 0 {
			t.Fatalf("member %s was never dispatched: the rescue must visit both plan members", name)
		}
		if len(series) > 4 {
			t.Fatalf("member %s got %d dispatches in a 3s window; that is the per-second hammering 9fe8799a fixed", name, len(series))
		}
		rescueDispatchGapsOKUntil(t, series, startedAt.Add(3*time.Second))
	}
}

// TestTwoMemberPlanKeepsImmediateHandover: 档内还有没试过、此刻可发的成员时立刻换人——
// 第二次派发绝不等到本地退避之后（双成员旧行为不回退）。
func TestTwoMemberPlanKeepsImmediateHandover(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 5*time.Second)

	const upstreamModel = "handover-upstream"
	failing, failingStamps := rescueSchedulerUpstream(t, -1, http.StatusTooManyRequests, "", tierRequestModel)
	healthy, healthyStamps := rescueSchedulerUpstream(t, 0, http.StatusTooManyRequests, "", tierRequestModel)
	memberFailing := rescueSchedulerTierChannel(t, ctx, failing.URL, "handover-failing", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	memberHealthy := rescueSchedulerTierChannel(t, ctx, healthy.URL, "handover-healthy", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, memberFailing, memberHealthy)

	handoverStartedAt := time.Now()
	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
	handoverElapsed := time.Since(handoverStartedAt)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "RESCUED") {
		t.Fatalf("the untried healthy member must answer, got %d %q", rec.Code, rec.Body.String())
	}
	// 档内还有没试过的成员时不得插一轮退避：整轮应当在第一个名义退避（500ms）内完成。
	if handoverElapsed > 800*time.Millisecond {
		t.Fatalf("the in-plan hand-over took %s; an untried member must not wait for the rescue backoff", handoverElapsed)
	}
	failures, successes := failingStamps(), healthyStamps()
	if len(successes) != 1 {
		t.Fatalf("the healthy member must answer exactly once, got %d dispatches", len(successes))
	}
	if len(failures) > 0 {
		if gap := successes[0].Sub(failures[0]); gap > 400*time.Millisecond {
			t.Fatalf("the untried member took over after %s; an in-plan hand-over must not wait for the backoff", gap)
		}
	}
}

// TestClientCancelStopsRescueImmediately: 客户端断开后立即停止等待与派发，之后零新增上游请求。
func TestClientCancelStopsRescueImmediately(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 10*time.Second)

	const upstreamModel = "cancel-upstream"
	upstream, stamps := rescueSchedulerUpstream(t, -1, http.StatusTooManyRequests, "", tierRequestModel)
	member := rescueSchedulerTierChannel(t, ctx, upstream.URL, "cancel-member", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, member)

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		postTierChatWithContext(tierChatRouter(), reqCtx, key.APIKey)
	}()

	// 等第一次真实派发，然后挂断客户端。
	deadline := time.Now().Add(5 * time.Second)
	for len(stamps()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay must stop when the caller's context is canceled")
	}
	after := len(stamps())
	time.Sleep(1200 * time.Millisecond)
	if later := len(stamps()); later != after {
		t.Fatalf("the rescue dispatched %d more upstream request(s) after the caller canceled", later-after)
	}
}

// TestBusinessCommittedContentIsNotResent: 已经向客户端写出业务内容后不得重发（终态就地如实结束）。
func TestBusinessCommittedContentIsNotResent(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 5*time.Second)

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(chatContentEvent("COMMITTED-NO-RESEND")))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 内容已经交付，然后连接结束：不允许再换任何目标重发。
	}))
	t.Cleanup(func() {
		upstream.CloseClientConnections()
		upstream.Close()
	})
	const upstreamModel = "committed-upstream"
	member := rescueSchedulerTierChannel(t, ctx, upstream.URL, "committed-member", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, member)

	const streamBody = `{"model":"tier-fixture-chat","stream":true,"messages":[{"role":"user","content":"hello"}]}`
	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, streamBody)
	if body := rec.Body.String(); !strings.Contains(body, "COMMITTED-NO-RESEND") {
		t.Fatalf("the delivered content must reach the caller, got %d %q", rec.Code, body)
	}
	time.Sleep(1200 * time.Millisecond)
	if got := hits.Load(); got != 1 {
		t.Fatalf("content was already delivered to the caller; the upstream must be dispatched exactly once, got %d", got)
	}
}

// postTierChatWithContext 走真实鉴权路由发一次 chat 请求，上下文可取消。
func postTierChatWithContext(router *gin.Engine, ctx context.Context, secret string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, tierChatPath, strings.NewReader(tierChatBody)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}
