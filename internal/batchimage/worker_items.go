package batchimage

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"strings"
)

func (w *Worker) loadItems(ctx context.Context, job *model.BatchImageJob) ([]SubmitItem, error) {
	rows, err := op.BatchImageItemsByBatchID(ctx, job.BatchID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("batch image job %s has no items", job.BatchID)
	}
	items := make([]SubmitItem, 0, len(rows))
	for _, row := range rows {
		// 参考图从快照里恢复。解不开就整批失败——带着"少了几张参考图"的请求
		// 交给上游，用户会得到和提示词不匹配的图，比失败更糟（而且钱已经扣了）。
		var references []ReferenceImage
		if raw := strings.TrimSpace(row.ReferenceImagesJSON); raw != "" && raw != "null" {
			if err := json.Unmarshal([]byte(raw), &references); err != nil {
				return nil, fmt.Errorf("batch image job %s item %q: decode reference images: %w",
					job.BatchID, row.CustomID, err)
			}
		}
		// 输出张数：0 在 JSONL 构建里表示"由上游决定"，所以缺省保持 0 而不是补 1。
		items = append(items, SubmitItem{
			CustomID:        row.CustomID,
			Prompt:          row.Prompt,
			OutputCount:     row.ImageCount,
			ReferenceImages: references,
		})
	}
	return items, nil
}
