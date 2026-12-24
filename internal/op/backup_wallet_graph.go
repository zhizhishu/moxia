package op

import (
	"errors"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type walletWindowKey struct {
	user   int
	period string
	start  int64
}

// Validate references before adding financial records. Archived ledgers and
// quota receipts may outlive a deleted job/owner; never attach an orphan to a
// different existing owner merely because an integer ID happens to match.
func checkWalletGraph(tx *gorm.DB, dump *model.DBDump) error {
	w := dump.Wallet
	owners := map[int]bool{}
	jobs := map[string]model.BackupBatchImageJob{}
	children := map[string]int{}
	childIDs := map[int64]bool{}
	childKeys := map[[2]string]bool{}
	ledger := map[string]model.BackupUserBalanceLog{}
	policies := map[int]bool{}
	windows := map[walletWindowKey]bool{}
	for _, j := range w.Jobs {
		if j.ID <= 0 || j.BatchID == "" || jobs[j.BatchID].ID != 0 {
			return fmt.Errorf("invalid batch identity in recovery")
		}
		jobs[j.BatchID], owners[j.OwnerUserID] = j, true
	}
	for _, i := range w.Items {
		key := [2]string{i.BatchID, i.CustomID}
		if i.ID <= 0 || childIDs[i.ID] || childKeys[key] || jobs[i.BatchID].ID == 0 || (i.BillableUnits != nil && (*i.BillableUnits < 0 || *i.BillableUnits > i.ImageCount)) {
			return fmt.Errorf("invalid batch item in recovery")
		}
		childIDs[i.ID], childKeys[key] = true, true
		children[i.BatchID]++
	}
	for _, l := range w.Ledger {
		if l.ID <= 0 || l.UserID <= 0 {
			return fmt.Errorf("invalid ledger identity in recovery")
		}
		owners[l.UserID] = true
		if l.ReceiptID == nil {
			continue
		}
		id := *l.ReceiptID
		if id != batchActionID(l.TaskID, l.Mode) || ledger[id].ID != 0 ||
			l.SystemBefore == nil || l.SystemAfter == nil || l.SystemDelta == nil {
			return fmt.Errorf("invalid system ledger receipt in recovery")
		}
		if j := jobs[l.TaskID]; j.ID != 0 && j.OwnerUserID != l.UserID {
			return fmt.Errorf("batch ledger owner mismatch in recovery")
		}
		ledger[id] = l
	}
	for _, j := range w.Jobs {
		if j.ChargeReceipt == nil {
			continue // do not impose new receipt rules on pre-047 history
		}
		if *j.ChargeReceipt != batchActionID(j.BatchID, "charge") || children[j.BatchID] != j.ItemCount ||
			!userQuotaValidCost(j.ActualDebit) || !userQuotaValidCost(j.RefundedAmount) || !userQuotaValidCost(j.RefundOwedAmount) ||
			((j.SettlementReceipt == nil) != (j.SettledAt == 0)) {
			return fmt.Errorf("incomplete funded batch in recovery")
		}
		if j.SettlementReceipt != nil && *j.SettlementReceipt != batchActionID(j.BatchID, "settle") {
			return fmt.Errorf("invalid settlement receipt in recovery")
		}
		for mode, amount := range map[string]float64{"charge": -j.ActualDebit, "refund": j.RefundedAmount} {
			l := ledger[batchActionID(j.BatchID, mode)]
			if (amount == 0 && l.ID != 0) || (amount != 0 && (l.SystemDelta == nil || *l.SystemDelta != amount)) {
				return fmt.Errorf("batch amount disagrees with system ledger")
			}
		}
	}
	for _, p := range w.Policies {
		if p.UserID <= 0 || policies[p.UserID] {
			return fmt.Errorf("invalid quota policy in recovery")
		}
		policies[p.UserID], owners[p.UserID] = true, true
	}
	for _, win := range w.Windows {
		key := walletWindowKey{win.UserID, win.Period, win.StartAt}
		if !policies[win.UserID] || windows[key] {
			return fmt.Errorf("invalid quota window in recovery")
		}
		windows[key] = true
	}
	for _, r := range w.Receipts {
		if r.SourceKey == "" || !policies[r.UserID] {
			return fmt.Errorf("invalid quota receipt in recovery")
		}
		for period, start := range userQuotaReceiptStarts(model.UserQuotaReceipt(r)) {
			if !windows[walletWindowKey{r.UserID, period, start}] {
				return fmt.Errorf("missing quota window in recovery")
			}
		}
		if r.SourceKind == "batch" {
			if !strings.HasPrefix(r.SourceKey, "batch:") {
				return fmt.Errorf("invalid batch quota source")
			}
			if j, ok := jobs[strings.TrimPrefix(r.SourceKey, "batch:")]; ok {
				if j.OwnerUserID != r.UserID || int64(j.ItemCount) != r.Units || ((j.SettledAt == 0) != (r.SettledAt == 0)) {
					return fmt.Errorf("batch and quota receipt disagree")
				}
			} else if r.SettledAt == 0 {
				return fmt.Errorf("pending quota receipt has no batch")
			}
		}
	}
	users := map[int]model.User{}
	for _, u := range dump.Users {
		users[u.ID] = u
	}
	for uid := range owners {
		if uid <= 0 {
			continue
		}
		var current model.User
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, uid).Error
		u, exists := users[uid]
		if !exists && errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil || !exists || u.Username != current.Username || u.Role != current.Role || u.Status != current.Status ||
			u.Balance != current.Balance || u.MonthlyUsed != current.MonthlyUsed || u.MonthlyLimit != current.MonthlyLimit ||
			u.MonthlyResetAt != current.MonthlyResetAt || u.MonthlyExpireAt != current.MonthlyExpireAt {
			return fmt.Errorf("wallet owner or balance conflicts with recovery snapshot")
		}
	}
	return checkWalletRoutes(tx, dump)
}
