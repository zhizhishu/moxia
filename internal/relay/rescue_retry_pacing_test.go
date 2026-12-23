package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// newNoBreakerChannel registers a DisableCircuitBreaker channel — the kind that retries
// like a direct client and is paced by the unified rescue scheduler.
func newNoBreakerChannel(t *testing.T, upstream, name string, priority int, noBreaker bool) int {
	t.Helper()
	// Mirrors newPlainChannel (which the rescue-window tests use): the group's channel
	// model is the upstream name while the caller asks for "request-model", exactly like
	// newChatGin() does.
	channel := dbmodel.Channel{
		Name:                  name,
		Type:                  outbound.OutboundTypeOpenAIChat,
		Enabled:               true,
		DisableCircuitBreaker: noBreaker,
		BaseUrls:              []dbmodel.BaseUrl{{URL: upstream}},
		Keys:                  []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "the-key"}},
		Model:                 "upstream-model",
		ModelMapping:          map[string]string{"request-model": "upstream-model"},
		Priority:              priority,
	}
	if err := op.ChannelCreate(&channel, context.Background()); err != nil {
		t.Fatalf("create no-breaker channel: %v", err)
	}
	balancer.ResetChannel(channel.ID)
	return channel.ID
}

// TestRescuePacesWithGrowingBackoffAndStaysBounded: one channel that always fails fast is
// retried on the unified schedule (500ms, 1s, 2s, 4s ...), never back-to-back, and the whole
// rescue stays inside the request ceiling and ends with an explicit failure. The retired
// contract here was a fixed one-second round; the requirement is now an exponential local
// backoff capped at 8s, with one last chance just before the absolute deadline.
func TestRescuePacesWithGrowingBackoffAndStaysBounded(t *testing.T) {
	setupRescueDeadlineDB(t)
	const budget = 12 * time.Second
	withAutoRescueCap(t, budget)
	withRequestCeiling(t, budget)
	setIdleSetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "12")
	// The scheduler samples jitter after capturing decision.Now. Record that upper
	// bound on decision time without introducing jitter or modifying the scheduler.
	var decisions []time.Time
	previousJitter := rescueJitterSource
	rescueJitterSource = func() float64 {
		decisions = append(decisions, time.Now())
		return 0
	}
	t.Cleanup(func() { rescueJitterSource = previousJitter })
	if err := op.SettingSetString(dbmodel.SettingKeyRelayInterventionEnabled, "true"); err != nil {
		t.Fatalf("enable intervention: %v", err)
	}

	var mu sync.Mutex
	var hits []time.Time
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, time.Now())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream boom"}}`))
	}))
	t.Cleanup(func() {
		upstream.CloseClientConnections()
		upstream.Close()
	})
	newNoBreakerChannel(t, upstream.URL, "always-502", 1, true)

	type result struct {
		code int
		body string
	}
	resCh := make(chan result, 1)
	rec, c := newChatGin()
	var startedAt time.Time
	go func() {
		startedAt = time.Now()
		Handler(inbound.InboundTypeOpenAIChat, c)
		resCh <- result{code: rec.Code, body: rec.Body.String()}
	}()

	var res result
	select {
	case res = <-resCh:
	case <-time.After(30 * time.Second):
		t.Fatalf("the rescue loop never ended; the window/ceiling must stop it")
	}
	elapsed := time.Since(startedAt)

	mu.Lock()
	stamps := append([]time.Time(nil), hits...)
	mu.Unlock()

	if len(stamps) < 4 {
		t.Fatalf("expected the rescue to retry a few times before giving up, got %d upstream requests", len(stamps))
	}
	// With equal budgets the request ceiling starts before the first failure, so it
	// wins. Handler sets it after entry and before the upstream sees the first hit.
	// Check the INNER bounds: an observation passing here is in [D-300ms, D)
	// for the actual D, not just for a deadline guessed from the first hit.
	earliestD, latestD := startedAt.Add(budget), stamps[0].Add(budget)
	floor := 500 * time.Millisecond
	tightened := false
	for i := 1; i < len(stamps); i++ {
		previous, at := stamps[i-1], stamps[i]
		if !at.Before(earliestD) {
			t.Fatalf("dispatch %d at %v must precede the request deadline (bounds %v..%v)", i+1, at, earliestD, latestD)
		}
		if gap := at.Sub(previous); gap < floor {
			// This 502 fixture sets no Retry-After. Only the LAST local backoff
			// may be shortened, and only if it would reach D with >=500ms left.
			if i != len(stamps)-1 || previous.Add(floor).Before(latestD) || i > len(decisions) {
				t.Fatalf("dispatch %d came %s after the previous one; ordinary backoff floor is %s (series=%v)", i+1, gap, floor, stamps)
			}
			decision := decisions[i-1]
			if decision.Before(previous) || decision.After(at) || earliestD.Sub(decision) < 500*time.Millisecond {
				t.Fatalf("dispatch %d is not an eligible last retry: previous=%v decision=%v at=%v earliest D=%v", i+1, previous, decision, at, earliestD)
			}
			if at.Before(latestD.Add(-300 * time.Millisecond)) {
				t.Fatalf("last dispatch %v was too early for the D-200ms target (deadline bounds %v..%v)", at, earliestD, latestD)
			}
			tightened = true
		}
		floor = min(2*floor, 8*time.Second)
	}
	if !tightened {
		t.Fatalf("missing the final tightened retry in the 12s fast-failure window (series=%v)", stamps)
	}
	if elapsed > 20*time.Second {
		t.Fatalf("the request ceiling (12s) must bound the whole rescue, took %s", elapsed)
	}
	if res.code == http.StatusOK {
		t.Fatalf("a channel that always fails must not end as a success, got %d %q", res.code, res.body)
	}
	// The caller must be told something explicit rather than being left to time out.
	if !strings.Contains(res.body, "error") && !strings.Contains(res.body, "retry") {
		t.Fatalf("expected an explicit failure body, got %d %q", res.code, res.body)
	}
	t.Logf("rescue rounds (12s cap): %d dispatches", len(stamps))
}

// TestSingleTransientFailureStillRescuesToSuccess pins the capability that must NOT
// regress: one transient failure on the first channel still ends as a successful answer
// from another channel.
func TestSingleTransientFailureStillRescuesToSuccess(t *testing.T) {
	setupRescueDeadlineDB(t)
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "300")

	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	t.Cleanup(flaky.Close)
	// The failing channel is a no-breaker one, i.e. the eager path.
	newNoBreakerChannel(t, flaky.URL, "flaky-first", 1, true)

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(chatContentEvent("RESCUED-AFTER-ONE-FAILURE")))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(healthy.Close)
	newNoBreakerChannel(t, healthy.URL, "healthy-second", 2, false)

	rec, c := newChatGin()
	Handler(inbound.InboundTypeOpenAIChat, c)

	body := rec.Body.String()
	if !strings.Contains(body, "RESCUED-AFTER-ONE-FAILURE") {
		t.Fatalf("one transient failure must still be rescued to a real answer, got %q", body)
	}
}

// The two unit tests that pinned the retired fixed one-second round and the
// local-error-overrides-backoff helper (TestRescueRoundBackoffIsFixedOneSecond,
// TestRescueBackoffUsesEarliestRecoveryWait) moved to rescue_scheduler_test.go, where
// they assert the unified schedule instead: nominal 500ms doubling to an 8s cap, the
// upstream Retry-After floor taken as a max independent of the breaker tier, and zero
// dispatch once that floor lands past the window deadline.
