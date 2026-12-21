package op

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestCreativeReclaimStateMatrix(t *testing.T) {
	setupModelAuditBudgetTest(t)
	now := time.Now().Truncate(time.Millisecond)
	deadline := now.Add(time.Minute)
	type state struct {
		id             int64
		retry          int
		status, source string
	}
	var states []state
	witness := map[string]int{}
	for _, mode := range []string{"open", "paused", "stopped"} {
		for retry := range 3 {
			for _, stage := range []string{"claimed", "dispatched"} {
				round := fmt.Sprintf("%s-%d-%s", mode, retry, stage)
				control := model.ModelAuditCreativeRound{RoundID: round, Mode: mode, Revision: 1}
				if err := db.GetDB().Create(&control).Error; err != nil {
					t.Fatal(err)
				}
				item := model.ModelAuditCreative{RoundID: round, Generation: 2, RetryCount: retry,
					Status: model.CreativeRunning, DispatchPhase: model.CreativeSafeString(stage), AttemptDeadline: &deadline}
				if err := db.GetDB().Create(&item).Error; err != nil {
					t.Fatal(err)
				}
				ready := []string{"pending", "retry_wait", "retry_wait"}[retry]
				next := state{id: item.ID, retry: retry, status: ready}
				switch {
				case stage == "dispatched":
					next.status = "failed"
				case mode == "stopped":
					next.status = "canceled"
				case mode == "paused":
					next.status, next.source = "paused", ready
				}
				states = append(states, next)
			}
		}
	}
	for _, want := range []int64{int64(len(states)), 0} {
		if n, e := ModelAuditCreativeReclaim(t.Context(), now); e != nil || n != want {
			t.Fatalf("reclaim=%d err=%v want=%d", n, e, want)
		}
		for _, s := range states {
			row := currentControlRow(t, s.id)
			if row.Status != s.status || string(row.PausedFrom) != s.source || row.Generation != 2 || row.RetryCount != s.retry ||
				row.AttemptDeadline == nil || !row.AttemptDeadline.Equal(deadline) || row.DispatchPhase != "" {
				t.Fatalf("id=%d want=%s/%s retry=%d got=%s/%s retry=%d", s.id, s.status, s.source, s.retry, row.Status, row.PausedFrom, row.RetryCount)
			}
			witness[s.status+"/"+s.source]++
		}
	}
	for _, want := range []string{"pending/", "retry_wait/", "paused/pending", "paused/retry_wait", "canceled/", "failed/"} {
		if witness[want] == 0 {
			t.Fatal("missing recovery witness", want)
		}
	}
	if n, _, e := ModelAuditBudgetStatusChecked(now); e != nil || n != 0 {
		t.Fatal("recovery changed ledger", n, e)
	}
}

// The automatic retry ceiling is per generation; the exact deadline is excluded.
func TestCreativeStateRetryBoundaryMatrix(t *testing.T) {
	setupModelAuditBudgetTest(t)
	now := time.Now().Truncate(time.Millisecond)
	deadline := now.Add(time.Minute)
	witness := map[string]int{}
	for limit := range 4 {
		for next := 1; next <= 3; next++ {
			for _, delta := range []time.Duration{-time.Millisecond, 0, time.Millisecond} {
				item := controlRow(t, "limits", model.CreativeRunning)
				if err := db.GetDB().Model(&item).Updates(map[string]any{
					"dispatch_phase": "dispatched", "retry_count": next - 1,
					"max_retries": limit, "attempt_deadline": deadline,
				}).Error; err != nil {
					t.Fatal(err)
				}
				at := deadline.Add(delta)
				if err := ModelAuditCreativeScheduleRetry(t.Context(), item.ID, 1, next, at, "fixture", "", CreativeOutcome{}, now); err != nil {
					t.Fatal(err)
				}
				row := currentControlRow(t, item.ID)
				want, count := "failed", next-1
				if delta < 0 && next <= limit && next < 3 {
					want, count = "retry_wait", next
				}
				if row.Status != want || row.RetryCount != count || row.Generation != 1 {
					t.Fatalf("limit=%d next=%d delta=%s got=%s/%d", limit, next, delta, row.Status, row.RetryCount)
				}
				witness[want]++
			}
		}
	}
	if witness["retry_wait"] != 5 || witness["failed"] != 31 {
		t.Fatal("missing boundary witnesses", witness)
	}
	if n, _, e := ModelAuditBudgetStatusChecked(now); e != nil || n != 0 {
		t.Fatal("scheduling (not dispatch) changed budget", n, e)
	}
}

