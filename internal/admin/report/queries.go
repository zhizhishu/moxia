package report

import (
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// UserRank retains the account/key aggregate's existing whole-site ranking.
func UserRank(ctx context.Context) ([]model.UserUsageSummary, error) {
	return op.UserUsageRank(ctx)
}

// Breakdown and UserTrend share op's authoritative snapshot, range and error
// contracts. Query binding and transport error rendering belong to the adapter.
func Breakdown(ctx context.Context, rng op.StatsRange, by string, limit int) (model.StatsBreakdown, error) {
	return op.StatsBreakdownGet(ctx, rng, by, limit)
}

func UserTrend(ctx context.Context, rng op.StatsRange, top int) (model.StatsUserTrend, error) {
	return op.StatsUserTrendGet(ctx, rng, top)
}
