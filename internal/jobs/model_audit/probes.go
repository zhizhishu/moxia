package model_audit

import (
	"context"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify/behavior"
	"github.com/zhizhishu/octopus/internal/op"
	"gorm.io/gorm"
)

func due(ctx context.Context) *gorm.DB {
	return db.GetDB().WithContext(ctx).Model(&model.ModelAuditResult{}).
		Where("status = ?", model.AuditResultPending).
		Where("next_retry_at IS NULL OR next_retry_at <= ?", time.Now())
}

// RunTimeout preserves the stored budget, defaults missing values and caps dirty ones.
func RunTimeout(stored int, ids []behavior.ProbeID) time.Duration {
	probes := make([]string, len(ids))
	for i, id := range ids {
		probes[i] = string(id)
	}
	timeout := stored
	if timeout <= 0 {
		timeout = op.AuditTimeoutFor(probes, op.AuditDefaultTimeoutSeconds)
	}
	if limit := op.AuditTimeoutFor(probes, op.AuditMaxTimeoutSeconds); timeout > limit {
		timeout = limit
	}
	return time.Duration(timeout) * time.Second
}

// Empty CSV alone defaults. Explicit unsupported IDs never buy default probes.
func parseAuditProbesOrEmpty(s string) []behavior.ProbeID {
	s = strings.TrimSpace(s)
	if s == "" {
		return behavior.DefaultProbes()
	}
	out := make([]behavior.ProbeID, 0, 8)
	for _, p := range strings.Split(s, ",") {
		id := behavior.ProbeID(strings.TrimSpace(p))
		if id != "" && behavior.IsKnownProbe(id) {
			out = append(out, id)
		}
	}
	return out
}

func withFingerprintPromptMode(ctx context.Context) context.Context {
	mode := behavior.FingerprintPromptRandom
	if random, err := op.SettingGetBool(model.SettingKeyModelAuditFingerprintRandomPrompts); err == nil && !random {
		mode = behavior.FingerprintPromptFixed
	}
	return behavior.WithFingerprintPromptMode(ctx, mode)
}
