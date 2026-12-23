package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// The local fifth-round backoff is 8s, longer than the 4s left when deciding.
// A 5s Retry-After was received earlier: its absolute floor is not a fresh 5s wait.
func TestRescueFinalAttemptHonorsRecordedRetryAfter(t *testing.T) {
	withZeroRescueJitter(t)
	start := time.Unix(1_700_000_000, 0)
	deadline := start.Add(10 * time.Second)
	now := deadline.Add(-4 * time.Second)
	for _, tc := range []struct {
		name        string
		floorOffset time.Duration
		wantOffset  time.Duration
		stop        bool
	}{
		{name: "earlier floor keeps final lead", floorOffset: -300 * time.Millisecond, wantOffset: -200 * time.Millisecond},
		{name: "later floor wins inside window", floorOffset: -100 * time.Millisecond, wantOffset: -100 * time.Millisecond},
		{name: "floor exactly at deadline stops", stop: true},
		{name: "floor past deadline stops", floorOffset: time.Millisecond, stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheduler := newRescueScheduler(deadline)
			scheduler.begin(start)
			scheduler.setWindow(30*time.Second, true)
			scheduler.decisionSeq = 4
			const hint = 5 * time.Second
			notBefore := deadline.Add(tc.floorOffset)
			scheduler.noteUpstreamRetryAfter(hint, notBefore.Add(-hint))

			decision := scheduler.next(rescueScheduleInput{Now: now})
			if tc.stop {
				if decision.Dispatch || decision.Wait != 0 || decision.StopReason != rescueStopRetryAfterLate {
					t.Fatalf("not-before %v: got %+v, want an immediate stop at or beyond deadline %v", notBefore, decision, deadline)
				}
				return
			}
			want := deadline.Add(tc.wantOffset)
			if !decision.Dispatch || !now.Add(decision.Wait).Equal(want) {
				t.Fatalf("not-before %v: got %+v at %v, want dispatch at %v", notBefore, decision, now, want)
			}
		})
	}
}

func TestRescueExhaustionRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		name            string
		upstreamStatus  int
		upstreamHint    string
		passthrough     bool
		seedKeyCooldown bool
		wantStatus      int
		wantHint        string
		// wantMinHits 是本轮契约下至少真实发出的上游请求数：上游给的 Retry-After 落在
		// 救援窗口之外时（hint 90s / 窗口 2.2s）一律只发一次——重打只会再吃一次拒绝。
		wantMinHits int
	}{
		// 统一对外报错（默认档）：上游 429/5xx 全部投影成 503；Retry-After 提示照旧只在
		// 429/503 终态补，所以 passthrough 开/关都不再改变对调用方的状态码。
		{name: "503 stays 503", upstreamStatus: 503, passthrough: true, wantStatus: 503, wantHint: "1", wantMinHits: 2},
		{name: "503 unified", upstreamStatus: 503, wantStatus: 503, wantHint: "1", wantMinHits: 2},
		{name: "key cooldown capped", upstreamStatus: 503, passthrough: true, seedKeyCooldown: true, wantStatus: 503, wantHint: "60", wantMinHits: 2},
		{name: "provider hint wins unclamped", upstreamStatus: 503, upstreamHint: "90", passthrough: true, wantStatus: 503, wantHint: "90", wantMinHits: 1},
		{name: "429 projected to 503", upstreamStatus: 429, wantStatus: 503, wantHint: "1", wantMinHits: 2},
		{name: "unrelated 5xx projected to 503", upstreamStatus: 500, wantStatus: 503, wantHint: "1", wantMinHits: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			withAutoRescueCap(t, 2200*time.Millisecond)
			setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayInterventionEnabled, "true")
			setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "300")
			setRetryAfterTestSetting(t, dbmodel.SettingKeyUpstreamErrorStatusPass, strconv.FormatBool(tc.passthrough))

			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				if tc.upstreamHint != "" {
					w.Header().Set("Retry-After", tc.upstreamHint)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.upstreamStatus)
				_, _ = w.Write([]byte(`{"error":{"message":"fake upstream unavailable"}}`))
			}))
			t.Cleanup(upstream.Close)

			channel := newRetryAfterTestChannel(t, upstream.URL, !tc.seedKeyCooldown)
			if tc.seedKeyCooldown {
				for range 6 {
					balancer.RecordRuntimeFailure(channel.ID, channel.Keys[0].ID, "upstream-model", tc.upstreamStatus, time.Second, 0)
				}
			}
			rec, c := newChatGin()
			Handler(inbound.InboundTypeOpenAIChat, c)

			if got := hits.Load(); got < int32(tc.wantMinHits) {
				t.Errorf("got %d upstream attempts, want at least %d: the automatic rescue must retry the single key unless the upstream floor lands past the window", got, tc.wantMinHits)
			}
			if tc.wantMinHits == 1 && hits.Load() != 1 {
				t.Errorf("a Retry-After past the rescue window must not be re-dispatched, got %d attempts", hits.Load())
			}
			if got := rec.Result().Header.Get("Retry-After"); rec.Code != tc.wantStatus || got != tc.wantHint {
				t.Errorf("status=%d Retry-After=%q body=%s; want status=%d Retry-After=%q",
					rec.Code, got, rec.Body.String(), tc.wantStatus, tc.wantHint)
			}
		})
	}
}

