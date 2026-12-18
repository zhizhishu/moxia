package op

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify/numberdist"
)

func TestHlwyInFlightPauseResumeFencesOldOwner(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	base := hlwyOpImportBaseline(t, ctx, "pause-base", hlwyOpNumbers(100, 41))
	res, job := hlwyQueuePending(t, hlwyOpOptionsFor(t, base.ID, base))
	input := HlwyClaimInput{ResultID: res.ID, UpstreamModel: "mapped", Conditions: HlwyUnknownConditions("openai-chat")}
	first, err := HlwyClaimResult(ctx, input, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	slot, err := HlwyReserveSlot(ctx, first, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	first.Token = slot.Token
	if status, err := HlwyControl(ctx, job.ID, false); err != nil || status != hlwyPausing {
		t.Fatalf("pause: %s %v", status, err)
	}
	if _, err := HlwyControl(ctx, job.ID, true); !errors.Is(err, ErrHlwyControlConflict) {
		t.Fatalf("early resume: %v", err)
	}
	first.Token, err = HlwySettleSlot(ctx, first, slot, HlwySlotOutcome{Result: HlwySlotValid, Number: 217, StrictInteger: true}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if parked, err := HlwyParkAtBoundary(ctx, first, 0, false); err != nil || !parked {
		t.Fatalf("park: %t %v", parked, err)
	}
	ModelAuditJobProgress(ctx, job.ID)
	if status, err := HlwyControl(ctx, job.ID, true); err != nil || status != hlwyResumePending {
		t.Fatalf("resume: %s %v", status, err)
	}
	if _, err := HlwyControl(ctx, job.ID, true); !errors.Is(err, ErrHlwyControlConflict) {
		t.Fatalf("duplicate resume: %v", err)
	}
	second, err := HlwyClaimResult(ctx, input, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, rep := hlwyQueueReload(t, ctx, res.ID)
	if second.Attempt != first.Attempt+1 || rep.BaselineComparison.Counts.StartedSlots != 1 || rep.BaselineComparison.RawNumbers[0] != 217 {
		t.Fatal("lost checkpoint")
	}
	if _, err := HlwyReserveSlot(ctx, first, time.Now()); !errors.Is(err, ErrHlwyOwnershipLost) {
		t.Fatalf("stale reservation: %v", err)
	}
	slot, err = HlwyReserveSlot(ctx, second, time.Now())
	if err != nil || slot.Index != 2 {
		t.Fatalf("next slot: %d %v", slot.Index, err)
	}
}

func TestHlwyPauseFencesReserveBeforeFirstSlot(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	b := hlwyOpImportBaseline(t, ctx, "preflight", hlwyOpNumbers(100, 40))
	res, job := hlwyQueuePending(t, hlwyOpOptionsFor(t, b.ID, b))
	if st, err := HlwyControl(ctx, job.ID, false); err != nil || st != hlwyPaused {
		t.Fatalf("queued pause: %s %v", st, err)
	}
	if _, err := HlwyControl(ctx, job.ID, true); err != nil {
		t.Fatal(err)
	}
	claim, err := HlwyClaimResult(ctx, HlwyClaimInput{ResultID: res.ID}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := HlwyControl(ctx, job.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := HlwyReserveSlot(ctx, claim, time.Now()); err == nil {
		t.Fatal("pause lost race to reserve")
	}
	if ok, err := HlwyParkAtBoundary(ctx, claim, 0, false); err != nil || !ok {
		t.Fatal("failed to park")
	}
	row, r := hlwyQueueReload(t, ctx, res.ID)
	if row.NextRetryAt != nil || r.BaselineComparison.Counts.StartedSlots != 0 {
		t.Fatal("unexpected lease or charge")
	}
}

func TestHlwyBaselineFromResultGates(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	baseline := hlwyOpBaseline(t, "hlwy:gate@"+strings.Repeat("d", 12), "gate", hlwyOpNumbers(100, 24))
	goodNumbers := hlwyOpNumbers(100, 25)

	build := func(t *testing.T, spec hlwyReportSpec) string {
		t.Helper()
		return hlwyOpEncodeReport(t, hlwyOpReport(t, spec))
	}

	t.Run("ok", func(t *testing.T) {
		job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, build(t, hlwyReportSpec{
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline,
		}))
		saved, err := HlwyBaselineFromResult(ctx, res.ID, "")
		if err != nil {
			t.Fatalf("应可保存: %v", err)
		}
		if !strings.HasPrefix(saved.Baseline.Label, "test-model") {
			t.Fatalf("空 label 应回落到结果型号: %q", saved.Baseline.Label)
		}
		if saved.Baseline.SourceResultID != res.ID {
			t.Fatalf("来源结果 id = %d, want %d", saved.Baseline.SourceResultID, res.ID)
		}

		// 同一条结果再存一次：幂等命中，不产生第二行。
		again, err := HlwyBaselineFromResult(ctx, res.ID, "")
		if err != nil {
			t.Fatalf("再次保存: %v", err)
		}
		if !again.Existed || again.Baseline.ID != saved.Baseline.ID {
			t.Fatalf("同一条结果必须幂等: existed=%v id=%q", again.Existed, again.Baseline.ID)
		}
	})

	reject := map[string]hlwyReportSpec{
		"canceled_execution": {
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionCanceled, Chosen: baseline,
		},
		"unresolved_slot": {
			Numbers: goodNumbers, Planned: model.HlwyMaxSamples, Unresolved: 1,
			Execution: model.HlwyExecutionComplete, Chosen: baseline,
		},
		"slots_not_consumed": {
			Numbers: goodNumbers, Planned: model.HlwyMaxSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline,
		},
		"too_few_valid": {
			Numbers: hlwyOpNumbers(50, 26), Planned: model.HlwyDefaultSamples, Invalid: 50,
			Execution: model.HlwyExecutionComplete, Chosen: baseline,
		},
	}
	for name, spec := range reject {
		t.Run(name, func(t *testing.T) {
			job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
			res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, build(t, spec))
			if _, err := HlwyBaselineFromResult(ctx, res.ID, "x"); err == nil {
				t.Fatal("不满足门槛的结果不能存为基准")
			}
		})
	}

	t.Run("partial_conditions_saved_faithfully", func(t *testing.T) {
		// 真实本地采样可能大片参数未观测。那是要原样保留的证据，
		// 不能因为“不完整”就拒存，更不允许事后补值。
		cond := hlwyOpConditions()
		cond.Completeness = "partial"
		cond.UnknownFields = []string{"thinking"}
		cond.Thinking = numberdist.StateUnknown
		job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, build(t, hlwyReportSpec{
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline, Conditions: cond,
		}))
		saved, err := HlwyBaselineFromResult(ctx, res.ID, "部分条件")
		if err != nil {
			t.Fatalf("条件不完整但真实，应该可以存: %v", err)
		}
		if saved.Baseline.Conditions.Completeness != "partial" {
			t.Fatalf("完整性被改写了: %q", saved.Baseline.Conditions.Completeness)
		}
		if saved.Baseline.Conditions.Thinking != numberdist.StateUnknown {
			t.Fatalf("未观测的 thinking 被填成了 %q", saved.Baseline.Conditions.Thinking)
		}
		// 未知条件绝不等于“可对照”：与同一份条件比也只能是 unknown。
		state, codes := model.HlwyComparability(cond, saved.Baseline.Conditions)
		if state != model.HlwyComparabilityUnknown {
			t.Fatalf("state = %q codes=%v", state, codes)
		}
	})

	t.Run("parser_mismatch", func(t *testing.T) {
		cond := hlwyOpConditions()
		cond.ParserVersion = "hlwy-extract-v2"
		job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, build(t, hlwyReportSpec{
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline, Conditions: cond,
		}))
		if _, err := HlwyBaselineFromResult(ctx, res.ID, "x"); err == nil {
			t.Fatal("解析版本不一致不能存为基准")
		}
	})

	t.Run("prompt_mismatch", func(t *testing.T) {
		cond := hlwyOpConditions()
		cond.PromptSHA256 = strings.Repeat("e", 64)
		job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, build(t, hlwyReportSpec{
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline, Conditions: cond,
		}))
		if _, err := HlwyBaselineFromResult(ctx, res.ID, "x"); err == nil {
			t.Fatal("另一道题跑出来的数字不能存为本基准")
		}
	})

	t.Run("protocol_mismatch", func(t *testing.T) {
		cond := hlwyOpConditions()
		cond.ProtocolID = "hlwy-number999-v1"
		job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, build(t, hlwyReportSpec{
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline, Conditions: cond,
		}))
		if _, err := HlwyBaselineFromResult(ctx, res.ID, "x"); err == nil {
			t.Fatal("协议不一致不能存为基准")
		}
	})

	t.Run("result_not_done", func(t *testing.T) {
		job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultFailed, build(t, hlwyReportSpec{
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline,
		}))
		if _, err := HlwyBaselineFromResult(ctx, res.ID, "x"); err == nil {
			t.Fatal("失败的检测结果不能存为基准")
		}
	})

	t.Run("old_audit_job", func(t *testing.T) {
		job := hlwyOpSeedJob(t, model.AuditKindProbe, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, build(t, hlwyReportSpec{
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline,
		}))
		if _, err := HlwyBaselineFromResult(ctx, res.ID, "x"); err == nil {
			t.Fatal("普通检测任务的结果不能存成 hlwy 基准")
		}
	})

	t.Run("missing_report", func(t *testing.T) {
		job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, "")
		if _, err := HlwyBaselineFromResult(ctx, res.ID, "x"); !errors.Is(err, model.ErrHlwyReportEmpty) {
			t.Fatalf("err = %v, want ErrHlwyReportEmpty", err)
		}
	})

	t.Run("label_too_long", func(t *testing.T) {
		job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
		res := hlwyOpSeedResult(t, job.ID, model.AuditResultDone, build(t, hlwyReportSpec{
			Numbers: goodNumbers, Planned: model.HlwyDefaultSamples,
			Execution: model.HlwyExecutionComplete, Chosen: baseline,
		}))
		if _, err := HlwyBaselineFromResult(ctx, res.ID, strings.Repeat("长", model.HlwyMaxLabelBytes)); err == nil {
			t.Fatal("超长 label 必须被拒绝")
		}
	})
}