func TestCreativeStateGenerationAndBudgetLedger(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	ch := ensureAuditChannel(t, "state fixture")
	setModelAuditBudgetLimit(t, 2)
	now := time.Now()
	target := CreativeTarget{ChannelID: ch.ID, Model: "fixture"}
	round, ids, e := ModelAuditCreativeEnqueue(ctx, CreativeKindPelican, "", []CreativeTarget{target, target}, now)
	if e != nil || len(ids) != 1 {
		t.Fatalf("enqueue %v: %v", ids, e)
	}
	id := ids[0]
	check := func(want int) {
		t.Helper()
		n, _, e := ModelAuditBudgetStatusChecked(now)
		if e != nil || n != want {
			t.Fatalf("budget=%d want=%d err=%v", n, want, e)
		}
	}
	claim := func(gen int) {
		t.Helper()
		r, e := ModelAuditCreativeClaimNext(ctx)
		if e != nil || r == nil || r.ID != id || r.Generation != gen {
			t.Fatalf("claim want generation=%d: %v %v", gen, r, e)
		}
	}
	dispatch := func(gen int, want bool) {
		t.Helper()
		sent, e := ModelAuditCreativeMarkDispatched(ctx, id, gen, now)
		if e != nil || sent != want {
			t.Fatalf("generation=%d dispatch=%t want=%t err=%v", gen, sent, want, e)
		}
	}
	check(1)
	claim(1)
	dispatch(1, true)
	dispatch(1, false)
	check(1)
	if e := ModelAuditCreativeScheduleRetry(ctx, id, 1, 1, now.Add(-time.Second), "fixture", "", CreativeOutcome{}, now); e != nil {
		t.Fatal(e)
	}
	claim(1)
	if n, e := ModelAuditCreativeReclaim(ctx, now); n != 1 || e != nil {
		t.Fatal(n, e)
	}
	for _, action := range []string{"pause", "resume"} {
		if _, e := ModelAuditCreativeControl(ctx, round, 0, action, CreativeGuard{}, now); e != nil {
			t.Fatal(e)
		}
		if e := ModelAuditCreativeDelete(ctx, id); !errors.Is(e, ErrCreativeRunning) {
			t.Fatalf("deleted %s generation: %v", action, e)
		}
		check(1)
	}
	claim(1)
	dispatch(1, true)
	dispatch(1, false)
	check(2)
	if n, e := ModelAuditCreativeReclaim(ctx, now); n != 1 || e != nil || currentControlRow(t, id).Status != model.CreativeFailed {
		t.Fatal("dispatched retry requeued", n, e)
	}
	gen := 1
	retry := func() error {
		_, e := ModelAuditCreativeControl(ctx, round, id, "retry", CreativeGuard{Generation: &gen}, now)
		return e
	}
	if e := retry(); !errors.Is(e, ErrCreativeBudget) {
		t.Fatal("over-budget generation allowed", e)
	}
	check(2)
	setModelAuditBudgetLimit(t, 3)
	if e := retry(); e != nil {
		t.Fatal(e)
	}
	if e := retry(); !errors.Is(e, ErrCreativeConflict) {
		t.Fatal("duplicate generation did not conflict", e)
	}
	claim(2)
	dispatch(1, false)
	dispatch(2, true)
	for _, g := range []int{1, 2, 2} {
		ok, err := ModelAuditCreativeFinishGen(ctx, id, g, CreativeOutcome{Status: model.CreativeDone}, now)
		if err != nil || ok != (g == 2 && gen == 1) {
			t.Fatalf("finish gen=%d accepted=%t error=%v", g, ok, err)
		}
		if ok {
			gen = 2
		}
	}
	check(3)
	if e := ModelAuditCreativeDelete(ctx, id); e != nil {
		t.Fatal("terminal not deletable", e)
	}
}
