package op

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify/drift"
)

func TestDriftQueueGateDedupAndOfflineHistory(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	ch := ensureAuditChannel(t, "drift-private")
	stashedSetting(t, model.SettingKeyModelAuditDriftEnabled, "false")
	p, err := ModelAuditDriftPlan(ctx, ch.ID, "fixed", 2, true)
	if err != nil || p.Enabled || p.PlannedCalls != 24 || !p.LogprobsProtocolSupported {
		t.Fatalf("plan %+v: %v", p, err)
	}
	if _, err := ModelAuditEnqueueDrift(ctx, ch.ID, "fixed", 1, false, ""); err == nil {
		t.Fatal("disabled enqueue")
	}
	stashedSetting(t, model.SettingKeyModelAuditDriftEnabled, "true")
	stashedSetting(t, model.SettingKeyModelAuditDailyRequestLimit, "0")
	for _, bad := range []int{0, -1, 3} {
		if _, err := ModelAuditEnqueueDrift(ctx, ch.ID, "fixed", bad, false, ""); err == nil {
			t.Fatal("bad repeats accepted")
		}
	}
	if _, err := ModelAuditEnqueueDrift(ctx, ch.ID, "fixed", 1, false, "other"); err == nil {
		t.Fatal("wrong suite")
	}
	if _, err := ModelAuditEnqueue(ctx, ModelAuditEnqueueInput{ChannelID: ch.ID, Models: []string{"fixed"}, Kind: model.AuditKindDrift, Trigger: "schedule", AutoRequests: 12}); err == nil {
		t.Fatal("automatic drift accepted")
	}
	a, err := ModelAuditEnqueueDrift(ctx, ch.ID, "fixed", 1, false, "")
	if err != nil || len(a.ResultIDs) != 1 || a.PlannedCalls != 12 {
		t.Fatalf("enqueue: %+v %v", a, err)
	}
	if _, err := ModelAuditEnqueueDrift(ctx, ch.ID, "fixed", 2, true, ""); !errors.Is(err, ErrAuditAlreadyQueued) {
		t.Fatalf("duplicate: %v", err)
	}
	jobs, err := ModelAuditJobListSummaries(ctx, 20)
	if err != nil || len(jobs) == 0 || jobs[0].DriftSummary == nil || jobs[0].DriftSummary.ResultID != a.ResultIDs[0] || jobs[0].OptionsJSON != "" {
		t.Fatalf("summary: %+v %v", jobs, err)
	}
	if err = ModelAuditJobCancel(ctx, a.JobID); err != nil {
		t.Fatal(err)
	}
	read := func(id int64) model.DriftRunReport {
		row := loadAuditResult(t, ctx, id)
		rep, err := decodeDrift(row.Report)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	if rep := read(a.ResultIDs[0]); rep.Execution != "canceled" || rep.StartedCalls != 0 || len(rep.Items) != 0 {
		t.Fatal(rep)
	}
}

func TestDriftTerminalCheckpointSurvivesReclaim(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	ch := ensureAuditChannel(t, "drift-reclaim")
	stashedSetting(t, model.SettingKeyModelAuditDriftEnabled, "true")
	a, err := ModelAuditEnqueueDrift(ctx, ch.ID, "my-model", 1, false, drift.SuiteID)
	if err != nil {
		t.Fatal(err)
	}
	id := a.ResultIDs[0]
	rep, err := DriftClaim(ctx, a.JobID, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DriftClaim(ctx, a.JobID, id); !errors.Is(err, ErrDriftStopped) {
		t.Fatal("double claim", err)
	}
	q := drift.Suite()[0]
	rep.Items = append(rep.Items, drift.ItemRecord{QuestionID: q.ID, Category: q.Category, Repeat: 1, Failed: true, Reason: "outcome_unconfirmed"})
	rep.StartedCalls++
	if err = DriftCheckpoint(ctx, a.JobID, id, rep); err != nil {
		t.Fatal(err)
	}
	if err = db.GetDB().Model(&model.ModelAuditResult{}).Where("id = ?", id).Update("next_retry_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if AuditReclaimExpired(ctx, 10) != 1 {
		t.Fatal("expired row missing")
	}
	row := loadAuditResult(t, ctx, id)
	rep2, err := decodeDrift(row.Report)
	if err != nil || row.Status != model.AuditResultFailed || rep2.Execution != "failed" || rep2.Summary.Failed != 1 || rep2.Summary.Total != 1 || rep2.StartedCalls != 1 {
		t.Fatalf("lost ledger %+v: %v", rep2, err)
	}
	if err := DriftFinish(ctx, a.JobID, id, rep, "complete", ""); !errors.Is(err, ErrDriftStopped) {
		t.Fatal("stale worker altered terminal state", err)
	}
}

func TestDriftCompareDisallowsUnfinishedAndNeverNeedsChannel(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	ch := ensureAuditChannel(t, "drift-compare")
	stashedSetting(t, model.SettingKeyModelAuditDriftEnabled, "true")
	save := func(name string, passed bool) int64 {
		a, err := ModelAuditEnqueueDrift(ctx, ch.ID, name, 1, false, "")
		if err != nil {
			t.Fatal(err)
		}
		id := a.ResultIDs[0]
		rep, err := DriftClaim(ctx, a.JobID, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range drift.Suite() {
			rep.Items = append(rep.Items, drift.ItemRecord{Repeat: 1, QuestionID: q.ID, Category: q.Category, Passed: passed, Failed: !passed})
		}
		rep.StartedCalls = len(rep.Items)
		if err := DriftCheckpoint(ctx, a.JobID, id, rep); err != nil {
			t.Fatal(err)
		}
		if err := DriftFinish(ctx, a.JobID, id, rep, "complete", ""); err != nil {
			t.Fatal(err)
		}
		return id
	}
	base, candidate := save("baseline", true), save("candidate", false)
	pending, err := ModelAuditEnqueueDrift(ctx, ch.ID, "partial", 1, false, "")
	if err != nil {
		t.Fatal(err)
	}
	stashedSetting(t, model.SettingKeyModelAuditDriftEnabled, "false")
	cmp, err := ModelAuditCompareDrift(ctx, candidate, base)
	if err != nil || !cmp.Comparison.Compatible || cmp.Comparison.Regressed != 12 || cmp.Comparison.CandidatePassRate != 0 || cmp.CandidateChannel != ch.Name {
		t.Fatalf("compare: %+v %v", cmp, err)
	}
	if _, err := ModelAuditCompareDrift(ctx, pending.ResultIDs[0], base); err == nil {
		t.Fatal("pending candidate allowed")
	}
	rows, err := ModelAuditLatestByChannel(ctx, ch.ID)
	if err != nil || len(rows) != 0 {
		t.Fatal("drift polluted ordinary verdict history", rows, err)
	}
	if err = ModelAuditJobCancel(ctx, pending.JobID); err != nil {
		t.Fatal(err)
	}
	row := loadAuditResult(t, ctx, candidate)
	var declared map[string]any
	if err = json.Unmarshal([]byte(row.Report), &declared); err != nil || declared["schema"] != model.DriftReportSchema || declared["execution"] != "complete" {
		t.Fatal(declared, err)
	}
}
