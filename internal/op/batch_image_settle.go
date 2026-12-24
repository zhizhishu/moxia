package op

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Historical metadata schema. New admissions never persist these keys.
const (
	BatchImageBillingBucketKey = "billing_bucket"
	BatchImageBillingWindowKey = "billing_window_start"
	BatchImageBillingHoldKey   = "billing_hold_requested"
	BatchImageBillingActualKey = "billing_hold_actual"
)

// BatchImageBillingMetadata 生成要并进 job.Metadata 的计费冻结字段。
//
// requested 是应扣额（只作审计），actual 是实扣额；两者不同时以 actual 为准，
// 因为余额被截零时实扣更小。没有扣费（不计费 / 管理员）时只留下应扣额以便对账。
func BatchImageBillingMetadata(charge UserBillingCharge, requested float64) map[string]string {
	meta := make(map[string]string, 4)
	if requested > 0 {
		meta[BatchImageBillingHoldKey] = formatBillingAmount(requested)
	}
	if charge.Bucket == "" {
		return meta
	}
	meta[BatchImageBillingBucketKey] = charge.Bucket
	meta[BatchImageBillingActualKey] = formatBillingAmount(charge.Amount)
	if charge.Bucket == UserBillingBucketMonthly && charge.WindowStart > 0 {
		meta[BatchImageBillingWindowKey] = strconv.FormatInt(charge.WindowStart, 10)
	}
	return meta
}

func formatBillingAmount(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// batchImageFrozenCharge 从任务行还原冻结的扣费结果。
// 第二个返回值为 false 表示这行没有冻结信息（加冻结之前的存量行），退款退回旧口径。
func batchImageFrozenCharge(job *model.BatchImageJob) (UserBillingCharge, bool) {
	if job == nil || len(job.Metadata) == 0 {
		return UserBillingCharge{}, false
	}
	bucket := strings.TrimSpace(job.Metadata[BatchImageBillingBucketKey])
	actualRaw := strings.TrimSpace(job.Metadata[BatchImageBillingActualKey])
	if bucket != UserBillingBucketBalance && bucket != UserBillingBucketMonthly {
		return UserBillingCharge{}, false
	}
	if actualRaw == "" {
		return UserBillingCharge{}, false
	}
	actual, err := strconv.ParseFloat(actualRaw, 64)
	if err != nil || actual <= 0 || math.IsNaN(actual) || math.IsInf(actual, 0) {
		return UserBillingCharge{}, false
	}
	charge := UserBillingCharge{Amount: actual, Bucket: bucket}
	if raw := strings.TrimSpace(job.Metadata[BatchImageBillingWindowKey]); raw != "" {
		if window, err := strconv.ParseInt(raw, 10, 64); err == nil && window > 0 {
			charge.WindowStart = window
		}
	}
	return charge, true
}

// userRefundFrozenTx 把退款写回冻结的桶（事务内），返回刷新后的钱列与「是否退回余额」。
//
// 用户已被删除时返回 (nil, false, nil)：没有人能收这笔钱，但**不能**让结算永远失败
// （那会让补账扫描每轮都撞同一条毒行）。
func userRefundFrozenTx(tx *gorm.DB, userID int, amount float64, charge UserBillingCharge) (*model.User, bool, error) {
	var current model.User
	if err := batchImageUserMoney(tx, userID, &current); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.Warnf("batch image: refund %.6f skipped, user %d no longer exists", amount, userID)
			return nil, false, nil
		}
		return nil, false, err
	}
	toMonthly := charge.Bucket == UserBillingBucketMonthly &&
		charge.WindowStart > time.Now().Unix() && current.MonthlyResetAt == charge.WindowStart && userMonthlyActive(current)
	column, expr := "balance", gorm.Expr("balance + ?", amount)
	if toMonthly {
		column = "monthly_used"
		expr = gorm.Expr("CASE WHEN monthly_used >= ? THEN monthly_used - ? ELSE 0 END", amount, amount)
	}
	if err := tx.Model(&model.User{}).Where("id = ?", userID).Update(column, expr).Error; err != nil {
		return nil, false, err
	}
	var fresh model.User
	if err := batchImageUserMoney(tx, userID, &fresh); err != nil {
		return nil, false, err
	}
	return &fresh, charge.Bucket == UserBillingBucketMonthly && !toMonthly, nil
}

// batchImageUserMoney 读一次用户的钱列（事务内）。
// 与 userBillingReadMoney 同一个读口径，多带 role：管理员不记账，事务内要能判。
func batchImageUserMoney(tx *gorm.DB, userID int, user *model.User) error {
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "role", "balance", "monthly_used", "monthly_reset_at", "monthly_limit", "monthly_expire_at").
		Where("id = ?", userID).
		Take(user).Error
}
