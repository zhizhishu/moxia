package migrate

import (
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{Version: 47, Up: migrateBatchWallet})
}

// Nullable receipt keys allow any number of historical/manual rows on all
// three dialects. No filtered index, generated column or metadata backfill.
func migrateBatchWallet(db *gorm.DB) error {
	m := db.Migrator()
	for _, table := range []struct {
		row     any
		columns []string
		indexes []string
	}{
		{&model.BatchImageJob{}, []string{"QuotedHold", "ActualDebit", "BillingBucket", "BillingWindowEnd", "RefundedAmount", "RefundOwedAmount", "ChargeReceipt", "SettlementReceipt"}, []string{"ux_batch_charge", "ux_batch_settle"}},
		{&model.UserBalanceLog{}, []string{"TaskID", "ReceiptID", "SystemBefore", "SystemAfter", "SystemDelta"}, []string{"ux_balance_receipt"}},
	} {
		if !m.HasTable(table.row) {
			if err := m.CreateTable(table.row); err != nil {
				return err
			}
		}
		for _, name := range table.columns {
			if !m.HasColumn(table.row, name) {
				if err := m.AddColumn(table.row, name); err != nil {
					return err
				}
			}
		}
		for _, name := range table.indexes {
			if !m.HasIndex(table.row, name) {
				if err := m.CreateIndex(table.row, name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
