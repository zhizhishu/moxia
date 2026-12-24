package op

import (
	"fmt"
	"math"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// Project a movement onto the wallet column's actual storage lattice. PostgreSQL
// REAL is binary32, SQLite REAL is binary64, and MySQL can use either depending
// on its REAL_AS_FLOAT mode. No dialect/name guess is the source of the receipt.
// The owner row is already locked. Every candidate is an absolute endpoint
// based on the SAME initial row, never an additional debit/refund. All attempts
// are inside the original transaction. A debit or refund cannot exceed its cap.
func batchMoveWalletTx(tx *gorm.DB, user model.User, bucket string, cap float64, debit bool) (model.User, float64, error) {
	col, from, sign := "balance", user.Balance, 1.0
	if bucket == UserBillingBucketMonthly {
		col, from, sign = "monthly_used", user.MonthlyUsed, -1
	}
	if debit {
		sign = -sign
	}
	if !userQuotaValidCost(cap) || math.IsNaN(from) || math.IsInf(from, 0) {
		return user, 0, fmt.Errorf("invalid wallet movement")
	}
	target := from + sign*cap
	if math.IsInf(target, 0) || math.IsNaN(target) {
		return user, 0, fmt.Errorf("wallet endpoint out of range")
	}
	if target == from {
		return user, 0, nil
	}
	candidate := target
	for attempt := 0; attempt < 3; attempt++ {
		if err := tx.Model(&model.User{}).Where("id = ?", user.ID).UpdateColumn(col, candidate).Error; err != nil {
			return user, 0, err
		}
		fresh, err := batchWalletUser(tx, user.ID)
		if err != nil {
			return user, 0, err
		}
		stored := fresh.Balance
		if bucket == UserBillingBucketMonthly {
			stored = fresh.MonthlyUsed
		}
		actual := sign * (stored - from)
		if !userQuotaValidCost(actual) {
			return user, 0, fmt.Errorf("wallet movement had the wrong direction")
		}
		if actual <= cap {
			return fresh, actual, nil
		}
		switch attempt {
		case 0:
			// One binary64 step toward the original wallet, unless the
			// DB already demonstrated a narrower conversion on this write.
			candidate = math.Nextafter(target, from)
			if stored != target && float64(float32(stored)) == stored {
				candidate = float64(math.Nextafter32(float32(stored), float32(from)))
			}
		case 1:
			candidate = float64(math.Nextafter32(float32(stored), float32(from)))
		}
		if sign*(candidate-from) < 0 {
			candidate = from
		}
	}
	return user, 0, fmt.Errorf("wallet column cannot represent a bounded movement")
}
