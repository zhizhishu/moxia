package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/relay/retryafter"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// planRescueFixtureChannel registers an ordinary (breaker-enabled) channel that serves the
// tier fixture model. A breaker-enabled channel is what records the cooldown state the
// in-plan pacing has to honour; a DisableCircuitBreaker channel never records any.
func planRescueFixtureChannel(t *testing.T, ctx context.Context, upstreamURL, name, requestModel, upstreamModel string) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:         name,
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		Model:        upstreamModel,
		ModelMapping: map[string]string{requestModel: upstreamModel},
		Priority:     1,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "plan-rescue-key"}},
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	balancer.ResetChannel(channel.ID)
	return channel
}

// planRescueGroup builds the candidate group an explicit-plan request would be pinned to.
func planRescueGroup(requestModel, upstreamModel string, channels ...dbmodel.Channel) dbmodel.Group {
	items := make([]dbmodel.GroupItem, 0, len(channels))
	for _, channel := range channels {
		items = append(items, dbmodel.GroupItem{ChannelID: channel.ID, ModelName: upstreamModel, Priority: 1, Weight: 1})
	}
	return dbmodel.Group{Name: requestModel, Mode: dbmodel.GroupModeSpread, PlanRoute: true, Items: items}
}

func planRescueAttempts(channels ...dbmodel.Channel) []dbmodel.ChannelAttempt {
	attempts := make([]dbmodel.ChannelAttempt, 0, len(channels))
	for _, channel := range channels {
		attempts = append(attempts, dbmodel.ChannelAttempt{ChannelID: channel.ID, ChannelName: channel.Name, Status: dbmodel.AttemptFailed})
	}
	return attempts
}

// A real stop from another key/request is channel-wide, even on the only plan member.
func TestMX18GentleLastMemberPreservesProviderStop(t *testing.T) {
	const busy = `{"error":{"type":"server_error","message":"backend is temporarily busy"}}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		wait   time.Duration
	}{
		{"provider floor", 429, busy, 90 * time.Second},
		{"credential denied", 401, `{"error":{"code":"invalid_api_key"}}`, 0},
		{"policy denied", 403, `{"error":{"code":"content_policy_violation"}}`, 0},
		{"quota exhausted", 429, `{"error":{"code":"insufficient_quota"}}`, 0},
		{"risk mixed with busy", 429, `{"error":{"type":"server_error","message":"blocked upstream busy"}}`, 0},
		{"ambiguous 429", 429, `{"error":{"type":"server_error","message":"temporarily busy; wait 120 seconds"}}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, key, _, _ := tierRelayFixture(t)
			enableAutomaticRescue(t)
			withAutoRescueCap(t, time.Second)
			const name = "gentle-protected-upstream"
			upstream, dispatches := rescueSchedulerUpstream(t, 0, 0, "", tierRequestModel)
			member := rescueSchedulerTierChannel(t, ctx, upstream.URL, "gentle-protected", tierRequestModel, name, dbmodel.CircuitModeGentle)
			withAccessRouteToChannels(t, ctx, tierRequestModel, name, member)
			// Evidence from other keys leaves this route's actual key healthy.
			stop := newUpstreamError(tc.status, []byte(tc.body))
			stop.retryAfter, stop.hasRetryAfter = tc.wait, tc.wait > 0
			recordProtection(&member, member.Keys[0].ID+1, 11, "first", name, "chat", "", tc.status, stop, 0)
			// An in-flight request returning ordinary capacity must not erase the stop.
			recordProtection(&member, member.Keys[0].ID+2, 12, "second", name, "chat", "", 429, newUpstreamError(429, []byte(busy)), 0)
			group := planRescueGroup(tierRequestModel, name, member)
			if p := planRescueNext(ctx, group, "chat", nil, planRescueAttempts(member)); p.immediate || p.wait < 50*time.Second {
				t.Fatalf("explicit stop lost in member recovery: %+v", p)
			}
			rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
			if got := len(dispatches()); rec.Code == http.StatusOK || got != 0 {
				t.Fatalf("protected last candidate: http=%d dispatches=%d, want failure with zero dispatch", rec.Code, got)
			}
		})
	}
}

