package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/relay/retryafter"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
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

// An explicitly held plan has no candidates outside itself, so the only thing an automatic
// rescue round may do is wait for a member to come back. The wait must be the EARLIEST
// member recovery the plan already recorded (upstream Retry-After / transient soft
// cooldown), never the old fixed one-second round.
func TestPlanRescuePacingWaitsForEarliestPlanMemberRecovery(t *testing.T) {
	setupRescueDeadlineDB(t)
	ctx := context.Background()
	const requestModel, upstreamModel = "plan-pace-request", "plan-pace-upstream"
	slow := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:1", "plan-pace-slow", requestModel, upstreamModel)
	fast := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:2", "plan-pace-fast", requestModel, upstreamModel)
	group := planRescueGroup(requestModel, upstreamModel, slow, fast)
	attempts := planRescueAttempts(slow, fast)

	// slow: 900ms of upstream-requested cooldown; fast: 150ms. The round must take the
	// earliest one, otherwise it would hit the still-cooling member for nothing.
	balancer.RecordRuntimeFailure(slow.ID, slow.Keys[0].ID, upstreamModel, http.StatusInternalServerError, 0, 900*time.Millisecond)
	balancer.RecordRuntimeFailure(fast.ID, fast.Keys[0].ID, upstreamModel, http.StatusInternalServerError, 0, 150*time.Millisecond)

	pacing := planRescueNext(ctx, group, "chat", nil, attempts)
	if !pacing.retry {
		t.Fatal("a plan whose members are only cooling down must still be retried once they recover")
	}
	if pacing.wait <= 0 {
		t.Fatalf("rescue round must wait for the earliest member recovery, got %v", pacing.wait)
	}
	if pacing.wait > 150*time.Millisecond {
		t.Fatalf("rescue round must wait only for the EARLIEST member recovery (~150ms), got %v", pacing.wait)
	}
	if pacing.wait < 50*time.Millisecond {
		t.Fatalf("rescue round fired well before the recovery time (~150ms), got %v", pacing.wait)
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

// Once every member of the plan has been tried and none of them is cooling, there is
// nothing left to try and nothing left to wait for: retrying the same batch on a fixed
// round is exactly the tight loop that dragged one in-plan failure out past 250s. The
// rescue must end (with the real upstream failure) instead.
func TestPlanRescuePacingStopsWhenNothingIsLeftToWaitFor(t *testing.T) {
	setupRescueDeadlineDB(t)
	ctx := context.Background()
	const requestModel, upstreamModel = "plan-stop-request", "plan-stop-upstream"
	first := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:4", "plan-stop-first", requestModel, upstreamModel)
	second := planRescueFixtureChannel(t, ctx, "http://127.0.0.1:5", "plan-stop-second", requestModel, upstreamModel)
	group := planRescueGroup(requestModel, upstreamModel, first, second)

	pacing := planRescueNext(ctx, group, "chat", nil, planRescueAttempts(first, second))
	if pacing.retry {
		t.Fatalf("no untried, cooling-free member is left; the round must not re-dispatch the same batch (wait %v)", pacing.wait)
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
	if !pacing.retry || pacing.wait != 0 {
		t.Fatalf("an untried, routable plan member must be dispatched immediately, got (wait=%v, retry=%v)", pacing.wait, pacing.retry)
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
