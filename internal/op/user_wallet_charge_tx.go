package op

import (
	"context"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// The fast path for a normal debit chooses both the tariff bucket and the
// amount actually paid from the primary, under the same lock as its write.
func chargeCurrentWallet(ctx context.Context, uid int, cost float64) (model.User, UserBillingCharge, bool, error) {
	var before, after model.User
	var paid UserBillingCharge
	var finished bool
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		finished, paid = false, UserBillingCharge{}
		var err error
		before, err = batchWalletUser(tx, uid)
		if err != nil {
			return err
		}
		if before.IsAdmin() {
			after = before
			return nil
		}
		current := before
		if err := rollWalletWindow(tx, &current, time.Now()); err != nil {
			return err
		}
		column, endpoint := "balance", maxFloat(current.Balance-cost, 0)
		if userMonthlyActive(current) {
			column, endpoint = "monthly_used", current.MonthlyUsed+cost
		}
		// GORM writes the assigned endpoint back to its model. Keep the
		// post-rollover, pre-debit snapshot intact for the readback below.
		if err := tx.Model(&model.User{}).Where("id = ?", uid).UpdateColumn(column, endpoint).Error; err != nil {
			return err
		}
		after, err = batchWalletUser(tx, uid)
		if err != nil {
			return err
		}
		if column == "balance" {
			paid = UserBillingCharge{Amount: maxFloat(current.Balance-after.Balance, 0), Bucket: UserBillingBucketBalance}
		} else {
			paid = UserBillingCharge{Amount: after.MonthlyUsed - current.MonthlyUsed, Bucket: UserBillingBucketMonthly, WindowStart: current.MonthlyResetAt}
		}
		finished = true
		return nil
	})
	if err != nil {
		return before, paid, finished && !(db.IsSQLite(db.GetDB()) && db.IsBusyError(err)), err
	}
	return after, paid, finished, nil
}
