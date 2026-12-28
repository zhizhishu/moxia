package op

import (
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func seedCreativeLaneRow(t *testing.T, row model.ModelAuditCreative) model.ModelAuditCreative {
	t.Helper()
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatalf("seed creative lane row: %v", err)
	}
	return row
}

// A pending row has no execution clock before claim, while an earlier auto-retry
// is already spending its bounded window. The pending row must wait for that
// retry's backoff instead of occupying the single lane and outliving the window.
func TestCreativeLaterPendingWaitsForEarlierRetryBackoff(t *testing.T) {
	setupModelAuditBudgetTest(t)
	ctx := t.Context()
	now := time.Now()
	retryAt := now.Add(5 * time.Second)
	deadline := now.Add(10 * time.Minute)
	retry := seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "lane-retry", Generation: 1, RetryCount: 1, MaxRetries: 2,
		Status: model.CreativeRetryWait, NextRetryAt: &retryAt, AttemptDeadline: &deadline,
	})
	later := seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "lane-retry", Generation: 1, Status: model.CreativePending, CreatedAt: now,
	})

	claimed, err := ModelAuditCreativeClaimNext(ctx)
	if err != nil || claimed != nil {
		t.Fatalf("claimed %+v err=%v while earlier retry is backing off; want nil", claimed, err)
	}

	items, err := ModelAuditCreativeList(ctx, "lane-retry")
	if err != nil || len(items) != 2 {
		t.Fatalf("list = %d rows, err=%v", len(items), err)
	}
	for _, item := range items {
		want := 0
		switch item.ID {
		case retry.ID:
			want = 1
		case later.ID:
			want = 2
		}
		if item.QueuePosition != want {
			t.Fatalf("row %d queue_position = %d, want %d", item.ID, item.QueuePosition, want)
		}
	}

	if err := db.GetDB().Model(&model.ModelAuditCreative{}).Where("id = ?", retry.ID).
		Update("next_retry_at", now.Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	claimed, err = ModelAuditCreativeClaimNext(ctx)
	if err != nil || claimed == nil || claimed.ID != retry.ID || claimed.Status != model.CreativeRunning {
		t.Fatalf("due retry claim = %+v err=%v, want retry %d running", claimed, err, retry.ID)
	}
	if ok, err := ModelAuditCreativeFinishGen(ctx, retry.ID, 1, CreativeOutcome{Status: model.CreativeFailed, Error: "fixture"}, now); err != nil || !ok {
		t.Fatalf("finish retry = %v err=%v", ok, err)
	}
	claimed, err = ModelAuditCreativeClaimNext(ctx)
	if err != nil || claimed == nil || claimed.ID != later.ID {
		t.Fatalf("pending claim after retry = %+v err=%v, want %d", claimed, err, later.ID)
	}
}

// FIFO still favors an older pending row over a newer retry, and a retry inside
// a paused round must not block another open round.
func TestCreativeOlderPendingAndOpenRoundKeepClaimPriority(t *testing.T) {
	setupModelAuditBudgetTest(t)
	ctx := t.Context()
	now := time.Now()
	future := now.Add(5 * time.Second)
	deadline := now.Add(10 * time.Minute)

	older := seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "open-a", Generation: 1, Status: model.CreativePending, CreatedAt: now,
	})
	newerRetry := seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "open-a", Generation: 1, RetryCount: 1, MaxRetries: 2,
		Status: model.CreativeRetryWait, NextRetryAt: &future, AttemptDeadline: &deadline,
	})
	claimed, err := ModelAuditCreativeClaimNext(ctx)
	if err != nil || claimed == nil || claimed.ID != older.ID {
		t.Fatalf("older pending claim = %+v err=%v, want %d (newer retry %d must not jump ahead)", claimed, err, older.ID, newerRetry.ID)
	}
	if ok, err := ModelAuditCreativeFinishGen(ctx, older.ID, 1, CreativeOutcome{Status: model.CreativeDone}, now); err != nil || !ok {
		t.Fatalf("finish older = %v err=%v", ok, err)
	}
	if claimed, err := ModelAuditCreativeClaimNext(ctx); err != nil || claimed != nil {
		t.Fatalf("newer retry claimed early: %+v err=%v", claimed, err)
	}
	if err := db.GetDB().Model(&model.ModelAuditCreative{}).Where("id = ?", newerRetry.ID).
		Updates(map[string]any{"status": model.CreativeFailed, "finished_at": now}).Error; err != nil {
		t.Fatal(err)
	}

	if err := db.GetDB().Create(&model.ModelAuditCreativeRound{RoundID: "paused-round", Mode: "paused", Revision: 1}).Error; err != nil {
		t.Fatal(err)
	}
	seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "paused-round", Generation: 1, RetryCount: 1, MaxRetries: 2,
		Status: model.CreativeRetryWait, NextRetryAt: &future, AttemptDeadline: &deadline,
	})
	other := seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "open-b", Generation: 1, Status: model.CreativePending, CreatedAt: now,
	})
	claimed, err = ModelAuditCreativeClaimNext(ctx)
	if err != nil || claimed == nil || claimed.ID != other.ID {
		t.Fatalf("open-round pending claim = %+v err=%v, want %d", claimed, err, other.ID)
	}
}

