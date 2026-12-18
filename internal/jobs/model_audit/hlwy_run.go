package model_audit

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

// A canceled renewal is not evidence of a new owner. Finish still performs its
// ownership CAS with a detached context, so genuine ownership loss stays fenced.
func hlwyLeaseOwnershipLost(ctx context.Context, claim op.HlwyClaim, until time.Time) bool {
	renewed := op.HlwyRenewOwnership(ctx, claim, until)
	return !renewed && ctx.Err() == nil
}

// Each reserve/settle replaces claim.Token for the next CAS. Never send unless the
// slot reservation was persisted; never send again after settlement fails.
func (w *Worker) hlwyRunLoop(ctx context.Context, res *model.ModelAuditResult, claim op.HlwyClaim,
	opts model.HlwyOptions, sender modelverify.Sender, upstreamModel string, channelRPMLimit int) {
	var roundInputTokens, roundOutputTokens, roundSlots int
	runCtx, cancelRun := context.WithTimeout(ctx, time.Duration(op.HlwyRunTimeout(opts.Samples))*time.Second-time.Duration(claim.ElapsedMS)*time.Millisecond)
	defer cancelRun()

	leaseLost := make(chan struct{})
	leaseCtx, stopLease := context.WithCancel(runCtx)
	// Read-only copy: claim.Token is mutated by the sampling loop, not heartbeat.
	leaseClaim := op.HlwyClaim{ResultID: claim.ResultID, JobID: claim.JobID, Attempt: claim.Attempt}
	leaseDone := make(chan struct{})
	defer func() { stopLease(); <-leaseDone }() // Also join on every early ownership-loss return.
	safe.SafeGo("model-audit-hlwy-lease", func() {
		defer close(leaseDone)
		t := time.NewTicker(op.AuditRunHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-leaseCtx.Done():
				return
			case <-t.C:
				if hlwyLeaseOwnershipLost(leaseCtx, leaseClaim, op.AuditLeaseUntil(time.Now())) {
					close(leaseLost)
					cancelRun()
					return
				}
			}
		}
	})

	state := hlwyRunState{execution: model.HlwyExecutionComplete}
	failures := claim.Failures
	park := func() (bool, error) {
		wctx, done := context.WithTimeout(context.WithoutCancel(ctx), hlwyFinishTimeout)
		defer done()
		parked, err := op.HlwyParkAtBoundary(wctx, claim, failures, false)
		if parked {
			state.execution = "paused"
			hlwyWriteRoundSummaryLog(wctx, res, upstreamModel, state, claim.StartedAt, roundSlots, roundInputTokens, roundOutputTokens)
		}
		return parked, err
	}
	for {
		if runErr := runCtx.Err(); runErr != nil {
			select {
			case <-leaseLost:
				_, _ = park() // A pause can fence heartbeat at the same boundary as reserve.
				return
			default:
			}
			if errors.Is(runErr, context.DeadlineExceeded) {
				state.execution = model.HlwyExecutionTimedOut
				if state.stopReason == "" {
					state.stopReason = "run_timeout"
				}
				if state.errMsg == "" {
					state.errMsg = "本轮采样超过总时长上限，已停止（已采到的样本保留）"
				}
			} else {
				state.execution = model.HlwyExecutionInterrupted
				if state.stopReason == "" {
					state.stopReason = "interrupted"
				}
				if state.errMsg == "" {
					state.errMsg = "执行被中断（服务停止）；已采到的样本保留，为避免重复计费不自动重跑"
				}
			}
			break
		}
		if parked, perr := park(); parked {
			return
		} else if perr != nil {
			state = hlwyRunState{execution: model.HlwyExecutionFailed, stopReason: "reserve_failed", errMsg: "无法核对格边界，已停止"}
			break
		}
		slot, err := op.HlwyReserveSlot(runCtx, claim, time.Now())
		if err != nil {
			switch {
			case errors.Is(err, op.ErrHlwySlotsExhausted):
			case errors.Is(err, op.ErrHlwyJobCanceled):
				state.execution = model.HlwyExecutionCanceled
				state.stopReason = "canceled"
			case errors.Is(err, op.ErrHlwyOwnershipLost), errors.Is(err, op.ErrHlwyNotPending):
				_, _ = park() // A concurrent pause fenced this reserve. Never send.
				return
			default:
				log.Warnf("hlwy result %d reserve failed: %v", res.ID, err)
				state.execution = model.HlwyExecutionFailed
				state.stopReason = "reserve_failed"
				state.errMsg = "采样记账写入失败，已停止本轮采样"
			}
			break
		}
		claim.Token = slot.Token
		out, fatalStop, sampleInput, sampleOutput := w.SampleHlwyOnce(runCtx, sender, claim.JobID, res.ChannelID, channelRPMLimit)
		roundSlots++
		roundInputTokens += sampleInput
		roundOutputTokens += sampleOutput

		// Paid-for evidence must settle even after user cancellation or run timeout.
		out.StopReason = fatalStop
		wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), hlwyFinishTimeout)
		nextToken, serr := op.HlwySettleSlot(wctx, claim, slot, out, time.Now())
		wcancel()
		if serr != nil {
			if errors.Is(serr, op.ErrHlwyOwnershipLost) {
				return
			}
			log.Warnf("hlwy result %d settle slot %d failed: %v", res.ID, slot.Index, serr)
			state.execution = model.HlwyExecutionFailed
			if state.stopReason == "" {
				state.stopReason = "settle_failed"
			}
			if state.errMsg == "" {
				state.errMsg = "采样记账写入失败，已停止本轮采样"
			}
			break
		}
		claim.Token = nextToken
		if fatalStop != "" {
			state.execution = model.HlwyExecutionFailed
			state.stopReason = fatalStop
			if state.errMsg == "" {
				state.errMsg = "上游拒收（" + fatalStop + "），已停止本轮采样"
			}
			break
		}
		if out.Result == op.HlwySlotFailed {
			failures++
			if failures >= hlwyConsecutiveFailures {
				state.execution = model.HlwyExecutionFailed
				state.stopReason = "consecutive_failures"
				state.errMsg = "连续多格没拿到可用响应，已停止本轮采样（已采到的样本保留）"
				break
			}
			continue
		}
		failures = 0
	}

	// Avoid renewal competing with settlement's task lock (especially on SQLite).
	stopLease()
	<-leaseDone
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), hlwyFinishTimeout)
	defer wcancel()
	// Fatal response, exhausted slots or deadline beats a late pause request.
	if _, err := op.HlwyParkAtBoundary(wctx, claim, failures, true); err != nil {
		log.Warnf("hlwy result %d finish boundary: %v", res.ID, err)
	}
	finishClaim := claim
	finishClaim.StartedAt = claim.StartedAt.Add(-time.Duration(claim.ElapsedMS) * time.Millisecond)
	if err := op.HlwyFinish(wctx, finishClaim, op.HlwyFinishInput{
		Execution: state.execution, StopReason: state.stopReason, ErrorMsg: state.errMsg,
	}, time.Now()); err != nil {
		log.Warnf("hlwy result %d finish failed: %v", res.ID, err)
	}
	// A spend/evidence record, not proof that terminal persistence succeeded.
	hlwyWriteRoundSummaryLog(wctx, res, upstreamModel, state, claim.StartedAt, roundSlots, roundInputTokens, roundOutputTokens)
}
