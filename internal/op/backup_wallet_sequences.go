package op

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// SQLite and MySQL advance generated IDs when an explicit high ID is inserted.
// PostgreSQL serial/identity sequences do not. Use transactional RESTART, not
// setval (which survives a rollback), and never wind an existing sequence back.
func syncWalletBackupSequences(tx *gorm.DB, res *model.DBImportResult) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	for _, table := range []string{"users", "channels", "channel_keys", "api_keys", "batch_image_jobs", "batch_image_items", "user_balance_logs"} {
		if res.RowsAffected[table] == 0 {
			continue
		}
		// All table identifiers in this function are constants above. The
		// sequence name is quoted by PostgreSQL itself, never taken from JSON.
		if err := tx.Exec("LOCK TABLE " + table + " IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
			return err
		}
		var seq string
		if err := tx.Raw("SELECT COALESCE(pg_get_serial_sequence(?, 'id'), '')", table).Scan(&seq).Error; err != nil {
			return err
		}
		if seq == "" {
			continue
		}
		var advance struct {
			Maximum int64
			Last    int64
			Called  bool
		}
		if err := tx.Raw("SELECT (SELECT MAX(id) FROM " + table + ") AS maximum, last_value AS last, is_called AS called FROM " + seq).
			Scan(&advance).Error; err != nil {
			return err
		}
		if advance.Maximum < advance.Last || (advance.Maximum == advance.Last && advance.Called) {
			continue
		}
		if advance.Maximum == 1<<63-1 {
			return fmt.Errorf("no generated IDs remain in %s", table)
		}
		if err := tx.Exec(fmt.Sprintf("ALTER SEQUENCE %s RESTART WITH %d", seq, advance.Maximum+1)).Error; err != nil {
			return err
		}
	}
	return nil
}