func TestCircuitOpenFastFailsWithoutRescueLoop(t *testing.T) {
	setupRescueDeadlineDB(t)
	withAutoRescueCap(t, 2200*time.Millisecond)
	setRetryAfterTestSetting(t, dbmodel.SettingKeyRelayInterventionEnabled, "true")
	setRetryAfterTestSetting(t, dbmodel.SettingKeyCircuitBreakerThreshold, "1")

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)
	channel := newRetryAfterTestChannel(t, upstream.URL, false)
	balancer.RecordFailureWithStatusScoped(channel.ID, channel.Keys[0].ID, "upstream-model", "chat", "stream", http.StatusInternalServerError)
	if tripped, _ := balancer.IsTrippedScoped(channel.ID, channel.Keys[0].ID, "upstream-model", "chat", "stream"); !tripped {
		t.Fatal("test setup did not trip the exact relay breaker scope")
	}

	rec, c := newChatGin()
	started := time.Now()
	Handler(inbound.InboundTypeOpenAIChat, c)
	elapsed := time.Since(started)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("circuit-open rescue exhaustion must return 503, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Result().Header.Get("Retry-After") == "" {
		t.Fatalf("circuit-open rescue exhaustion must carry Retry-After, body=%s", rec.Body.String())
	}
	if elapsed < 1800*time.Millisecond {
		t.Fatalf("all candidates cooling must wait inside the rescue window instead of fast-failing: %s", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("rescue wait must still stop at the test rescue deadline: %s", elapsed)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("pre-tripped circuit-open route must not hit upstream, got %d", got)
	}
}

func TestRelayShapeRejectionLeavesChannelHealthUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name         string
		rejectBody   string
		inboundBody  string
		wantForwards int32
	}{
		{name: "empty inbound messages", inboundBody: `{"model":"request-model","messages":[]}`},
		{name: "upstream invalid request", rejectBody: `{"error":{"type":"invalid_request_error","message":"Invalid schema for text.format"}}`, wantForwards: 1},
		{name: "upstream context window", rejectBody: `{"error":{"code":"context_length_exceeded","message":"maximum context length exceeded"}}`, wantForwards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			setRetryAfterTestSetting(t, dbmodel.SettingKeyCircuitBreakerThreshold, "1")
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tc.rejectBody))
			}))
			t.Cleanup(upstream.Close)

			channel := newRetryAfterTestChannel(t, upstream.URL, false)
			rec, c := newChatGin()
			if tc.inboundBody != "" {
				c.Request = httptest.NewRequest(http.MethodPost, c.Request.URL.Path, strings.NewReader(tc.inboundBody))
				c.Request.Header.Set("Content-Type", "application/json")
			}
			Handler(inbound.InboundTypeOpenAIChat, c)

			if got := rec.Result().Header.Get("Retry-After"); rec.Code != http.StatusBadRequest || got != "" {
				t.Errorf("status=%d Retry-After=%q body=%s; want 400 without Retry-After", rec.Code, got, rec.Body.String())
			}
			if got := hits.Load(); got != tc.wantForwards {
				t.Errorf("got %d forwards, want %d", got, tc.wantForwards)
			}
			if got := balancer.SnapshotKeyRuntime(channel.ID, channel.Keys[0].ID, "upstream-model"); got.RequestFailed != 0 || got.CooldownRemainingMs != 0 {
				t.Errorf("shape rejection changed key health: %+v", got)
			}
			if got := balancer.ListChannelCircuits(channel.ID); len(got) != 0 {
				t.Errorf("shape rejection tripped a breaker: %+v", got)
			}
		})
	}
}

func newRetryAfterTestChannel(t *testing.T, upstreamURL string, disableBreaker bool) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:                  "retry-after-test-channel",
		Type:                  outbound.OutboundTypeOpenAIChat,
		Enabled:               true,
		DisableCircuitBreaker: disableBreaker,
		BaseUrls:              []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:                  []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "test-key"}},
		Model:                 "upstream-model",
		ModelMapping:          map[string]string{"request-model": "upstream-model"},
		Priority:              1,
	}
	if err := op.ChannelCreate(&channel, context.Background()); err != nil {
		t.Fatalf("create test channel: %v", err)
	}
	balancer.ResetChannel(channel.ID)
	t.Cleanup(func() { balancer.ResetChannel(channel.ID) })
	return channel
}

func setRetryAfterTestSetting(t *testing.T, key dbmodel.SettingKey, value string) {
	t.Helper()
	if err := op.SettingSetString(key, value); err != nil {
		t.Fatalf("set %s to %s: %v", key, value, err)
	}
}
