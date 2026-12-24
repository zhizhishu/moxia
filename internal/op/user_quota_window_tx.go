package op

import (
	"fmt"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The policy row is locked by the caller. Both legacy and batch admissions
// use the same quota windows; wallet movements remain a separate decision.
func prepareQuotaWindows(tx *gorm.DB, input UserQuotaAdmission, p model.UserQuotaPolicy, now time.Time) ([]model.UserQuotaWindow, float64, error) {
	windows, err := userQuotaWindows(p, now)
	if err != nil {
		return nil, 0, err
	}
	reserve := 0.0
	if !input.KnownCost {
		reserve = userQuotaReserveDefault
	}
	for i := range windows {
		w := &windows[i]
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(w).Error; err != nil {
			return nil, 0, err
		}
		if err := tx.First(w, "user_id = ? AND period = ? AND start_at = ?", input.UserID, w.Period, w.StartAt).Error; err != nil {
			return nil, 0, err
		}
		cap, count := userQuotaLimits(p, w.Period)
		if count > 0 && input.Units > count-w.Accepted {
			return nil, 0, fmt.Errorf("%w: %s requests", ErrUserQuotaExceeded, w.Period)
		}
		if cap > 0 {
			available := cap - w.CostUsed - w.CostReserved
			if available <= userQuotaEpsilon || input.InitialCost > available+userQuotaEpsilon {
				return nil, 0, fmt.Errorf("%w: %s cost", ErrUserQuotaExceeded, w.Period)
			}
			if !input.KnownCost && reserve > available {
				reserve = available
			}
		}
	}
	return windows, reserve, nil
}

func newQuotaReceipt(input UserQuotaAdmission, p model.UserQuotaPolicy, now time.Time, windows []model.UserQuotaWindow, reserve float64) model.UserQuotaReceipt {
	return model.UserQuotaReceipt{
		SourceKey: input.SourceKey, SourceKind: input.SourceKind, UserID: input.UserID,
		RequestModel: input.RequestModel, PolicyRevision: p.Revision,
		AcceptedAt: now.Unix(), Units: input.Units, Cost: input.InitialCost,
		Reserved: reserve, Outcome: "accepted",
		FiveHourStart: windows[0].StartAt, WeekStart: windows[1].StartAt, MonthStart: windows[2].StartAt,
	}
}

func commitQuotaAdmission(tx *gorm.DB, r model.UserQuotaReceipt, windows []model.UserQuotaWindow) error {
	if err := tx.Create(&r).Error; err != nil {
		return err
	}
	for _, w := range windows {
		if err := tx.Model(&model.UserQuotaWindow{}).
			Where("user_id = ? AND period = ? AND start_at = ?", w.UserID, w.Period, w.StartAt).
			Updates(map[string]any{
				"cost_used":     w.CostUsed + r.Cost,
				"cost_reserved": w.CostReserved + r.Reserved,
				"accepted":      w.Accepted + r.Units,
			}).Error; err != nil {
			return err
		}
	}
	return nil
}

func closeQuotaWindows(tx *gorm.DB, receipt model.UserQuotaReceipt, targetCost float64, failedUnits int64, outcome string) error {
	userID, sourceKey, delta := receipt.UserID, receipt.SourceKey, targetCost-receipt.Cost
	for period, start := range userQuotaReceiptStarts(receipt) {
		var w model.UserQuotaWindow
		if err := tx.First(&w, "user_id = ? AND period = ? AND start_at = ?", userID, period, start).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.UserQuotaWindow{}).Where("user_id = ? AND period = ? AND start_at = ?", userID, period, start).
			Updates(map[string]any{
				"cost_used":       maxFloat(w.CostUsed+delta, 0),
				"cost_reserved":   maxFloat(w.CostReserved-receipt.Reserved, 0),
				"failed_accepted": w.FailedAccepted + failedUnits,
			}).Error; err != nil {
			return err
		}
	}
	return tx.Model(&model.UserQuotaReceipt{}).Where("source_key = ?", sourceKey).Updates(map[string]any{
		"cost": targetCost, "reserved": 0, "failed_units": failedUnits,
		"outcome": outcome, "settled_at": userQuotaNow().Unix(),
	}).Error
}
