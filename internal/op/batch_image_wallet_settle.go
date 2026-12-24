package op

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var batchTerminalStatuses = []string{
	model.BatchImageJobStatusCompleted, model.BatchImageJobStatusFailed,
	model.BatchImageJobStatusCancelled, model.BatchImageJobStatusOutputDeleted,
}

// The caller supplies identity, never price, counts, role, wallet or status.
// A single conditional write chooses the terminal winner. Its marker rolls
// back on any failed child read, wallet update, receipt insert or quota write.
func BatchImageSettleBilling(ctx context.Context, jobID int64, userID int) (bool, error) {
	return batchImageSettleBilling(ctx, jobID, userID, db.WriteTx)
}

func batchImageSettleBilling(ctx context.Context, jobID int64, userID int, write batchWalletWrite) (bool, error) {
	if jobID <= 0 {
		return false, fmt.Errorf("invalid batch id")
	}
	if userID <= 0 {
		var row model.BatchImageJob
		if err := db.GetDB().WithContext(ctx).Select("owner_user_id").First(&row, jobID).Error; err != nil {
			return false, err
		}
		userID = row.OwnerUserID
	}
	mu := lockUser(userID)
	mu.Lock()
	defer mu.Unlock()
	var winner bool
	var outstanding float64
	var wallet *model.User
	var candidate model.BatchImageJob
	err := write(ctx, func(tx *gorm.DB) error {
		winner, wallet, outstanding = false, nil, 0
		if _, err := lockedBatchPolicy(tx, userID); err != nil {
			return err
		}
		now := time.Now()
		res := tx.Model(&model.BatchImageJob{}).Where("id = ? AND status IN ? AND settled_at = 0", jobID, batchTerminalStatuses).
			Updates(map[string]any{"settled_at": now.Unix(), "updated_at": now.Unix()})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		var job model.BatchImageJob
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, jobID).Error; err != nil {
			return err
		}
		if job.OwnerUserID != userID {
			return fmt.Errorf("batch owner mismatch")
		}
		var quota model.UserQuotaReceipt
		found := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&quota, "source_key = ?", "batch:"+job.BatchID).Error
		if found != nil && !errors.Is(found, gorm.ErrRecordNotFound) {
			return found
		}
		hasQuota := found == nil
		if hasQuota && (quota.UserID != userID || quota.SourceKind != "batch" || quota.SettledAt != 0) {
			return fmt.Errorf("mismatched batch quota receipt")
		}
		success, failed, cancelled, err := batchItemCountsTx(tx, job.BatchID)
		if err != nil {
			return err
		}
		units, err := batchDeliveredUnits(tx, job, success)
		if err != nil {
			return err
		}
		hold, frozen, known := settlementHold(job, quota, hasQuota)
		target := math.Min(hold, job.UnitPriceSnapshot*float64(units))
		if !userQuotaValidCost(hold) || !userQuotaValidCost(target) {
			return fmt.Errorf("invalid batch cost")
		}
		refunded := 0.0
		due := hold - target
		if job.ChargeReceipt != nil && job.QuotedHold > 0 {
			// Allocate the real hold, not nominal money the wallet never paid.
			// Full failure returns exactly the hold; full delivery returns zero.
			share := math.Min(job.UnitPriceSnapshot*float64(units)/job.QuotedHold, 1)
			due = hold * (1 - share)
		}
		if due > 0 && userID > 0 {
			if err := batchWalletReady(userID); err != nil {
				return err
			}
			wallet, refunded, err = batchRefundTx(tx, job, due, frozen, known, now)
			if err != nil {
				return err
			}
		}
		// gross retained = earned charge + unpaid refund obligation. Never
		// turn an unrepresentable (or orphaned) refund into revenue/quota.
		outstanding = due - refunded
		target = hold - due
		if hasQuota {
			outcome := "completed"
			if job.Status == model.BatchImageJobStatusFailed || job.Status == model.BatchImageJobStatusCancelled {
				outcome = job.Status
			}
			if int64(success) > quota.Units {
				return fmt.Errorf("successful batch count exceeds accepted quota units")
			}
			if err := closeQuotaWindows(tx, quota, target, quota.Units-int64(success), outcome); err != nil {
				return err
			}
		}
		if err := tx.Model(&job).Updates(map[string]any{
			"settlement_receipt": batchActionID(job.BatchID, "settle"), "refunded_amount": refunded,
			"charged_amount": target, "refund_owed_amount": outstanding, "success_count": success, "fail_count": failed, "cancelled_count": cancelled,
		}).Error; err != nil {
			return err
		}
		winner, candidate = true, job
		return nil
	})
	if err != nil {
		if winner {
			if _, confirmed := batchConfirmWallet(ctx, candidate, true); confirmed {
				return true, nil
			}
		}
		return false, err
	}
	if wallet != nil {
		userCacheMergeMoney(*wallet)
	}
	if winner && outstanding > 0 {
		log.Warnf("batch wallet: job %d has %.17g unpaid; reconcile by settlement receipt", jobID, outstanding)
	}
	return winner, nil
}

