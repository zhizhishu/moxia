package op

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// All terminal transitions update the same parent row. Whichever obtains
// that row first determines whether a result can still be delivered and billed.
func batchIndexUnderParent(ctx context.Context, id int64, payload map[string]any) (bool, error) {
	var applied bool
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		applied = false
		var item model.BatchImageItem
		if err := tx.Select("batch_id").Where("id = ?", id).Take(&item).Error; err != nil {
			return err
		}
		var parent model.BatchImageJob
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("status").
			Where("batch_id = ?", item.BatchID).Take(&parent).Error; err != nil {
			return err
		}
		if parent.Status != model.BatchImageJobStatusIndexing {
			return nil
		}
		if payload["status"] == model.BatchImageItemStatusSuccess {
			n, ok := payload["billable_units"].(int)
			if !ok || n < 0 {
				return fmt.Errorf("missing indexed delivery units")
			}
		}
		res := tx.Model(&model.BatchImageItem{}).
			Where("id = ? AND batch_id = ? AND status = ?", id, item.BatchID, model.BatchImageItemStatusPending).
			Updates(payload)
		applied = res.RowsAffected == 1
		return res.Error
	})
	return err == nil && applied, err
}

func batchDeliveredUnits(tx *gorm.DB, job model.BatchImageJob, success int) (int, error) {
	var sums struct{ Known, Units int }
	if err := tx.Model(&model.BatchImageItem{}).
		Select("COUNT(billable_units) AS known, COALESCE(SUM(billable_units), 0) AS units").
		Where("batch_id = ? AND status = ?", job.BatchID, model.BatchImageItemStatusSuccess).Scan(&sums).Error; err != nil {
		return 0, err
	}
	if sums.Known == success {
		return sums.Units, nil
	}
	// Existing completed jobs had a server-written aggregate. Never replace
	// a known zero or a partial new index with a count of successful rows.
	var old struct {
		Units *int `json:"indexed_billable_images"`
	}
	if sums.Known == 0 && json.Unmarshal([]byte(job.RequestJSON), &old) == nil && old.Units != nil && *old.Units >= 0 {
		return *old.Units, nil
	}
	if job.ChargeReceipt == nil && sums.Known == 0 {
		return success, nil // pre-047 settlement contract, not a new indexed job
	}
	return 0, fmt.Errorf("missing billable units on a funded success")
}