// An explicitly held plan has no candidates outside itself, so an automatic rescue round can
// only wait for a member to come back. The plan reports the EARLIEST recorded member recovery
// (upstream Retry-After / transient soft cooldown); the unified scheduler then takes the max
// of that local recovery and its own nominal backoff, so a 150ms recovery never shortens the
// first round below 500ms and a cooldown longer than the backoff is still honoured.
func TestPlanRescuePacingReportsEarliestMemberRecovery(t *testing.T) {
	setupRescueDeadlineDB(t)
	withZeroRescueJitter(t)
	ctx := context.Background()
	const requestModel, upstreamModel = "plan-pace-request", "plan-pace-upstream"
	slow := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:1", "plan-pace-slow", requestModel, upstreamModel)
	fast := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:2", "plan-pace-fast", requestModel, upstreamModel)
	group := planRescueGroup(requestModel, upstreamModel, slow, fast)
	attempts := planRescueAttempts(slow, fast)

	// slow: 1500ms of upstream-requested cooldown; fast: 400ms. The plan must report the
	// earliest one, otherwise the round would hit the still-cooling member for nothing.
	balancer.RecordRuntimeFailure(slow.ID, slow.Keys[0].ID, upstreamModel, http.StatusInternalServerError, 0, 1500*time.Millisecond)
	balancer.RecordRuntimeFailure(fast.ID, fast.Keys[0].ID, upstreamModel, http.StatusInternalServerError, 0, 400*time.Millisecond)

	pacing := planRescueNext(ctx, group, "chat", nil, attempts)
	if !pacing.retry {
		t.Fatal("a plan whose members are only cooling down must still be retried once they recover")
	}
	if pacing.immediate {
		t.Fatal("a cooling member must not be handed over immediately")
	}
	if pacing.wait <= 0 {
		t.Fatalf("the plan must report the earliest member recovery, got %v", pacing.wait)
	}
	if pacing.wait > 400*time.Millisecond {
		t.Fatalf("the plan must report only the EARLIEST member recovery (~400ms), got %v", pacing.wait)
	}
	if pacing.wait < 100*time.Millisecond {
		t.Fatalf("the plan reported a recovery well before the recorded cooldown (~400ms), got %v", pacing.wait)
	}

	// 合并后的真实等待由调度器算：本轮名义下限 500ms > 400ms 恢复，所以只能等 500ms。
	now := time.Now()
	scheduler := newRescueScheduler(time.Time{})
	scheduler.begin(now)
	decision := scheduler.next(rescueScheduleInput{Now: now, LocalRecovery: pacing.wait})
	if !decision.Dispatch || decision.Wait != rescueBaseWait {
		t.Fatalf("scheduler decision = %+v, want dispatch after the nominal %v", decision, rescueBaseWait)
	}
}

// The upstream's own recovery hint keeps its historical 1-hour ceiling (rescue rule 3):
// a longer cooldown may not park an in-plan request beyond it.
func TestPlanRescuePacingCapsRecoveryHintAtOneHour(t *testing.T) {
	setupRescueDeadlineDB(t)
	ctx := context.Background()
	const requestModel, upstreamModel = "plan-cap-request", "plan-cap-upstream"
	member := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:3", "plan-cap-member", requestModel, upstreamModel)
	group := planRescueGroup(requestModel, upstreamModel, member)

	// A 429 keeps the upstream's own value (it is not capped like the transient 5xx family).
	balancer.RecordRuntimeFailure(member.ID, member.Keys[0].ID, upstreamModel, http.StatusTooManyRequests, 0, 6*time.Hour)

	pacing := planRescueNext(ctx, group, "chat", nil, planRescueAttempts(member))
	if !pacing.retry {
		t.Fatal("a cooling plan member must still be retried after its cooldown")
	}
	if pacing.wait != retryafter.MaxWait {
		t.Fatalf("recovery wait = %v, want the 1h ceiling %v", pacing.wait, retryafter.MaxWait)
	}
}

