package op

import (
	"context"
	"fmt"
	"strconv"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// Read-only projection for the AdminOnly user ledger. Never join via a refund
// log: zero actual wallet movement can still leave a positive obligation.
type AdminRefundOwed struct {
	ID               int64   `json:"-"`
	BatchID          string  `json:"task_id"`
	RefundOwedAmount float64 `json:"refund_owed_amount"`
}

type AdminRefundOwedPage struct {
	Rows       []AdminRefundOwed `json:"rows"`
	NextBefore string            `json:"next_before,omitempty"`
}

func AdminRefundOwedList(ctx context.Context, owner int, before int64, limit int) (AdminRefundOwedPage, error) {
	page := AdminRefundOwedPage{Rows: []AdminRefundOwed{}}
	if owner <= 0 || before < 0 || limit < 1 || limit > 100 {
		return page, fmt.Errorf("invalid refund view")
	}
	q := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).
		Select("id, batch_id, refund_owed_amount").Where("owner_user_id = ? AND refund_owed_amount > 0", owner)
	if before != 0 {
		q = q.Where("id < ?", before)
	}
	if err := q.Order("id DESC").Limit(limit + 1).Scan(&page.Rows).Error; err != nil {
		return page, err
	}
	if len(page.Rows) > limit {
		page.Rows = page.Rows[:limit]
		page.NextBefore = strconv.FormatInt(page.Rows[limit-1].ID, 10)
	}
	return page, nil
}
