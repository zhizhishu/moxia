package handlers

import (
	"context"
	"time"

	"github.com/zhizhishu/octopus/internal/jobs/model_audit"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify/behavior"
)

// Compatibility delegates for existing package-local worker tests. Production
// lifecycle ownership is model_audit.Run(ctx), called and joined by the manager.
func runOneAuditResult(ctx context.Context, res *model.ModelAuditResult) {
	auditCompatibilityWorker().RunOne(ctx, res)
}

func auditRunTimeout(stored int, ids []behavior.ProbeID) time.Duration {
	return model_audit.RunTimeout(stored, ids)
}
