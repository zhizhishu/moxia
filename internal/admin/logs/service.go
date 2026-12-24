// Package logs provides scoped log administration without HTTP or stream ownership.
package logs

import (
	"context"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

func List(ctx context.Context, startTime, endTime *int, page, pageSize int, scope model.RelayLogScope, isAdmin bool) (any, error) {
	rows, err := op.RelayLogList(ctx, startTime, endTime, page, pageSize, &scope)
	if err != nil {
		return nil, err
	}
	if !isAdmin {
		summaries := make([]model.RelayLogUserSummary, 0, len(rows))
		for _, row := range rows {
			summaries = append(summaries, op.RelayLogUserSummary(row))
		}
		return summaries, nil
	}
	for i := range rows {
		op.ProjectOperatorLogContent(&rows[i])
	}
	return rows, nil
}

func Count(ctx context.Context, startTime, endTime *int, scope *model.RelayLogScope) (model.RelayLogSeverityCounts, error) {
	return op.RelayLogSeverityCounts(ctx, startTime, endTime, scope)
}

// ModelFacets is a pure forward: the handler owns scope construction, op owns the
// aggregation. Keeping it a pass-through means the picker and the list can never
// drift into two different interpretations of the same filter set.
func ModelFacets(ctx context.Context, startTime, endTime *int, scope *model.RelayLogScope, q string, limit int, isAdmin bool) (op.RelayLogModelFacetsResult, error) {
	return op.RelayLogModelFacets(ctx, startTime, endTime, scope, q, limit, isAdmin)
}

func Detail(ctx context.Context, id int64, scope *model.RelayLogScope, isAdmin bool) (any, error) {
	item, err := op.RelayLogGetByID(ctx, id, scope)
	if err != nil {
		return nil, err
	}
	if !isAdmin {
		return op.RelayLogUserSummary(*item), nil
	}
	row := *item
	op.ProjectOperatorLogContent(&row)
	return &row, nil
}

func Clear(ctx context.Context, scope *model.RelayLogScope) error {
	return op.RelayLogClear(ctx, scope)
}

func Storage(ctx context.Context, scope *model.RelayLogScope) (model.RelayLogStorage, error) {
	return op.RelayLogStorageInfo(ctx, scope)
}

func Cleanup(ctx context.Context) (op.RelayLogCleanupResult, error) {
	return op.RelayLogCleanupNow(ctx)
}

func QueueHealth() (op.RelayLogQueueHealth, error) {
	return op.RelayLogQueueHealthGet()
}

func Diagnostics(ctx context.Context, opts op.RelayLogDiagnosticsOptions) (op.RelayLogDiagnosticsReport, error) {
	return op.RelayLogDiagnostics(ctx, opts)
}
