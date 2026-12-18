package op

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func controlRow(t *testing.T, round, status string) model.ModelAuditCreative {
	t.Helper()
	v := model.ModelAuditCreative{RoundID: round, Status: status}
	if e := db.GetDB().Create(&v).Error; e != nil {
		t.Fatal(e)
	}
	return v
}
func currentControlRow(t *testing.T, id int64) model.ModelAuditCreative {
	t.Helper()
	var v model.ModelAuditCreative
	if e := db.GetDB().First(&v, id).Error; e != nil {
		t.Fatal(e)
	}
	return v
}
func TestCreativeFencesPauseDispatchRetryAndGeneration(t *testing.T) {
	setupModelAuditBudgetTest(t)
	ctx := context.Background()
	now := time.Now()
	item := controlRow(t, "r", model.CreativePending)
	run := func(action string, id int64, g CreativeGuard) (CreativeControlResult, error) {
		return ModelAuditCreativeControl(ctx, "r", id, action, g, now)
	}
	claim := func() *model.ModelAuditCreative {
		t.Helper()
		c, e := ModelAuditCreativeClaimNext(ctx)
		if e != nil || c == nil {
			t.Fatalf("claim %v: %v", c, e)
		}
		return c
	}
	dispatch := func(want bool) {
		t.Helper()
		ok, e := ModelAuditCreativeMarkDispatched(ctx, item.ID, 1, now)
		if e != nil || ok != want {
			t.Fatalf("dispatch %v (want %v): %v", ok, want, e)
		}
	}
	c := claim()
	if c.AttemptDeadline == nil || c.DispatchPhase != "claimed" {
		t.Fatalf("claim metadata %+v", c)
	}
	deadline := *c.AttemptDeadline
	out, e := run("pause", 0, CreativeGuard{})
	if e != nil || out.SettlingRunning != 0 {
		t.Fatal(out, e)
	}
	dispatch(false)
	if c, e := ModelAuditCreativeClaimNext(ctx); e != nil || c != nil {
		t.Fatalf("claimed paused: %v %v", c, e)
	}
	if _, e := run("resume", 0, CreativeGuard{}); e != nil {
		t.Fatal(e)
	}
	c = claim()
	if c.AttemptDeadline == nil || !c.AttemptDeadline.Equal(deadline) {
		t.Fatal("resume reset deadline")
	}
	dispatch(true)
	dispatch(false)
	out, e = run("pause", 0, CreativeGuard{})
	if e != nil || out.SettlingRunning != 1 {
		t.Fatal(out, e)
	}
	next := now.Add(time.Second)
	e = ModelAuditCreativeScheduleRetry(ctx, item.ID, 1, 1, next, "rate_limited", "429", CreativeOutcome{Raw: "evidence"}, now)
	if e != nil {
		t.Fatal(e)
	}
	row := currentControlRow(t, item.ID)
	if row.Status != model.CreativePaused || row.PausedFrom != model.CreativeRetryWait || row.NextRetryAt == nil || !row.NextRetryAt.Equal(next) {
		t.Fatal(row)
	}
	if _, e := run("resume", 0, CreativeGuard{}); e != nil {
		t.Fatal(e)
	}
	row = currentControlRow(t, item.ID)
	if row.Status != model.CreativeRetryWait || row.RetryCount != 1 {
		t.Fatal(row)
	}
	if e := db.GetDB().Model(&row).Update("next_retry_at", now.Add(-time.Second)).Error; e != nil {
		t.Fatal(e)
	}
	used, _ := ModelAuditBudgetStatus(now)
	claim()
	dispatch(true)
	dispatch(false)
	if n, _ := ModelAuditBudgetStatus(now); n != used+1 {
		t.Fatalf("retry charged %d instead of 1", n-used)
	}
	if _, e := run("cancel", item.ID, CreativeGuard{}); e != nil {
		t.Fatal(e)
	}
	if ok, e := ModelAuditCreativeFinishGen(ctx, item.ID, 1, CreativeOutcome{Status: model.CreativeTimeout}, now); e != nil || !ok {
		t.Fatal(ok, e)
	}
	if got := currentControlRow(t, item.ID); got.Status != model.CreativeCanceled {
		t.Fatal(got)
	}
	gen := 1
	if _, e := run("retry", item.ID, CreativeGuard{Generation: &gen}); e != nil {
		t.Fatal(e)
	}
	if _, e := run("retry", item.ID, CreativeGuard{Generation: &gen}); !errors.Is(e, ErrCreativeConflict) {
		t.Fatal(e)
	}
	claim()
	if ok, e := ModelAuditCreativeFinishGen(ctx, item.ID, 1, CreativeOutcome{Status: model.CreativeDone}, now); ok || e != nil {
		t.Fatal("stale generation settled", e)
	}
	if ok, e := ModelAuditCreativeFinishGen(ctx, item.ID, 2, CreativeOutcome{Status: model.CreativeDone, Content: "svg", Raw: "heavy"}, now); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := ModelAuditCreativeSetPNG(ctx, item.ID, creativePNGHeader, 1); ok || e != nil {
		t.Fatal("stale screenshot", e)
	}
	p, e := ModelAuditCreativeProgress(ctx, "r")
	if e != nil {
		t.Fatal(e)
	}
	b, e := json.Marshal(p.Items[0])
	if e != nil {
		t.Fatal(e)
	}
	var obj map[string]any
	if e = json.Unmarshal(b, &obj); e != nil {
		t.Fatal(e)
	}
	for _, key := range []string{"content", "raw", "png_data"} {
		if _, ok := obj[key]; ok {
			t.Fatal(key, "leaked")
		}
	}
	if obj["generation"] != float64(2) {
		t.Fatal(obj)
	}
}
func TestCreativeRetryFailedAtomicQuotaAndCleaners(t *testing.T) {
	setupModelAuditBudgetTest(t)
	ctx := context.Background()
	now := time.Now()
	setModelAuditBudgetLimit(t, 1)
	a := controlRow(t, "r", "failed")
	b := controlRow(t, "r", "invalid")
	c := controlRow(t, "r", "canceled")
	d := controlRow(t, "r", "done")
	if _, e := ModelAuditCreativeControl(ctx, "r", 0, "retry-failed", CreativeGuard{}, now); !errors.Is(e, ErrCreativeBudget) {
		t.Fatal(e)
	}
	if used, _ := ModelAuditBudgetStatus(now); used != 0 {
		t.Fatal(used)
	}
	for _, row := range []model.ModelAuditCreative{a, b, c, d} {
		if got := currentControlRow(t, row.ID); got.Status != row.Status || got.Generation != 1 {
			t.Fatal(got)
		}
	}
	setModelAuditBudgetLimit(t, 2)
	if res, e := ModelAuditCreativeControl(ctx, "r", 0, "retry-failed", CreativeGuard{}, now); e != nil || res.Changed != 2 {
		t.Fatal(res, e)
	}
	for _, row := range []model.ModelAuditCreative{a, b} {
		if got := currentControlRow(t, row.ID); got.Status != model.CreativePending || got.Generation != 2 {
			t.Fatal(got)
		}
	}
	for _, row := range []model.ModelAuditCreative{c, d} {
		if got := currentControlRow(t, row.ID); got.Status != row.Status || got.Generation != 1 {
			t.Fatal(got)
		}
	}
	for _, status := range []string{"pending", "paused", "retry_wait", "running", "unknown"} {
		row := controlRow(t, "protect", status)
		if e := ModelAuditCreativeDelete(ctx, row.ID); !errors.Is(e, ErrCreativeRunning) {
			t.Fatalf("delete %s %v", status, e)
		}
		if _, e := ModelAuditCreativeClearUnpinned(ctx); e != nil {
			t.Fatal(e)
		}
		if _, e := ModelAuditCreativePurge(ctx, now.Add(30*24*time.Hour)); e != nil {
			t.Fatal(e)
		}
		if got := currentControlRow(t, row.ID); got.Status != status {
			t.Fatal(got)
		}
	}
}