// Once every member of the plan has been tried and none of them is cooling, the same members
// may be retried (a single-member plan must keep retrying its one target) — but only through
// the scheduler's nominal backoff. The tight loop 9fe8799a fixed was "re-select and fire every
// second without waiting"; the wait itself is now owned by the scheduler, so this function
// must report "retryable, no local wait, not immediate".
func TestPlanRescuePacingReusesTriedMembersOnTheSchedulerBackoff(t *testing.T) {
	setupRescueDeadlineDB(t)
	withZeroRescueJitter(t)
	ctx := context.Background()
	const requestModel, upstreamModel = "plan-reuse-request", "plan-reuse-upstream"
	first := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:4", "plan-reuse-first", requestModel, upstreamModel)
	second := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:5", "plan-reuse-second", requestModel, upstreamModel)
	group := planRescueGroup(requestModel, upstreamModel, first, second)

	pacing := planRescueNext(ctx, group, "chat", nil, planRescueAttempts(first, second))
	if !pacing.retry {
		t.Fatal("a tried, cooling-free plan must stay retryable (a single-member plan has to retry its one target)")
	}
	if pacing.immediate {
		t.Fatal("reusing an already-tried member must not bypass the scheduler backoff")
	}
	if pacing.wait != 0 {
		t.Fatalf("the plan itself must not invent a wait for cooling-free members, got %v", pacing.wait)
	}

	now := time.Now()
	scheduler := newRescueScheduler(time.Time{})
	scheduler.begin(now)
	decision := scheduler.next(rescueScheduleInput{Now: now, LocalRecovery: pacing.wait})
	if !decision.Dispatch || decision.Wait != rescueBaseWait {
		t.Fatalf("scheduler decision = %+v, want dispatch after the nominal %v", decision, rescueBaseWait)
	}
	// 第二轮翻倍：同一批成员绝不会按秒重打。（退避挡位跟决策序号，不跟真实派发轮——
	// 后者只在真的发出上游请求时才 +1，见 A13/C13。）
	if got := scheduler.nominalWait(scheduler.decisionSeq + 1); got != 2*rescueBaseWait {
		t.Fatalf("round %d nominal wait = %v, want %v", scheduler.decisionSeq+1, got, 2*rescueBaseWait)
	}
}

// A member the plan has not tried yet and that is routable right now is the one thing an
// in-plan rescue may dispatch without waiting (the in-plan hand-over).
func TestPlanRescuePacingDispatchesUntriedRoutableMemberImmediately(t *testing.T) {
	setupRescueDeadlineDB(t)
	ctx := context.Background()
	const requestModel, upstreamModel = "plan-handover-request", "plan-handover-upstream"
	tried := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:6", "plan-handover-tried", requestModel, upstreamModel)
	fresh := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:7", "plan-handover-fresh", requestModel, upstreamModel)
	group := planRescueGroup(requestModel, upstreamModel, tried, fresh)

	pacing := planRescueNext(ctx, group, "chat", nil, planRescueAttempts(tried))
	if !pacing.retry || !pacing.immediate || pacing.wait != 0 {
		t.Fatalf("an untried, routable plan member must be dispatched immediately, got (wait=%v, retry=%v, immediate=%v)", pacing.wait, pacing.retry, pacing.immediate)
	}
}

