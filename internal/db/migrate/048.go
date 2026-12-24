package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

// EnsureBatchWalletFence runs after AutoMigrate on every startup. A rollback
// writer may have created new legacy rows since the previous upgrade. Never
// infer the old charge, refund, or wallet from its nominal hold or claim.
func EnsureBatchWalletFence(db *gorm.DB) error {
	return runMigrationsWithRecord(db, []Migration{{Version: 48, AlwaysRun: true, Up: adoptBatchWalletRows}})
}

func adoptBatchWalletRows(db *gorm.DB) error {
	// The old delete is a transaction: deleting children first is rolled back
	// when this parent guard raises an error, independent of foreign_key mode.
	const guard = "OLD.settled_at = -1 AND (OLD.settlement_receipt IS NULL OR COALESCE(OLD.refund_owed_amount, 0) <> 0)"
	const name = "moxia_batch_wallet_no_delete"
	switch db.Dialector.Name() {
	case "sqlite":
		if err := db.Exec("CREATE TRIGGER IF NOT EXISTS " + name + " BEFORE DELETE ON batch_image_jobs WHEN " + guard +
			" BEGIN SELECT RAISE(ABORT, 'unresolved batch wallet'); END").Error; err != nil {
			return err
		}
	case "postgres":
		if err := db.Exec("CREATE OR REPLACE FUNCTION moxia_guard_batch_wallet() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF " +
			guard + " THEN RAISE EXCEPTION 'unresolved batch wallet'; END IF; RETURN OLD; END; $$").Error; err != nil {
			return err
		}
		if err := db.Exec("DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = 'batch_image_jobs'::regclass AND tgname = '" + name +
			"') THEN CREATE TRIGGER " + name + " BEFORE DELETE ON batch_image_jobs FOR EACH ROW EXECUTE FUNCTION moxia_guard_batch_wallet(); END IF; END; $$").Error; err != nil {
			return err
		}
	case "mysql":
		var count int64
		if err := db.Raw("SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema = DATABASE() AND trigger_name = ? AND event_object_table = 'batch_image_jobs'", name).Scan(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			if err := db.Exec("CREATE TRIGGER " + name + " BEFORE DELETE ON batch_image_jobs FOR EACH ROW BEGIN IF " + guard +
				" THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'unresolved batch wallet'; END IF; END").Error; err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported batch wallet dialect: %s", db.Dialector.Name())
	}
	// Copy before clearing: MySQL evaluates single-table assignments left to
	// right. A single UPDATE makes adoption atomic and restart-idempotent.
	return db.Exec("UPDATE batch_image_jobs SET wallet_hold = COALESCE(hold_amount, 0), wallet_settled_at = COALESCE(settled_at, 0), hold_amount = 0, settled_at = -1 WHERE settled_at IS NULL OR settled_at <> -1").Error
}