func settlementHold(job model.BatchImageJob, quota model.UserQuotaReceipt, hasQuota bool) (float64, UserBillingCharge, bool) {
	if job.ChargeReceipt != nil {
		return job.ActualDebit, UserBillingCharge{Amount: job.ActualDebit, Bucket: job.BillingBucket, WindowStart: job.BillingWindowEnd}, true
	}
	hold := maxFloat(job.HoldAmount, 0)
	if hasQuota {
		// Before 047, quota jobs copied client metadata verbatim. A matching
		// billing_* key there is NOT evidence of an original wallet bucket.
		return math.Min(hold, quota.Cost), UserBillingCharge{}, false
	}
	if frozen, ok := batchImageFrozenCharge(&job); ok {
		return math.Min(hold, frozen.Amount), frozen, true
	}
	return hold, UserBillingCharge{}, false
}

func batchRefundTx(tx *gorm.DB, job model.BatchImageJob, amount float64, charge UserBillingCharge, known bool, now time.Time) (*model.User, float64, error) {
	user, err := batchWalletUser(tx, job.OwnerUserID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		log.Warnf("batch %s: refund not paid; owner deleted", job.BatchID)
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	liveCard := user.MonthlyExpireAt > now.Unix() && user.MonthlyLimit > 0
	bucket, reason := UserBillingBucketBalance, UserBillingBucketBalance
	if known {
		switch charge.Bucket {
		case UserBillingBucketMonthly:
			if liveCard && charge.WindowStart > now.Unix() && user.MonthlyResetAt == charge.WindowStart && user.MonthlyUsed >= amount {
				bucket, reason = UserBillingBucketMonthly, UserBillingBucketMonthly
			} else {
				reason = "monthly_to_balance"
			}
		case UserBillingBucketBalance:
		default:
			return nil, 0, fmt.Errorf("invalid funded batch wallet bucket")
		}
	} else {
		// Preserve the old no-snapshot contract, without trusting client
		// metadata or minting more money than the historical hold.
		if user.IsAdmin() {
			return nil, 0, nil
		}
		if liveCard {
			next := nextMonthlyReset(now).Unix()
			if user.MonthlyResetAt <= now.Unix() || user.MonthlyResetAt > next {
				if err := tx.Model(&user).Updates(map[string]any{"monthly_reset_at": next, "monthly_used": 0}).Error; err != nil {
					return nil, 0, err
				}
				user.MonthlyResetAt, user.MonthlyUsed = next, 0
			}
			bucket, reason = UserBillingBucketMonthly, "legacy_monthly"
			amount = math.Min(amount, user.MonthlyUsed)
		} else {
			reason = "legacy_balance"
		}
	}
	before := batchSpendable(user, bucket)
	fresh, actual, err := batchMoveWalletTx(tx, user, bucket, amount, false)
	if err != nil {
		return nil, 0, err
	}
	if actual > 0 {
		if err := batchLedger(tx, job, model.UserBalanceModeRefund, reason, before, batchSpendable(fresh, bucket), actual); err != nil {
			return nil, 0, err
		}
	}
	return &fresh, actual, nil
}
