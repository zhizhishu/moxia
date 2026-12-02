package report

import (
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// Overview projections deliberately return empty skeletons for ordinary users:
// the underlying aggregate caches are whole-site, not per-user caches.
func Today(admin bool) model.StatsDaily {
	if !admin {
		return model.StatsDaily{}
	}
	return op.StatsTodayGet()
}

func Daily(ctx context.Context, admin bool) ([]model.StatsDaily, error) {
	if !admin {
		return []model.StatsDaily{}, nil
	}
	return op.StatsGetDaily(ctx)
}

func Hourly(admin bool) []model.StatsHourly {
	if !admin {
		return []model.StatsHourly{}
	}
	return op.StatsHourlyGet()
}

func Total(admin bool) model.StatsTotal {
	if !admin {
		return model.StatsTotal{}
	}
	return op.StatsTotalGet()
}

func ModelHealth(ctx context.Context, admin bool) (model.ModelHealthResponse, error) {
	if !admin {
		return model.ModelHealthResponse{}, nil
	}
	return op.ModelHourlyHealth(ctx)
}

func ModelRank(ctx context.Context, admin bool) ([]model.ModelRankItem, error) {
	if !admin {
		return []model.ModelRankItem{}, nil
	}
	return op.ModelRequestRank(ctx)
}
