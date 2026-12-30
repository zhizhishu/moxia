package op

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type backupActorKey struct{}

// HTTP callers bind the authenticated login; import rechecks and locks the
// primary principal after upload, inside the transaction that changes the site.
func WithBackupActor(ctx context.Context, uid int) context.Context {
	return context.WithValue(ctx, backupActorKey{}, uid)
}

func checkBackupWriter(tx *gorm.DB) error {
	uid, bound := tx.Statement.Context.Value(backupActorKey{}).(int)
	if !bound {
		return nil // trusted internal caller, not an HTTP auth mechanism
	}
	user, err := batchWalletUser(tx, uid)
	if err != nil || !user.IsActive() || !user.IsAdmin() {
		return fmt.Errorf("administrator login required")
	}
	return nil
}

func exportWalletRows[M, B any](tx *gorm.DB, dst *[]B, convert func(M) B) error {
	var rows []M
	if err := tx.Find(&rows).Error; err != nil {
		return err
	}
	*dst = make([]B, 0, len(rows))
	for _, row := range rows {
		*dst = append(*dst, convert(row))
	}
	return nil
}

func exportWalletTables(tx *gorm.DB, dump *model.DBDump) error {
	// Skip the public balance-history projection: both raw and authoritative
	// columns must survive. Do not log SQL containing task prompts or images.
	tx = tx.Session(&gorm.Session{SkipHooks: true, Logger: logger.Discard})
	w := &model.WalletBackup{}
	if err := exportWalletRows(tx, &w.Jobs, func(v model.BatchImageJob) model.BackupBatchImageJob {
		v.OldHold, v.OldClaim = 0, 0 // physical compatibility sentinels are not recovery data
		return model.BackupBatchImageJob(v)
	}); err != nil {
		return err
	}
	if err := exportWalletRows(tx, &w.Items, func(v model.BatchImageItem) model.BackupBatchImageItem {
		return model.BackupBatchImageItem(v)
	}); err != nil {
		return err
	}
	if err := exportWalletRows(tx, &w.Ledger, func(v model.UserBalanceLog) model.BackupUserBalanceLog {
		return model.BackupUserBalanceLog(v)
	}); err != nil {
		return err
	}
	if err := exportWalletRows(tx, &w.Policies, func(v model.UserQuotaPolicy) model.BackupUserQuotaPolicy {
		return model.BackupUserQuotaPolicy(v)
	}); err != nil {
		return err
	}
	if err := exportWalletRows(tx, &w.Windows, func(v model.UserQuotaWindow) model.BackupUserQuotaWindow {
		return model.BackupUserQuotaWindow(v)
	}); err != nil {
		return err
	}
	if err := exportWalletRows(tx, &w.Receipts, func(v model.UserQuotaReceipt) model.BackupUserQuotaReceipt {
		return model.BackupUserQuotaReceipt(v)
	}); err != nil {
		return err
	}
	if err := exportBatchKeyBalances(tx, dump, w); err != nil {
		return err
	}
	dump.Wallet = w
	return nil
}

func restoreWalletRows[M, B any](tx *gorm.DB, res *model.DBImportResult, table string, rows []B,
	convert func(B) M, key func(M) map[string]any) error {
	var inserted int64
	for _, v := range rows {
		row := convert(v)
		var present M
		q := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(key(row)).Take(&present)
		switch {
		case q.Error == nil:
			if !reflect.DeepEqual(row, present) {
				return fmt.Errorf("conflicting recovery row in %s", table)
			}
		case errors.Is(q.Error, gorm.ErrRecordNotFound):
			if err := tx.Create(&row).Error; err != nil {
				return fmt.Errorf("cannot restore recovery row in %s", table)
			}
			var stored M
			if err := tx.Where(key(row)).Take(&stored).Error; err != nil || !reflect.DeepEqual(convert(v), stored) {
				return fmt.Errorf("destination cannot preserve recovery row in %s exactly", table)
			}
			inserted++
		default:
			return fmt.Errorf("cannot inspect recovery row in %s", table)
		}
	}
	res.RowsAffected[table] = inserted
	return nil
}

func importWalletTables(tx *gorm.DB, dump *model.DBDump, res *model.DBImportResult) error {
	if dump.Version < 4 {
		if dump.Wallet != nil {
			return fmt.Errorf("wallet recovery requires backup version 4")
		}
		return nil
	}
	w := dump.Wallet
	if w == nil || w.Jobs == nil || w.Items == nil || w.Ledger == nil || w.Policies == nil || w.Windows == nil || w.Receipts == nil {
		return fmt.Errorf("incomplete wallet backup")
	}
	tx = tx.Session(&gorm.Session{SkipHooks: true, Logger: logger.Discard})
	if err := checkWalletGraph(tx, dump); err != nil {
		return err
	}
	if err := restoreWalletRows(tx, res, "batch_image_jobs", w.Jobs,
		func(v model.BackupBatchImageJob) model.BatchImageJob {
			v.OldHold, v.OldClaim = 0, -1
			return model.BatchImageJob(v)
		},
		func(v model.BatchImageJob) map[string]any { return map[string]any{"id": v.ID} }); err != nil {
		return err
	}
	if err := restoreWalletRows(tx, res, "batch_image_items", w.Items,
		func(v model.BackupBatchImageItem) model.BatchImageItem { return model.BatchImageItem(v) },
		func(v model.BatchImageItem) map[string]any { return map[string]any{"id": v.ID} }); err != nil {
		return err
	}
	if err := restoreWalletRows(tx, res, "user_balance_logs", w.Ledger,
		func(v model.BackupUserBalanceLog) model.UserBalanceLog { return model.UserBalanceLog(v) },
		func(v model.UserBalanceLog) map[string]any { return map[string]any{"id": v.ID} }); err != nil {
		return err
	}
	if err := restoreWalletRows(tx, res, "user_quota_policies", w.Policies,
		func(v model.BackupUserQuotaPolicy) model.UserQuotaPolicy { return model.UserQuotaPolicy(v) },
		func(v model.UserQuotaPolicy) map[string]any { return map[string]any{"user_id": v.UserID} }); err != nil {
		return err
	}
	if err := restoreWalletRows(tx, res, "user_quota_windows", w.Windows,
		func(v model.BackupUserQuotaWindow) model.UserQuotaWindow { return model.UserQuotaWindow(v) },
		func(v model.UserQuotaWindow) map[string]any {
			return map[string]any{"user_id": v.UserID, "period": v.Period, "start_at": v.StartAt}
		}); err != nil {
		return err
	}
	if err := restoreWalletRows(tx, res, "user_quota_receipts", w.Receipts,
		func(v model.BackupUserQuotaReceipt) model.UserQuotaReceipt { return model.UserQuotaReceipt(v) },
		func(v model.UserQuotaReceipt) map[string]any { return map[string]any{"source_key": v.SourceKey} }); err != nil {
		return err
	}
	if err := restoreBatchKeyBalances(tx, dump); err != nil {
		return err
	}
	return syncWalletBackupSequences(tx, res)
}
