package report

import (
	"bytes"
	"context"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// Usage prepares either the report or its CSV after the same ownership checks.
// csvFailed distinguishes export failure from retrieval failure for adapters.
func Usage(ctx context.Context, actor model.User, rng op.StatsRange, filter op.UsageReportFilter, csv bool) (model.UsageReport, []byte, bool, error) {
	report, err := op.UsageReportGet(ctx, actor, rng, filter)
	if err != nil {
		return report, nil, false, err
	}
	if csv {
		var buf bytes.Buffer
		if err := op.WriteUsageReportCSV(&buf, report); err != nil {
			return report, nil, true, err
		}
		return report, buf.Bytes(), false, nil
	}
	return report, nil, false, nil
}
