package op

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrBatchImageInsufficientFunds = errors.New("insufficient quota")

// All monetary identities derive from the immutable public job ID. NULL (not
// "") on historical and administrator rows keeps the unique indexes portable.
func batchActionID(batchID, action string) string { return "batch:" + batchID + ":" + action }

func batchMetadata(input map[string]string) map[string]string {
	out := make(map[string]string, len(input))
	for k, v := range input {
		switch k {
		case BatchImageBillingBucketKey, BatchImageBillingWindowKey, BatchImageBillingHoldKey, BatchImageBillingActualKey:
			continue
		}
		out[k] = v
	}
	return out
}

func batchWalletReady(userID int) error {
	// Other relay paths may have an unpersisted debit. Do not overwrite their
	// cache projection or spend disputed funds. A batch never creates one.
	if err := userBillingReviewError(userID); err != nil {
		return err
	}
	if userBillingPendingFor(userID) != (userBillingDelta{}) {
		return fmt.Errorf("previous wallet write not reconciled")
	}
	return nil
}

func lockedBatchPolicy(tx *gorm.DB, uid int) (model.UserQuotaPolicy, error) {
	var policy model.UserQuotaPolicy
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&policy, "user_id = ?", uid).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = nil
	}
	return policy, err
}

func batchWalletUser(tx *gorm.DB, uid int) (model.User, error) {
	var u model.User
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, "id = ?", uid).Error
	return u, err
}

func batchSpendable(user model.User, bucket string) float64 {
	if bucket == UserBillingBucketMonthly {
		return user.MonthlyLimit - user.MonthlyUsed
	}
	return user.Balance
}

func batchLedger(tx *gorm.DB, job model.BatchImageJob, mode, reason string, before, after, delta float64) error {
	id := batchActionID(job.BatchID, mode)
	return tx.Create(&model.UserBalanceLog{
		UserID: job.OwnerUserID, ActorName: "system", Mode: mode, TaskID: job.BatchID, ReceiptID: &id,
		BalanceBefore: before, BalanceAfter: after, Delta: delta, Reason: reason,
		SystemBefore: &before, SystemAfter: &after, SystemDelta: &delta,
	}).Error
}

// BatchImageCreateFunded commits the job, its children, the actual wallet
// movement and any period counters as one unit. The callback gets fresh
// models on each SQLite BUSY restart, never IDs assigned by a rolled-back run.
func BatchImageCreateFunded(ctx context.Context, job *model.BatchImageJob, items []model.BatchImageItem) error {
	return batchImageCreateFunded(ctx, job, items, db.WriteTx)
}