// A due retry blocked behind an earlier retry's backoff must not make the lane
// wake on its past timestamp; the wake instant is the blocking retry's future due.
func TestCreativeNextDueTimeSkipsBlockedPastRetry(t *testing.T) {
	setupModelAuditBudgetTest(t)
	ctx := t.Context()
	now := time.Now()
	blockerAt := now.Add(10 * time.Second)
	past := now.Add(-time.Second)
	deadline := now.Add(10 * time.Minute)

	blocker := seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "lane-due", Generation: 1, RetryCount: 1, MaxRetries: 2,
		Status: model.CreativeRetryWait, NextRetryAt: &blockerAt, AttemptDeadline: &deadline,
	})
	seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "lane-due", Generation: 1, RetryCount: 1, MaxRetries: 2,
		Status: model.CreativeRetryWait, NextRetryAt: &past, AttemptDeadline: &deadline,
	})
	seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "lane-due", Generation: 1, Status: model.CreativePending, CreatedAt: now,
	})

	if claimed, err := ModelAuditCreativeClaimNext(ctx); err != nil || claimed != nil {
		t.Fatalf("blocked claim = %+v err=%v, want nil", claimed, err)
	}
	due, err := ModelAuditCreativeNextDueTime(ctx)
	if err != nil || due == nil {
		t.Fatalf("next due = %v err=%v, want blocker's future time", due, err)
	}
	if due.Before(now) || due.Sub(blockerAt).Abs() > time.Second {
		t.Fatalf("next due = %s, want around blocker %s (must skip blocked past retry)", due, blockerAt)
	}
	if err := db.GetDB().Model(&model.ModelAuditCreative{}).Where("id = ?", blocker.ID).
		Update("next_retry_at", now.Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	claimed, err := ModelAuditCreativeClaimNext(ctx)
	if err != nil || claimed == nil || claimed.ID != blocker.ID {
		t.Fatalf("blocker claim = %+v err=%v, want %d", claimed, err, blocker.ID)
	}
}

// Expiring the generation deadline before a retry dispatch must not claim the
// whole generation never sent anything: RetryCount > 0 means an earlier attempt
// was already sent and may have been billed.
func TestCreativeDispatchDeadlineAfterSentAttemptKeepsPaidHistory(t *testing.T) {
	setupModelAuditBudgetTest(t)
	ctx := t.Context()
	now := time.Now()
	expired := now.Add(-time.Second)

	first := seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "deadline-first", Generation: 1, Status: model.CreativeRunning,
		DispatchPhase: "claimed", AttemptDeadline: &expired,
	})
	retry := seedCreativeLaneRow(t, model.ModelAuditCreative{
		RoundID: "deadline-retry", Generation: 1, RetryCount: 1, MaxRetries: 2,
		Status: model.CreativeRunning, DispatchPhase: "claimed", AttemptDeadline: &expired,
	})
	for _, tc := range []struct {
		id       int64
		wantNote string
	}{
		{first.ID, "未发出请求"},
		{retry.ID, "此前尝试已发出"},
	} {
		sent, err := ModelAuditCreativeMarkDispatched(ctx, tc.id, 1, now)
		if err != nil || sent {
			t.Fatalf("row %d dispatch = %v, %v; want false, nil", tc.id, sent, err)
		}
		row := currentControlRow(t, tc.id)
		if row.Status != model.CreativeTimeout || string(row.WaitReason) != "deadline_exceeded" ||
			row.FinishedAt == nil || !strings.Contains(row.Error, tc.wantNote) {
			t.Fatalf("row %d = %+v, want timeout with %q", tc.id, row, tc.wantNote)
		}
	}
}
