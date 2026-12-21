package task

import (
	"context"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// The sweep can defer at most 200 rows. Reading one extra row per exclusion
// guarantees the first 100 eligible rows are in this ordered prefix, if present.
// Only the final batch is polled; this does not spend additional upstream budget.
func listVideoPollWindow(ctx context.Context, excluded map[int64]struct{}) ([]model.VideoTask, error) {
	rows, err := op.VideoTaskListUnfinished(ctx, videoPollReadLimit(len(excluded)))
	if err != nil {
		return nil, err
	}
	return selectVideoPollWindow(rows, excluded), nil
}

func videoPollReadLimit(excluded int) int {
	return videoTaskPollBatchLimit + min(excluded, videoTaskPollStaleLimit)
}

func selectVideoPollWindow(rows []model.VideoTask, excluded map[int64]struct{}) []model.VideoTask {
	if len(excluded) == 0 {
		return rows[:min(len(rows), videoTaskPollBatchLimit)]
	}
	batch := rows[:0]
	for _, row := range rows {
		if _, skip := excluded[row.ID]; skip {
			continue
		}
		batch = append(batch, row)
		if len(batch) == videoTaskPollBatchLimit {
			break
		}
	}
	return batch
}