func TestCreativeSlotDeferralAndRestart(t *testing.T) {
	setupModelAuditBudgetTest(t)
	ctx := context.Background()
	now := time.Now()
	a := controlRow(t, "a", "pending")
	b := controlRow(t, "b", "pending")
	run, e := ModelAuditCreativeClaimNext(ctx)
	if e != nil || run == nil || run.ID != a.ID {
		t.Fatal(run, e)
	}
	due := now.Add(time.Minute)
	if e = ModelAuditCreativeDeferSlot(ctx, a.ID, 1, due); e != nil {
		t.Fatal(e)
	}
	run, e = ModelAuditCreativeClaimNext(ctx)
	if e != nil || run == nil || run.ID != b.ID {
		t.Fatal(run, e)
	}
	if n, e := ModelAuditCreativeNextDueTime(ctx); e != nil || n == nil || !n.Equal(due) {
		t.Fatal(n, e)
	}
	c := controlRow(t, "c", "running")
	d := controlRow(t, "d", "running")
	if e = db.GetDB().Model(&d).Update("dispatch_phase", "dispatched").Error; e != nil {
		t.Fatal(e)
	}
	if n, e := ModelAuditCreativeReclaim(ctx, now); e != nil || n != 3 {
		t.Fatal(n, e)
	}
	if currentControlRow(t, b.ID).Status != "pending" || currentControlRow(t, c.ID).Status != "failed" || currentControlRow(t, d.ID).Status != "failed" {
		t.Fatal("wrong restart state")
	}
	if used, _ := ModelAuditBudgetStatus(now); used != 0 {
		t.Fatal(used)
	}
}
