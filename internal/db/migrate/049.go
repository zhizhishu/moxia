package migrate

import (
	"strings"

	"gorm.io/gorm"
)

// EnsureLogMeter installs SQLite's derived capacity ledger after AutoMigrate.
// A recreated source table loses its triggers: discard all derived rows and
// restart the bounded backfill rather than trusting an old migration receipt.
func EnsureLogMeter(db *gorm.DB) error {
	if db.Dialector.Name() != "sqlite" {
		return nil
	}
	return runMigrationsWithRecord(db, []Migration{{Version: 49, AlwaysRun: true, Up: ensureLogMeter}})
}

var meterTables = []string{
	"mx_meter_state (id INTEGER PRIMARY KEY CHECK(id=1), token TEXT NOT NULL, main_end INTEGER, index_end INTEGER, hash_end TEXT, phase INTEGER NOT NULL DEFAULT 0, id_cursor INTEGER NOT NULL DEFAULT 0, hash_cursor TEXT, serial INTEGER NOT NULL DEFAULT 1, main_bytes INTEGER NOT NULL DEFAULT 0, index_bytes INTEGER NOT NULL DEFAULT 0, orphan_bytes INTEGER NOT NULL DEFAULT 0, chunk_bytes INTEGER NOT NULL DEFAULT 0, rows_n INTEGER NOT NULL DEFAULT 0)",
	"mx_meter_rows (id INTEGER PRIMARY KEY, main_bytes INTEGER NOT NULL, index_bytes INTEGER NOT NULL, orphan_bytes INTEGER NOT NULL, rows_n INTEGER NOT NULL)",
	"mx_meter_chunks (hash TEXT PRIMARY KEY, chunk_bytes INTEGER NOT NULL) WITHOUT ROWID",
	"mx_meter_dirty (id INTEGER PRIMARY KEY, mask INTEGER NOT NULL DEFAULT 3)",
	"mx_meter_cdirty (hash TEXT PRIMARY KEY) WITHOUT ROWID",
}

func ensureLogMeter(conn *gorm.DB) error {
	return conn.Transaction(func(tx *gorm.DB) error {
		var objects int
		if err := tx.Raw("SELECT COUNT(*) FROM sqlite_master WHERE (type='table' AND name IN ('mx_meter_state','mx_meter_rows','mx_meter_chunks','mx_meter_dirty','mx_meter_cdirty')) OR (type='trigger' AND name GLOB 'mx_meter_v1_[012]_[iud]')").Scan(&objects).Error; err != nil {
			return err
		}
		if objects == len(meterTables)+9 {
			var state int
			if err := tx.Raw("SELECT COUNT(*) FROM mx_meter_state WHERE id=1").Scan(&state).Error; err != nil || state == 1 {
				return err
			}
		}
		for _, ddl := range meterTables {
			name, _, _ := strings.Cut(ddl, " ")
			if err := tx.Exec("DROP TABLE IF EXISTS " + name).Error; err != nil {
				return err
			}
			if err := tx.Exec("CREATE TABLE " + ddl).Error; err != nil {
				return err
			}
		}
		if err := tx.Exec("INSERT INTO mx_meter_state(id,token,main_end,index_end,hash_end) SELECT 1,hex(randomblob(16)),(SELECT MAX(id) FROM relay_logs),(SELECT MAX(id) FROM relay_log_search),(SELECT MAX(hash) FROM relay_log_body_chunks)").Error; err != nil {
			return err
		}
		for i, table := range []string{"relay_logs", "relay_log_search", "relay_log_body_chunks"} {
			dirty, key := "mx_meter_dirty", "id"
			if i == 2 {
				dirty, key = "mx_meter_cdirty", "hash"
			}
			bit, bytes := "1", "main_bytes"
			if i == 1 {
				bit, bytes = "2", "index_bytes"
			}
			mark := func(ref string, when string) string {
				// WHERE NOT EXISTS also works inside outer INSERT OR REPLACE /
				// OR ABORT statements, whose conflict policy overrides a trigger's.
				value := ref + "." + key
				cols, vals := key, value
				addBit := ""
				if i != 2 {
					cols, vals = key+",mask", value+","+bit
					addBit = "UPDATE " + dirty + " SET mask=mask|" + bit + " WHERE " + key + "=" + value + " AND (mask&" + bit + ")=0" + when + "; "
				}
				return "INSERT INTO " + dirty + "(" + cols + ") SELECT " + vals + " WHERE NOT EXISTS (SELECT 1 FROM " + dirty + " WHERE " + key + "=" + value + ")" + when + "; " + addBit
			}
			for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
				name := "mx_meter_v1_" + string(rune('0'+i)) + "_" + strings.ToLower(event[:1])
				body := ""
				moved := ""
				if event == "UPDATE" {
					moved = " AND OLD." + key + "<>NEW." + key
				}
				if event != "INSERT" {
					body += mark("OLD", moved)
				}
				if event != "DELETE" {
					body += mark("NEW", "")
				}
				if event != "INSERT" {
					// If quotas are disabled and nobody reads capacity, inserts
					// followed by expiry must not leave an ever-growing key journal.
					// Keep the other table's dirty bit; do not make either source
					// table depend on the other's schema during an upgrade/drop.
					if i == 2 {
						body += "DELETE FROM mx_meter_cdirty WHERE hash=OLD.hash AND NOT EXISTS (SELECT 1 FROM mx_meter_chunks WHERE hash=OLD.hash)" + moved + "; "
					} else {
						absent := " AND NOT EXISTS (SELECT 1 FROM mx_meter_rows WHERE id=OLD.id AND " + bytes + ">0)" + moved
						body += "DELETE FROM mx_meter_dirty WHERE id=OLD.id AND mask=" + bit + absent + "; "
						body += "UPDATE mx_meter_dirty SET mask=mask-" + bit + " WHERE id=OLD.id AND mask=3" + absent + "; "
					}
				}
				if err := tx.Exec("DROP TRIGGER IF EXISTS " + name).Error; err != nil {
					return err
				}
				if err := tx.Exec("CREATE TRIGGER " + name + " AFTER " + event + " ON " + table + " BEGIN " + body + "END").Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}
