package op

import (
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestHlwyStateLifecycleProtectedCheckpoint(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	b := hlwyOpImportBaseline(t, ctx, "state-ledger", hlwyOpNumbers(100, 41))
	res, job := hlwyQueuePending(t, hlwyOpOptionsFor(t, b.ID, b))
	busy := func() {
		t.Helper()
		if err := ModelAuditJobDelete(ctx, job.ID); !errors.Is(err, ErrAuditJobBusy) {
			t.Fatalf("single delete accepted active job: %v", err)
		}
		if d, err := ModelAuditJobsDelete(ctx, []int64{job.ID, job.ID}); err != nil || d.Deleted != 0 ||
			len(d.SkippedBusy) != 1 || d.SkippedBusy[0] != job.ID {
			t.Fatal("batch delete accepted active job", d, err)
		}
		if d, err := ModelAuditJobsClearFinished(ctx); err != nil || d.Deleted != 0 {
			t.Fatal("clear touched active job", d, err)
		}
	}
	control := func(resume bool, want string) {
		t.Helper()
		if got, err := HlwyControl(ctx, job.ID, resume); err != nil || got != want {
			t.Fatalf("resume=%t status=%s want=%s err=%v", resume, got, want, err)
		}
	}
	control(false, hlwyPaused)
	busy()
	control(true, hlwyResumePending)
	input := HlwyClaimInput{ResultID: res.ID, UpstreamModel: "fixture", Conditions: HlwyUnknownConditions("openai-chat")}
	now := time.Now()
	first, err := HlwyClaimResult(ctx, input, now)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := HlwyReserveSlot(ctx, first, now)
	if err != nil || pending.Index != 1 || pending.Counts.Unresolved != 1 {
		t.Fatal(pending, err)
	}
	first.Token = pending.Token
	control(false, hlwyPausing)
	busy()
	// Simulate the owner going away: an unresolved reservation is evidence, not
	// permission to buy slot 1 again when the paused checkpoint is resumed.
	if e := db.GetDB().Model(&res).Update("next_retry_at", now.Add(-time.Second)).Error; e != nil {
		t.Fatal(e)
	}
	if is, touched := hlwyReclaimExpiredResult(ctx, res, now); !is || !touched {
		t.Fatalf("expired pausing lease was not parked: %t %t", is, touched)
	}
	busy()
	row, saved := hlwyQueueReload(t, ctx, res.ID)
	if row.Status != hlwyPaused || saved.BaselineComparison.Counts.Unresolved != 1 || row.NextRetryAt != nil {
		t.Fatal("unresolved checkpoint not parked")
	}
	control(true, hlwyResumePending)
	// A model clock around the next local midnight crosses dates without waiting.
	y, m, day := now.In(time.Local).Date()
	midnight := time.Date(y, m, day+1, 0, 0, 0, 0, time.Local)
	at := midnight.Add(-time.Second)
	second, err := HlwyClaimResult(ctx, input, at)
	if err != nil || second.Attempt != first.Attempt+1 {
		t.Fatal(second.Attempt, err)
	}
	if _, e := HlwySettleSlot(ctx, first, pending, HlwySlotOutcome{Result: HlwySlotFailed}, at); !errors.Is(e, ErrHlwyOwnershipLost) {
		t.Fatal("stale owner settled", e)
	}
	r := rand.New(rand.NewPCG(6, 51))
	w := model.HlwyCounts{PlannedCalls: second.Options.Samples, StartedSlots: 1, Unresolved: 1}
	for i := range 20 {
		slot, e := HlwyReserveSlot(ctx, second, at)
		if e != nil {
			t.Fatal(i, e)
		}
		w.StartedSlots++
		w.Unresolved++
		if slot.Counts != w || slot.Index != i+2 {
			t.Fatalf("step=%d reservation=%+v expected=%+v", i, slot.Counts, w)
		}
		second.Token = slot.Token
		out := HlwySlotOutcome{}
		kind := i
		if i >= 3 {
			kind = r.IntN(3)
		}
		switch kind {
		case 0:
			out.Result, out.Number, out.StrictInteger = HlwySlotValid, 73, true
			w.Valid++
		case 1:
			out.Result = HlwySlotInvalid
			w.Invalid++
		case 2:
			out.Result = HlwySlotFailed
			w.Failed++
		}
		old := second
		second.Token, e = HlwySettleSlot(ctx, second, slot, out, at)
		if e != nil {
			t.Fatal(i, e)
		}
		if _, e := HlwySettleSlot(ctx, old, slot, out, at); e == nil {
			t.Fatal("duplicate settlement", i)
		}
		w.Unresolved--
		_, report := hlwyQueueReload(t, ctx, res.ID)
		if report.BaselineComparison.Counts != w {
			t.Fatalf("step=%d counts=%+v expected=%+v", i, report.BaselineComparison.Counts, w)
		}
		at = at.Add(time.Second)
	}
	if w.Valid*w.Invalid*w.Failed == 0 || w.StartedSlots != w.Valid+w.Invalid+w.Failed+1 || !at.After(midnight) {
		t.Fatal("missing ledger witnesses", w)
	}
}

func TestHlwyStateCleanupDoesNotStarveFinished(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	var jobs []model.ModelAuditJob
	for range 502 {
		jobs = append(jobs, model.ModelAuditJob{Kind: model.AuditKindHlwy, Status: model.AuditJobDone})
	}
	if e := db.GetDB().CreateInBatches(&jobs, 40).Error; e != nil {
		t.Fatal(e)
	}
	var rows []model.ModelAuditResult
	for i, job := range jobs {
		status := []string{hlwyPaused, hlwyPausing}[i%2]
		if i == len(jobs)-1 {
			status = model.AuditResultDone
		}
		rows = append(rows, model.ModelAuditResult{JobID: job.ID, Status: status})
	}
	if e := db.GetDB().CreateInBatches(&rows, 15).Error; e != nil {
		t.Fatal(e)
	}
	last := jobs[len(jobs)-1].ID
	d, err := ModelAuditJobsClearFinished(ctx)
	if err != nil || d.Deleted != 1 {
		t.Fatalf("finished job behind 501 protected rows: deleted=%d error=%v", d.Deleted, err)
	}
	if j, r := countJobRows(t, last); j != 0 || r != 0 {
		t.Fatal("terminal row survived", j, r)
	}
	for _, k := range []int{0, 1, 500} {
		if j, r := countJobRows(t, jobs[k].ID); j != 1 || r != 1 {
			t.Fatalf("protected job %d lost", k)
		}
	}
	unknown := jobs[0].ID
	setJobStatus(t, unknown, "future-state", model.AuditResultDone)
	if err := ModelAuditJobDelete(ctx, unknown); !errors.Is(err, ErrAuditJobBusy) {
		t.Fatal("unknown job status was deletable", err)
	}
}
