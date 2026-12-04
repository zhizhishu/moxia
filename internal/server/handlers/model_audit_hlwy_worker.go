package handlers

import (
	"context"

	"github.com/zhizhishu/moxia/internal/jobs/model_audit"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
)

// Existing tests replace these hooks; the jobs package receives per-worker copies.
// No background lifecycle or execution implementation remains in handlers.
var hlwyNewSender = model_audit.NewHlwySender
var hlwyGateBusyWait = model_audit.HlwyGateBusyWait

func auditCompatibilityWorker() *model_audit.Worker {
	return model_audit.New(model_audit.Dependencies{
		HlwyNewSender:    hlwyNewSender,
		HlwyGateBusyWait: hlwyGateBusyWait,
	})
}

func runHlwyResult(ctx context.Context, res *model.ModelAuditResult, job model.ModelAuditJob) {
	auditCompatibilityWorker().RunHlwy(ctx, res, job)
}

func hlwySampleOnce(ctx context.Context, sender modelverify.Sender, jobID int64, channelID, rpmLimit int) (op.HlwySlotOutcome, string, int, int) {
	return auditCompatibilityWorker().SampleHlwyOnce(ctx, sender, jobID, channelID, rpmLimit)
}