// hlwyOpSeedResultNoFinish 落一条没有结束时间的结果行（模拟存量/异常路径）。
func hlwyOpSeedResultNoFinish(t *testing.T, jobID int64, report string) model.ModelAuditResult {
	t.Helper()
	res := model.ModelAuditResult{
		JobID:         jobID,
		ChannelID:     1,
		ChannelName:   "hlwy-test",
		Model:         "test-model",
		UpstreamModel: "test-model-upstream",
		Status:        model.AuditResultDone,
		Report:        report,
		Attempt:       1,
		CreatedAt:     time.Now().UTC(),
	}
	if err := db.GetDB().Create(&res).Error; err != nil {
		t.Fatalf("create result: %v", err)
	}
	return res
}

func TestHlwyBaselineCaptureKeepsUnknownCollectedAt(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	baseline := hlwyOpBaseline(t, "hlwy:notime@"+strings.Repeat("a", 12), "notime", hlwyOpNumbers(100, 31))
	report := hlwyOpReport(t, hlwyReportSpec{
		Numbers:   hlwyOpNumbers(100, 32),
		Planned:   model.HlwyDefaultSamples,
		Execution: model.HlwyExecutionComplete,
		Chosen:    baseline,
	})
	job := hlwyOpSeedJob(t, model.AuditKindHlwy, nil)
	res := hlwyOpSeedResultNoFinish(t, job.ID, hlwyOpEncodeReport(t, report))

	saved, err := HlwyBaselineFromResult(ctx, res.ID, "无结束时间")
	if err != nil {
		t.Fatalf("HlwyBaselineFromResult: %v", err)
	}
	// 采集时间只认结果真正的结束时刻；没有就留空。
	// 拿 CreatedAt（甚至今天）顶上，会让一份旧基准看起来像新的。
	if saved.Baseline.CollectedAt != nil {
		t.Fatalf("没有结束时间时 collected_at 必须为空，实际 %v", saved.Baseline.CollectedAt)
	}
}

