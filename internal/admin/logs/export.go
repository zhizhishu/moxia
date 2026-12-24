package logs

import (
	"context"
	"io"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

type ExportViewer = op.RelayLogExportViewer

func ExportNDJSON(ctx context.Context, w io.Writer, startTime, endTime *int, pageSize int, scope *model.RelayLogScope, userSummary bool, viewer ExportViewer) error {
	return op.RelayLogStreamExportNDJSON(ctx, w, startTime, endTime, pageSize, scope, userSummary, viewer)
}

// ExportPage retains the existing export query, including caller-owned scope.
// Pagination, encoding and flushing remain in the HTTP handler.
func ExportPage(ctx context.Context, startTime, endTime *int, page, pageSize int, scope *model.RelayLogScope) ([]model.RelayLog, error) {
	return op.RelayLogList(ctx, startTime, endTime, page, pageSize, scope)
}

func ExportSummary(row model.RelayLog, userProjection bool) model.RelayLogUserSummary {
	return op.RelayLogExportSummary(row, userProjection)
}