// End to end: two in-plan members both fail transiently with an upstream recovery hint.
// Within the rescue window the relay retries them at that pace (not once per fixed second),
// the number of attempts stays bounded, and the request ends at the window instead of
// spinning until the caller gives up.
func TestPlanRescueRetriesWithinWindowWithoutHammering(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	// The in-plan pacing is exercised on ordinary (breaker-enabled) channels, which need the
	// automatic rescue path switched on.
	enableAutomaticRescue(t)
	withAutoRescueCap(t, 900*time.Millisecond)

	const upstreamModel = "tier-plan-rescue-upstream"
	const recoveryHint = "120ms"
	memberCalls := make([]*atomic.Int32, 0, 2)
	members := make([]dbmodel.Channel, 0, 2)
	for _, name := range []string{"tier-plan-rescue-a", "tier-plan-rescue-b"} {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("x-ratelimit-reset-requests", recoveryHint)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"fixture member overloaded","type":"server_error"}}`))
		}))
		t.Cleanup(upstream.Close)
		member := planRescueFixtureChannel(t, ctx, upstream.URL, name, tierRequestModel, upstreamModel)
		members = append(members, member)
		memberCalls = append(memberCalls, &calls)
	}
	_, foreignCalls := tierFakeChatChannel(t, ctx, "tier-plan-rescue-foreign", http.StatusOK)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, members...)

	router := tierChatRouter()
	type relayed struct {
		code    int
		elapsed time.Duration
	}
	results := make(chan relayed, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, tierChatPath, strings.NewReader(tierChatBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		rec := httptest.NewRecorder()
		startedAt := time.Now()
		router.ServeHTTP(rec, req)
		results <- relayed{code: rec.Code, elapsed: time.Since(startedAt)}
	}()

	var res relayed
	select {
	case res = <-results:
	case <-time.After(autoRescueCap + 8*time.Second):
		t.Fatalf("in-plan rescue did not return within the rescue window (%v); it is hanging again", autoRescueCap)
	}

	total := int32(0)
	for _, calls := range memberCalls {
		if calls.Load() < 2 {
			t.Errorf("in-plan member was never retried inside the window (%d calls, HTTP %d)", calls.Load(), res.code)
		}
		total += calls.Load()
	}
	if foreignCalls.Load() != 0 {
		t.Errorf("in-plan rescue reached a channel outside the plan: %d foreign calls", foreignCalls.Load())
	}
	if total > 24 {
		t.Errorf("in-plan rescue fired %d upstream attempts in %v; the round must follow the recovery hint, not hammer", total, autoRescueCap)
	}
	if res.code < 400 {
		t.Errorf("every in-plan member failed; the caller must see a failure, got HTTP %d", res.code)
	}
	if res.elapsed > autoRescueCap+4*time.Second {
		t.Fatalf("in-plan rescue ran %v; it must stop at the rescue window (%v)", res.elapsed, autoRescueCap)
	}
}

// withAccessRouteToChannels points the plan's route rule for one model at several explicit
// members (the in-plan candidate pool is exactly the plan's route targets).
func withAccessRouteToChannels(t *testing.T, ctx context.Context, requestModel, upstreamModel string, channels ...dbmodel.Channel) {
	t.Helper()
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list access plans: %v", err)
	}
	var vip dbmodel.AccessPlan
	for _, plan := range plans {
		if plan.Slug == "vip" {
			vip = plan
			break
		}
	}
	if vip.ID == 0 {
		t.Fatalf("vip plan not found")
	}
	rule := dbmodel.AccessRouteRule{
		RouteProfileID: vip.RouteProfileID,
		RequestModel:   requestModel,
		FallbackMode:   dbmodel.AccessRouteFallbackReturnGroup,
	}
	if err := op.AccessRouteRuleCreate(&rule, ctx); err != nil {
		t.Fatalf("create route rule: %v", err)
	}
	for _, channel := range channels {
		if err := op.AccessRouteTargetCreate(&dbmodel.AccessRouteTarget{
			RouteRuleID:   rule.ID,
			ChannelID:     channel.ID,
			UpstreamModel: upstreamModel,
			Priority:      1,
			Weight:        1,
			Enabled:       true,
		}, ctx); err != nil {
			t.Fatalf("create route target for channel %d: %v", channel.ID, err)
		}
	}
}