func TestHlwyCrashDuringPausingNeverRebuysUnresolved(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	base := hlwyOpImportBaseline(t, ctx, "resume-61", hlwyOpNumbers(100, 51))
	res, job := hlwyQueuePending(t, hlwyOpOptionsFor(t, base.ID, base))
	input := HlwyClaimInput{ResultID: res.ID, UpstreamModel: "up", Conditions: HlwyUnknownConditions("openai-chat")}
	first, err := HlwyClaimResult(ctx, input, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 61; n++ {
		slot, err := HlwyReserveSlot(ctx, first, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		first.Token = slot.Token
		if n == 60 {
			break
		} // reserve, then crash with unknown send/receipt
		first.Token, err = HlwySettleSlot(ctx, first, slot, HlwySlotOutcome{Result: HlwySlotValid, Number: 217, StrictInteger: true}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := HlwyControl(ctx, job.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(&res).Update("next_retry_at", time.Now().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if _, ok := hlwyReclaimExpiredResult(ctx, res, time.Now()); !ok {
		t.Fatal("reclaim failed")
	}
	if _, err := HlwyControl(ctx, job.ID, true); err != nil {
		t.Fatal(err)
	}
	claim, err := HlwyClaimResult(ctx, input, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 39; n++ {
		slot, err := HlwyReserveSlot(ctx, claim, time.Now())
		if err != nil || slot.Index != n+62 {
			t.Fatalf("slot: %v %d", err, slot.Index)
		}
		claim.Token = slot.Token
		claim.Token, err = HlwySettleSlot(ctx, claim, slot, HlwySlotOutcome{Result: HlwySlotValid, Number: 217, StrictInteger: true}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := HlwyReserveSlot(ctx, claim, time.Now()); !errors.Is(err, ErrHlwySlotsExhausted) {
		t.Fatal("bought a replacement", err)
	}
	if err := HlwyFinish(ctx, claim, HlwyFinishInput{Execution: model.HlwyExecutionComplete}, time.Now()); err != nil {
		t.Fatal(err)
	}
	row, rep := hlwyQueueReload(t, ctx, res.ID)
	c := rep.BaselineComparison.Counts
	if row.Status == model.AuditResultDone || c.Valid != 99 || c.StartedSlots != 100 || c.Unresolved != 1 {
		t.Fatal("lost unresolved slot", row.Status, c)
	}
}
