package op

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestVacuumFailureSetsActualCooldown(t *testing.T) {
	ctx, _ := seedIncrementalVacuum(t, 2200)
	if err := SettingSetString(model.SettingKeyRelayLogReclaimEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		err   error
		short bool
	}{
		{"deadline", fmt.Errorf("probe: %w", context.DeadlineExceeded), true},
		{"cancel", fmt.Errorf("vacuum: %w", context.Canceled), true},
		{"sqlite_busy", errors.New("database is locked (5) (SQLITE_BUSY)"), true},
		{"sqlite_locked", errors.New("SQLITE_LOCKED"), true},
		{"another_vacuum", ErrDBCompactBusy, true},
		{"hard_error", errors.New("disk failure"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relayLogLastReclaimUnix.Store(0)
			calls := 0
			err := relayLogReclaimDeadSpace(ctx, func(context.Context, incrementalVacuumOptions) (string, incrementalVacuumResult, error) {
				calls++
				return "", incrementalVacuumResult{}, tc.err
			})
			if err != nil || calls != 1 || relayLogReclaimShortCooldown.Load() != tc.short {
				t.Fatalf("calls=%d short=%t err=%v", calls, relayLogReclaimShortCooldown.Load(), err)
			}
			now := time.Unix(relayLogLastReclaimUnix.Load(), 0)
			if due, _, _, _ := relayLogReclaimDue(ctx, now.Add(time.Minute)); due {
				t.Fatal("no cooldown")
			}
			if due, _, _, why := relayLogReclaimDue(ctx, now.Add(6*time.Minute)); due != tc.short {
				t.Fatalf("wrong cooldown after six minutes: %s", why)
			}
		})
	}
}

func TestIncrementalBacklogThresholdsDoNotAuthorizeFullVacuum(t *testing.T) {
	for _, tc := range []struct {
		free, total int64
		want        bool
	}{
		{1023, 1023, false}, {1024, 5120, true}, {1024, 5121, false},
		{65535, 1_000_000, false}, {65536, 1_000_000, true}, {65536, 0, false},
	} {
		if got := incrementalReclaimDue(tc.free, tc.total); got != tc.want {
			t.Errorf("%d/%d: got %v", tc.free, tc.total, got)
		}
	}
	if due, why := relayLogReclaimDecision(65536, 1_000_000, time.Time{}, time.Now()); due || !strings.Contains(why, "未达阈值") {
		t.Fatal("absolute backlog must not authorize a full vacuum")
	}
}

func TestReclaimReservesParentBudgetAndHonorsParentCancellation(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	child, finish := relayLogBeforeReclaimContext(parent)
	defer finish()
	p, _ := parent.Deadline()
	c, ok := child.Deadline()
	if !ok || p.Sub(c) != 45*time.Second {
		t.Fatalf("reserved=%s", p.Sub(c))
	}
	cancel()
	if !errors.Is(child.Err(), context.Canceled) {
		t.Fatal("pre-reclaim work escaped parent cancellation")
	}
}

func TestReclaimWarningsCoalesceOnlyEligibleAttempts(t *testing.T) {
	var w reclaimWarnWindow
	w.observe("incremental", 0, 1500, 1500, 8192, 8192, "busy", time.Minute)
	if w.attempts != 1 || !w.last.IsZero() {
		t.Fatal("single busy attempt should stay quiet")
	}
	w.observe("incremental", 0, 1500, 1500, 8192, 8192, "deadline", time.Minute)
	if w.last.IsZero() || w.attempts != 0 {
		t.Fatal("repeated eligible stalls must report")
	}
	w.observe("incremental", 7, 1500, 1493, 8192, 8192, "budget", time.Minute)
	if w.pages != 7 || w.attempts != 1 {
		t.Fatal("subsequent progress lost instead of being aggregated")
	}
	w.last = w.last.Add(-16 * time.Minute)
	w.flush()
	if w.pages != 0 || w.attempts != 0 {
		t.Fatal("final eligible progress must flush even if future polls are idle")
	}
}
