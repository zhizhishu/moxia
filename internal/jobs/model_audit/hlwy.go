package model_audit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modeltest"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

const (
	hlwyFinishTimeout       = 10 * time.Second
	hlwyConsecutiveFailures = 3
)

// NewHlwySender takes the request model (never a resolved upstream name) and suppresses per-slot logs.
// The run loop writes one spend/evidence summary, including on finish failure.
func NewHlwySender(channel model.Channel, requestModel, endpoint string) (modelverify.Sender, error) {
	sender, err := modeltest.NewRelaySender(channel, requestModel, endpoint)
	if err != nil {
		return nil, err
	}
	sender.SetSuppressRelayLog(true)
	return sender, nil
}

// Dispatch must happen before the ordinary running claim. An unreadable job never
// falls back to ordinary execution: that would corrupt hlwy's accounting ledger.
func hlwyDispatchJob(ctx context.Context, res *model.ModelAuditResult) (model.ModelAuditJob, bool, error) {
	if res.JobID <= 0 {
		return model.ModelAuditJob{}, false, nil
	}
	var job model.ModelAuditJob
	if err := db.GetDB().WithContext(ctx).Where("id = ?", res.JobID).First(&job).Error; err != nil {
		return model.ModelAuditJob{}, false, fmt.Errorf("检测结果 #%d 的任务 #%d 读不到: %w", res.ID, res.JobID, err)
	}
	return job, strings.TrimSpace(job.Kind) == model.AuditKindHlwy, nil
}

// This is intent only; HlwyFinish reconciles ownership, accounting and cancellation.
type hlwyRunState struct {
	execution  string
	stopReason string
	errMsg     string
}

// RunHlwy executes one result with reserve-before-send, no automatic reruns and
// evidence preservation. Exposed for compatibility tests, not concurrent scheduling.
func (w *Worker) RunHlwy(ctx context.Context, res *model.ModelAuditResult, job model.ModelAuditJob) {
	if ctx.Err() != nil {
		return
	}
	failWithoutRun := func(msg string) {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hlwyFinishTimeout)
		defer cancel()
		if err := op.HlwyFailWithoutRun(wctx, res.ID, msg, time.Now()); err != nil {
			log.Warnf("hlwy result %d fail-without-run write failed: %v", res.ID, err)
		}
	}
	opts, err := model.ParseHlwyOptions(job.OptionsJSON)
	if err != nil {
		log.Warnf("hlwy result %d options unusable: %v", res.ID, err)
		failWithoutRun("对照参数不可用")
		return
	}
	channel, err := op.ChannelGet(res.ChannelID, ctx)
	if err != nil {
		failWithoutRun("渠道已不存在")
		return
	}
	upstreamModel := res.Model
	if mapped, ok := model.ModelMappingLookup(channel.ModelMapping, res.Model); ok {
		upstreamModel = mapped
	}
	endpoint := op.AuditEndpointForChannel(*channel)
	sender, err := w.deps.HlwyNewSender(*channel, res.Model, endpoint)
	if err != nil {
		if errors.Is(err, modeltest.ErrProbeKeysCoolingDown) {
			hlwyYieldOrGiveUp(ctx, res, "渠道密钥全部在冷却中，稍后自动重试")
			return
		}
		log.Warnf("hlwy result %d sender unavailable: %v", res.ID, err)
		failWithoutRun("无法建立采样通道（请检查渠道配置与密钥）")
		return
	}
	release, ok := AcquireSlot(channel.ID, upstreamModel)
	if !ok {
		hlwyYieldOrGiveUp(ctx, res, "同一渠道与模型的检测正在进行中，稍后自动重试")
		return
	}
	clearModelAuditYield(res.ID)
	defer release()

	// Derive conditions using the relay's transformations; never invent observations.
	claim, err := op.HlwyClaimResult(ctx, op.HlwyClaimInput{
		ResultID: res.ID, UpstreamModel: upstreamModel,
		Conditions: modeltest.DeriveRelayConditions(*channel, res.Model, endpoint),
	}, time.Now())
	if err != nil {
		switch {
		case errors.Is(err, op.ErrHlwyJobCanceled), errors.Is(err, op.ErrHlwyNotPending):
		default:
			log.Warnf("hlwy result %d claim failed: %v", res.ID, err)
		}
		return
	}
	w.hlwyRunLoop(ctx, res, claim, opts, sender, upstreamModel, channel.RPMLimit)
}

func hlwyYieldOrGiveUp(ctx context.Context, res *model.ModelAuditResult, reason string) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hlwyFinishTimeout)
	defer cancel()
	if yields := noteModelAuditYield(res.ID); yields > modelAuditYieldCap {
		clearModelAuditYield(res.ID)
		msg := "同一渠道同一模型一直有另一次检测在跑，等了约 10 分钟没轮到；本次让位放弃，请稍后手动重检"
		if err := op.HlwyFailWithoutRun(wctx, res.ID, msg, time.Now()); err != nil {
			log.Warnf("hlwy result %d give-up write failed: %v", res.ID, err)
		}
		return
	}
	// Only defer still-pending work: never revive a terminal or already claimed row.
	if err := op.HlwyDeferPending(wctx, res.ID, reason, op.AuditRetryBackoff(1), time.Now()); err != nil {
		if !errors.Is(err, op.ErrHlwyJobCanceled) {
			log.Warnf("hlwy result %d defer failed: %v", res.ID, err)
		}
	}
}