func batchImageCreateFunded(ctx context.Context, job *model.BatchImageJob, items []model.BatchImageItem, write batchWalletWrite) error {
	if job == nil || job.ID != 0 || job.ChargeReceipt != nil || job.SettlementReceipt != nil || job.SettledAt != 0 || job.BatchID == "" || job.OwnerUserID <= 0 || job.Status != model.BatchImageJobStatusQueued ||
		!model.IsSupportedBatchImageProvider(job.Provider) || len(items) == 0 || len(items) != job.ItemCount ||
		!userQuotaValidCost(job.HoldAmount) || !userQuotaValidCost(job.UnitPriceSnapshot) {
		return fmt.Errorf("invalid batch admission")
	}
	for _, item := range items {
		if item.ID != 0 || item.BatchID != job.BatchID {
			return fmt.Errorf("batch item identity mismatch")
		}
	}
	mu := lockUser(job.OwnerUserID)
	mu.Lock()
	defer mu.Unlock()
	if err := batchWalletReady(job.OwnerUserID); err != nil {
		return err
	}
	var committed model.BatchImageJob
	var wallet model.User
	var keyStats *model.StatsAPIKey
	err := write(ctx, func(tx *gorm.DB) error {
		committed, keyStats = model.BatchImageJob{}, nil
		row := *job
		row.OldHold, row.OldClaim = 0, -1
		row.LegacyEvidence, row.LegacyDebit, row.LegacyPaid = nil, nil, nil
		row.ActualDebit, row.RefundedAmount, row.ChargedAmount = 0, 0, 0
		row.BillingBucket, row.BillingWindowEnd = "", 0
		policy, err := lockedBatchPolicy(tx, row.OwnerUserID)
		if err != nil {
			return err
		}
		user, err := batchWalletUser(tx, row.OwnerUserID)
		if err != nil {
			return err
		}
		if !user.IsActive() {
			return fmt.Errorf("user is disabled")
		}
		if key := row.IdempotencyKey; key != "" {
			// MySQL lacks 020's partial unique index. The owner row lock
			// serializes admissions, and this locking read sees the latest winner.
			var old model.BatchImageJob
			err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("owner_user_id = ? AND owner_token_id = ? AND idempotency_key = ?", row.OwnerUserID, row.OwnerTokenID, key).First(&old).Error
			if err == nil {
				return fmt.Errorf("batch idempotency key already used")
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		now := userQuotaNow()
		row.CreatedAt, row.UpdatedAt = now.Unix(), now.Unix()
		id := batchActionID(row.BatchID, model.UserBalanceModeCharge)
		row.ChargeReceipt, row.Metadata = &id, batchMetadata(row.Metadata)
		row.QuotedHold = row.HoldAmount
		if keyStats, err = batchKeyAdmitTx(tx, &row); err != nil {
			return err
		}
		if wallet, err = batchDebitTx(tx, &row, user, row.QuotedHold, now); err != nil {
			return err
		}
		row.HoldAmount = row.ActualDebit
		if policy.Enabled && !user.IsAdmin() {
			if !IsModelSupported(policy.AllowedModels, row.RequestModel) {
				return ErrUserQuotaModel
			}
			input := UserQuotaAdmission{SourceKind: "batch", SourceKey: "batch:" + row.BatchID,
				UserID: user.ID, RequestModel: row.RequestModel, Units: int64(row.ItemCount), InitialCost: row.ActualDebit, KnownCost: true}
			windows, reserve, err := prepareQuotaWindows(tx, input, policy, now)
			if err != nil {
				return err
			}
			if err := commitQuotaAdmission(tx, newQuotaReceipt(input, policy, now, windows, reserve), windows); err != nil {
				return err
			}
		}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		if err := tx.CreateInBatches(append([]model.BatchImageItem(nil), items...), 40).Error; err != nil {
			return err
		}
		committed = row
		return nil
	})
	if err != nil && committed.ID != 0 {
		stored, confirmed := batchConfirmWallet(ctx, committed, false)
		if confirmed {
			publishBatchKeyStats(keyStats)
			*job = stored
			return nil
		}
	}
	if err == nil {
		*job = committed
		publishBatchKeyStats(keyStats)
		userCacheMergeMoney(wallet)
	}
	return err
}

func batchDebitTx(tx *gorm.DB, row *model.BatchImageJob, user model.User, amount float64, now time.Time) (model.User, error) {
	if amount == 0 || user.IsAdmin() {
		return user, nil
	}
	bucket := UserBillingBucketBalance
	if user.MonthlyLimit > 0 && user.MonthlyExpireAt > now.Unix() {
		bucket = UserBillingBucketMonthly
		reset := nextMonthlyReset(now).Unix()
		if user.MonthlyResetAt <= now.Unix() || user.MonthlyResetAt > reset {
			if err := tx.Model(&user).Updates(map[string]any{"monthly_reset_at": reset, "monthly_used": 0}).Error; err != nil {
				return user, err
			}
			user.MonthlyResetAt, user.MonthlyUsed = reset, 0
		}
		row.BillingWindowEnd = user.MonthlyResetAt
	}
	before := batchSpendable(user, bucket)
	if before-userQuotaInflightOf(user.ID) < amount {
		return user, ErrBatchImageInsufficientFunds
	}
	fresh, moved, err := batchMoveWalletTx(tx, user, bucket, amount, true)
	if err != nil {
		return user, err
	}
	row.BillingBucket, row.ActualDebit = bucket, moved
	if moved == 0 {
		return user, fmt.Errorf("price is below the wallet's smallest representable movement")
	}
	return fresh, batchLedger(tx, *row, model.UserBalanceModeCharge, bucket, before, batchSpendable(fresh, bucket), -moved)
}
