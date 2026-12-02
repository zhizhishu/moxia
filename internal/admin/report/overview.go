// Package report owns report access-scope projections and export preparation.
// Persistence and aggregate snapshots remain authoritative in op.
package report

import (
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// KeyUsage selects only keys owned by ordinary users. Administrators retain the
// existing whole-site cache projection, including historical keys.
func KeyUsage(ctx context.Context, actor model.User) ([]model.StatsAPIKeyUsage, error) {
	if actor.IsAdmin() {
		return model.NewStatsAPIKeyUsageList(op.StatsAPIKeyList()), nil
	}
	keys, err := op.APIKeyList(ctx, actor)
	if err != nil {
		return nil, err
	}
	stats := make([]model.StatsAPIKeyUsage, 0, len(keys))
	for _, key := range keys {
		stats = append(stats, model.NewStatsAPIKeyUsage(op.StatsAPIKeyGet(key.ID)))
	}
	return stats, nil
}
