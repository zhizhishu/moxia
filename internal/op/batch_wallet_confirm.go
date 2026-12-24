package op

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

type batchWalletWrite func(context.Context, func(*gorm.DB) error) error

// Called under the local owner lock after the transaction body completed but
// COMMIT was not acknowledged. Only read the primary; never re-issue movement.
func batchConfirmWallet(ctx context.Context, candidate model.BatchImageJob, settle bool) (model.BatchImageJob, bool) {
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	conn := db.GetDB().WithContext(check)
	var row model.BatchImageJob
	q := conn.Where("id = ? AND batch_id = ? AND owner_user_id = ? AND owner_token_id = ?",
		candidate.ID, candidate.BatchID, candidate.OwnerUserID, candidate.OwnerTokenID)
	if settle {
		q = q.Where("settlement_receipt = ? AND wallet_settled_at > 0", batchActionID(candidate.BatchID, "settle"))
	} else {
		q = q.Where("charge_receipt = ? AND request_hash = ?", batchActionID(candidate.BatchID, "charge"), candidate.RequestHash)
	}
	if q.Take(&row).Error != nil {
		return row, false
	}
	var current model.User
	err := conn.First(&current, candidate.OwnerUserID).Error
	if err == nil {
		userCacheMergeMoney(current)
	}
	return row, err == nil || errors.Is(err, gorm.ErrRecordNotFound)
}
