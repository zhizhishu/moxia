package relay

import (
	"errors"
	"testing"
	"time"
)

// TestRescueWindowDeadlineCapsAtAutoRescueCap proves the ONE automatic-recovery window is
// always capped at autoRescueCap and that the rescue budget may only tighten it — never
// extend it. The second bound is the request's ABSOLUTE total deadline (the third clock):
// D = min(start+budget, requestDeadline). The legacy 1800s operator hold timeout is not an
// input at all any more (it may neither extend nor shorten the shared window).
func TestRescueWindowDeadlineCapsAtAutoRescueCap(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	cases := []struct {
		name            string
		rescueBudget    time.Duration
		rescueBudgetOn  bool
		requestDeadline time.Time
		want            time.Duration
	}{
		{name: "plain channel: only the cap applies", want: autoRescueCap},
		{name: "budget above the cap is ignored", rescueBudgetOn: true, rescueBudget: 600 * time.Second, want: autoRescueCap},
		{name: "budget tightens", rescueBudgetOn: true, rescueBudget: 30 * time.Second, want: 30 * time.Second},
		{name: "zero budget does not tighten", rescueBudgetOn: true, rescueBudget: 0, want: autoRescueCap},
		{name: "inactive budget does not tighten", rescueBudgetOn: false, rescueBudget: 30 * time.Second, want: autoRescueCap},
		// The whole-request ceiling is the outermost bound: a hold may not outlive it.
		{name: "request deadline tightens the hold", requestDeadline: base.Add(45 * time.Second), want: 45 * time.Second},
		{name: "request deadline later than the window changes nothing", requestDeadline: base.Add(10 * time.Minute), want: autoRescueCap},
		{name: "expired request deadline collapses the hold", requestDeadline: base, want: 0},
		{name: "request deadline wins over a tighter budget", rescueBudgetOn: true, rescueBudget: 30 * time.Second, requestDeadline: base.Add(5 * time.Second), want: 5 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rescueWindowDeadline(base, tc.rescueBudget, tc.rescueBudgetOn, tc.requestDeadline)
			if want := base.Add(tc.want); !got.Equal(want) {
				t.Fatalf("deadline = %v, want %v", got, want)
			}
		})
	}
}

// TestRescueWindowDeadlineIsAbsoluteNotRemaining: the deadline must be the same absolute
// instant no matter how much of the request ceiling is already gone. The old shape added
// "how much is left right now" to the first-failure instant (S+min(cap, D-N)), which
// subtracted the elapsed time twice and closed the window early on a hold re-entry.
func TestRescueWindowDeadlineIsAbsoluteNotRemaining(t *testing.T) {
	base := time.Unix(1_700_000_000, 0)
	requestDeadline := base.Add(200 * time.Second)
	want := base.Add(200 * time.Second)
	for _, elapsed := range []time.Duration{0, 30 * time.Second, 120 * time.Second, 199 * time.Second} {
		// 重入发生在 base+elapsed；旧算法会用 requestDeadline-now 当窗口余量。
		got := rescueWindowDeadline(base, 0, false, requestDeadline)
		if !got.Equal(want) {
			t.Fatalf("re-entry at +%s: deadline = %v (base+%v), want the absolute %v", elapsed, got, got.Sub(base), want)
		}
	}
	// 反向对照：把「现在还剩多少」当成相对窗口喂进去，就得到旧的提前收窗值。
	now := base.Add(120 * time.Second)
	remaining := requestDeadline.Sub(now)
	if mixed := rescueWindowDeadline(base, remaining, true, time.Time{}); !mixed.Equal(base.Add(80 * time.Second)) {
		t.Fatalf("the mixed-clock shape is expected to close early (base+80s), got base+%v", mixed.Sub(base))
	}
}

func TestRescueDeadlineExpired(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	if rescueDeadlineExpired(time.Time{}, now) {
		t.Fatal("an unset recovery start must not read as expired")
	}
	if rescueDeadlineExpired(now.Add(-autoRescueCap+time.Second), now) {
		t.Fatal("a window with time left must not read as expired")
	}
	if !rescueDeadlineExpired(now.Add(-autoRescueCap), now) {
		t.Fatal("a window that has just elapsed must read as expired")
	}
	if !rescueDeadlineExpired(now.Add(-autoRescueCap-time.Minute), now) {
		t.Fatal("a long-elapsed window must read as expired")
	}
}

// TestMarkRecoveryStart pins the start at the first rescuable failure and never moves it.
func TestMarkRecoveryStart(t *testing.T) {
	if got := markRecoveryStart(time.Time{}, nil); !got.IsZero() {
		t.Fatal("a nil error must not start the recovery clock")
	}
	if got := markRecoveryStart(time.Time{}, newUpstreamError(400, []byte(`{"error":{"message":"bad"}}`))); !got.IsZero() {
		t.Fatal("a deterministic 400 must not start the recovery clock")
	}
	transient := errors.New("upstream hiccup")
	started := markRecoveryStart(time.Time{}, transient)
	if started.IsZero() {
		t.Fatal("a transient failure must start the recovery clock")
	}
	if got := markRecoveryStart(started, transient); !got.Equal(started) {
		t.Fatalf("an already-pinned start must not move: %v -> %v", started, got)
	}
	if got := markRecoveryStart(started, nil); !got.Equal(started) {
		t.Fatalf("an already-pinned start must not be cleared: %v -> %v", started, got)
	}
}
