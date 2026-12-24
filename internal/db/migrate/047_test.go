package migrate

import (
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// MySQL and PostgreSQL use the same behavioral assertions as SQLite, not SQL
// string snapshots. Opt-in ports point only to disposable loopback services
// with a dedicated empty database and fixed, synthetic fixture credentials.
func Test047LegacyRowsAndUniqueActions(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { run047Fixture(t, new026DB(t)) })
	for _, dialect := range []string{"mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			key := map[string]string{"mysql": "MOXIA_MX6_TEST_MYSQL_PORT", "postgres": "MOXIA_MX6_TEST_POSTGRES_PORT"}[dialect]
			raw := os.Getenv(key)
			if raw == "" {
				t.Skip("set " + key + " for the empty disposable mx6_047_test fixture")
			}
			port, err := strconv.ParseUint(raw, 10, 16)
			if err != nil || port == 0 {
				t.Fatal("invalid fixture port")
			}
			var driver gorm.Dialector
			if dialect == "mysql" {
				driver = mysql.Open(fmt.Sprintf("mx6fixture:mx6fixture@tcp(127.0.0.1:%d)/mx6_047_test?parseTime=true", port))
			} else {
				driver = postgres.Open(fmt.Sprintf("host=127.0.0.1 port=%d user=mx6fixture password=mx6fixture dbname=mx6_047_test sslmode=disable", port))
			}
			conn, err := gorm.Open(driver, &gorm.Config{Logger: logger.Discard})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := conn.DB()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sqlDB.Close() })
			tables, err := conn.Migrator().GetTables()
			if err != nil || len(tables) != 0 {
				t.Fatalf("requires a fresh empty fixture database; tables=%d err=%v", len(tables), err)
			}
			run047Fixture(t, conn)
		})
	}
}

func run047Fixture(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, sql := range []string{
		"CREATE TABLE batch_image_jobs (id INTEGER PRIMARY KEY, metadata TEXT, settled_at BIGINT)",
		"CREATE TABLE user_balance_logs (id INTEGER PRIMARY KEY, mode VARCHAR(16))",
		"INSERT INTO batch_image_jobs (id,metadata,settled_at) VALUES (1,'old-json',0),(2,'settled',23)",
		"INSERT INTO user_balance_logs (id,mode) VALUES (1,'add'),(2,'set')",
	} {
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a previous MySQL DDL interruption after its first column.
	if err := db.Migrator().AddColumn(&model.BatchImageJob{}, "ActualDebit"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateBatchWallet(db); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"QuotedHold", "ActualDebit", "BillingBucket", "BillingWindowEnd", "RefundedAmount", "RefundOwedAmount", "ChargeReceipt", "SettlementReceipt"} {
		if !db.Migrator().HasColumn(&model.BatchImageJob{}, key) {
			t.Fatalf("missing job column %s", key)
		}
	}
	for _, key := range []string{"TaskID", "ReceiptID", "SystemBefore", "SystemAfter", "SystemDelta"} {
		if !db.Migrator().HasColumn(&model.UserBalanceLog{}, key) {
			t.Fatalf("missing ledger column %s", key)
		}
	}
	for _, pair := range []struct {
		sql string
		n   int64
	}{
		{"SELECT COUNT(*) FROM batch_image_jobs WHERE charge_receipt IS NULL AND settlement_receipt IS NULL AND ((id=1 AND metadata='old-json' AND settled_at=0) OR (id=2 AND metadata='settled' AND settled_at=23))", 2},
		{"SELECT COUNT(*) FROM user_balance_logs WHERE receipt_id IS NULL AND mode IN ('add','set')", 2},
	} {
		var count int64
		if err := db.Raw(pair.sql).Scan(&count).Error; err != nil || count != pair.n {
			t.Fatalf("history changed: count=%d err=%v", count, err)
		}
	}
	for _, target := range []struct{ table, col string }{
		{"batch_image_jobs", "charge_receipt"}, {"batch_image_jobs", "settlement_receipt"}, {"user_balance_logs", "receipt_id"},
	} {
		set := func(id int) error {
			return db.Table(target.table).Where("id = ?", id).UpdateColumn(target.col, "unique-fixture-action").Error
		}
		if err := set(1); err != nil {
			t.Fatal(err)
		}
		if err := set(2); err == nil {
			t.Fatalf("%s.%s accepts duplicate non-null actions", target.table, target.col)
		}
	}
}
