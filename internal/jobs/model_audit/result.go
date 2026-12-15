package model_audit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modeltest"
	"github.com/zhizhishu/moxia/internal/modelverify/behavior"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

// Cleanup survives manager cancellation but must not hold shutdown indefinitely.
const auditFinishTimeout = 10 * time.Second

// RunOne dispatches before claiming: hlwy owns a different accounting/CAS protocol.
func (w *Worker) RunOne(ctx context.Context, res *model.ModelAuditResult) {
	if ctx.Err() != nil {
		return
	}
	job, isHlwy, err := hlwyDispatchJob(ctx, res)
	if err != nil {
		log.Warnf("model audit result %d dispatch failed: %v", res.ID, err)
		return
	}
	if isHlwy {
		w.RunHlwy(ctx, res, job)
		return
	}

	// Empty CSV defaults; explicit all-retired CSV skips before any billable side effect.
	ids := parseAuditProbesOrEmpty(job.Probes)
	if len(ids) == 0 {
		wctx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), auditFinishTimeout)
		defer cancelWrite()
		skip := db.GetDB().WithContext(wctx).Model(&model.ModelAuditResult{}).
			Where("id = ? AND status = ?", res.ID, model.AuditResultPending).
			Updates(map[string]any{
				"status":        model.AuditResultSkipped,
				"error_msg":     "检测项已全部退役（旧任务携带的探针 ID 均不再支持），本次跳过",
				"attempt":       res.Attempt + 1,
				"finished_at":   time.Now(),
				"next_retry_at": nil,
			})
		if skip.Error == nil && skip.RowsAffected > 0 {
			op.ModelAuditJobProgress(wctx, res.JobID)
		}
		return
	}
	claim := db.GetDB().WithContext(ctx).Model(&model.ModelAuditResult{}).
		Where("id = ? AND status = ?", res.ID, model.AuditResultPending).
		Updates(map[string]any{
			"status":        model.AuditResultRunning,
			"next_retry_at": op.AuditLeaseUntil(time.Now()),
		})
	if claim.Error != nil || claim.RowsAffected == 0 {
		return
	}

	leaseCtx, stopLease := context.WithCancel(ctx)
	leaseDone := make(chan struct{})
	defer func() { stopLease(); <-leaseDone }()
	safe.SafeGo("model-audit-lease", func() {
		defer close(leaseDone)
		t := time.NewTicker(op.AuditRunHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-leaseCtx.Done():
				return
			case <-t.C:
				if !op.AuditRenewLease(leaseCtx, res.ID, op.AuditLeaseUntil(time.Now())) {
					return
				}
			}
		}
	})

	started := time.Now()
	attempt := res.Attempt + 1
	auditTrigger := strings.TrimSpace(job.Trigger)
	if auditTrigger == "" {
		auditTrigger = "manual"
	}
	finish := func(status, verdict string, score, findingN int, reportJSON, errMsg string) {
		wctx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), auditFinishTimeout)
		defer cancelWrite()
		now := time.Now()
		updated := db.GetDB().WithContext(wctx).Model(&model.ModelAuditResult{}).
			Where("id = ?", res.ID).
			Updates(map[string]any{
				"status": status, "verdict": verdict, "score": score, "finding_n": findingN,
				"report": reportJSON, "error_msg": errMsg, "attempt": attempt,
				"next_retry_at": nil, "duration_ms": now.Sub(started).Milliseconds(), "finished_at": now,
			})
		// Progress and relay-log backfill must never describe a failed terminal write.
		if updated.Error != nil {
			log.Warnf("model audit result %d finish write failed: %v", res.ID, updated.Error)
			return
		}
		if updated.RowsAffected == 0 {
			return
		}
		op.ModelAuditJobProgress(wctx, res.JobID)
		// Only a real done conclusion may backfill; failed/retry means not measured.
		if res.LogID > 0 && status == model.AuditResultDone {
			if err := op.RelayLogMarkAudited(wctx, res.LogID, verdict, score, findingN, auditTrigger, reportJSON); err != nil {
				log.Warnf("model audit backfill for log %d failed: %v", res.LogID, err)
			}
		}
	}
	failOrRetry := func(errMsg, reportJSON string) {
		// Shutdown cannot prove the upstream did not charge. Preserve evidence and
		// terminate interrupted sends instead of buying another attempt on restart.
		if ctx.Err() != nil {
			finish(model.AuditResultFailed, "", 0, 0, reportJSON,
				"执行被中断（服务停止）；可能已产生调用，为避免重复计费不自动重跑："+errMsg)
			return
		}
		if attempt < op.AuditMaxAttempts {
			wctx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), auditFinishTimeout)
			defer cancelWrite()
			next := time.Now().Add(op.AuditRetryBackoff(attempt))
			updated := db.GetDB().WithContext(wctx).Model(&model.ModelAuditResult{}).
				Where("id = ?", res.ID).
				Updates(map[string]any{
					"status": model.AuditResultPending, "attempt": attempt,
					"next_retry_at": next, "error_msg": errMsg, "finished_at": nil,
					"report": reportJSON,
				})
			if updated.Error != nil {
				log.Warnf("model audit result %d retry write failed: %v", res.ID, updated.Error)
			}
			return // Not terminal; progress stays unchanged during backoff.
		}
		finish(model.AuditResultFailed, "", 0, 0, reportJSON, errMsg)
	}

	channel, err := op.ChannelGet(res.ChannelID, ctx)
	if err != nil {
		if ctx.Err() != nil {
			failOrRetry(ctx.Err().Error(), "")
			return
		}
		finish(model.AuditResultFailed, "", 0, 0, "", "渠道已不存在")
		return
	}
	upstreamModel := res.Model
	if mapped, ok := model.ModelMappingLookup(channel.ModelMapping, res.Model); ok {
		upstreamModel = mapped
	}
	endpoint := op.AuditEndpointForChannel(*channel)
	sender, err := modeltest.NewRelaySender(*channel, res.Model, endpoint)
	if err != nil {
		if errors.Is(err, modeltest.ErrProbeKeysCoolingDown) {
			failOrRetry(err.Error(), "")
			return
		}
		finish(model.AuditResultFailed, "", 0, 0, "", err.Error())
		return
	}

	// Manual, ordinary queue, hlwy and creative all share this process-wide gate.
	release, ok := AcquireSlot(channel.ID, upstreamModel)
	if !ok {
		if yields := noteModelAuditYield(res.ID); yields > modelAuditYieldCap {
			clearModelAuditYield(res.ID)
			finish(model.AuditResultFailed, "", 0, 0, "",
				"同一渠道同一模型一直有另一次检测在跑，等了约 10 分钟没轮到；本次让位放弃，请稍后手动重检")
			return
		}
		wctx, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), auditFinishTimeout)
		defer cancelWrite()
		updated := db.GetDB().WithContext(wctx).Model(&model.ModelAuditResult{}).
			Where("id = ?", res.ID).
			Updates(map[string]any{
				"status":        model.AuditResultPending,
				"next_retry_at": time.Now().Add(op.AuditRetryBackoff(1)),
				"error_msg":     "同一渠道与模型的检测正在进行中，稍后自动重试",
			})
		if updated.Error != nil {
			log.Warnf("model audit result %d yield write failed: %v", res.ID, updated.Error)
		}
		return // Yield neither sends nor consumes an attempt.
	}
	clearModelAuditYield(res.ID)
	defer release()
	if ctx.Err() != nil {
		failOrRetry(ctx.Err().Error(), "")
		return
	}

	runCtx, cancel := context.WithTimeout(ctx, RunTimeout(job.TimeoutSeconds, ids))
	defer cancel()
	runCtx = withFingerprintPromptMode(runCtx)
	live := op.AuditLiveStart(res.JobID, res.ID, upstreamModel, op.AuditProbeProtocol(channel.Type), ids)
	defer op.AuditLiveEnd(live)
	runCtx = behavior.WithProgress(runCtx, live)
	runCtx = behavior.WithClaimedModel(runCtx, res.Model)
	results := behavior.Run(runCtx, ids, sender, upstreamModel)

	// Err, not OK: positive risk is an executed probe and must not be retried away.
	executed := 0
	var firstErr string
	for _, r := range results {
		if r.Err == nil {
			executed++
			continue
		}
		if firstErr == "" {
			firstErr = r.Err.Error()
		}
	}
	// Preserve paid-for structured evidence even if every probe failed.
	report := behavior.ToView(behavior.BuildReport(results, res.Model))
	reportJSON := ""
	if b, err := json.Marshal(report); err == nil {
		reportJSON = string(b)
	}
	if executed == 0 {
		if firstErr == "" {
			firstErr = "所有探针均未获得有效响应"
		}
		// 自动任务只预扣了一轮；已发题不能再买一轮。发题前的冷却仍可重试。
		if ctx.Err() == nil && (auditTrigger == "schedule" || auditTrigger == "echo_mismatch" || auditTrigger == "passive_hint") {
			finish(model.AuditResultFailed, "", 0, 0, reportJSON, firstErr)
			return
		}
		failOrRetry(firstErr, reportJSON)
		return
	}
	finish(model.AuditResultDone, string(report.Verdict), report.Score, behavior.CountScoredViewFindings(report.Findings), reportJSON, "")
}
