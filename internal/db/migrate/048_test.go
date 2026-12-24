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

// Opt-in ports select disposable loopback fixtures, never an application DSN.
func Test048RollbackColumnsAndDurableDeleteFence(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { run048Fixture(t, new026DB(t)) })
	for _, dialect := range []string{"mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			key := map[string]string{"mysql": "MOXIA_MX13_MYSQL_PORT", "postgres": "MOXIA_MX13_POSTGRES_PORT"}[dialect]
			raw := os.Getenv(key)
			if raw == "" {
				t.Skip("requires an empty mx13_048_test fixture and " + key)
			}
			port, err := strconv.ParseUint(raw, 10, 16)
			if err != nil || port == 0 {
				t.Fatal("invalid fixture port")
			}
			var driver gorm.Dialector
			if dialect == "mysql" {
				driver = mysql.Open(fmt.Sprintf("mx13fixture:mx13fixture@tcp(127.0.0.1:%d)/mx13_048_test?parseTime=true", port))
			} else {
				driver = postgres.Open(fmt.Sprintf("host=127.0.0.1 port=%d user=mx13fixture password=mx13fixture dbname=mx13_048_test sslmode=disable", port))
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
				t.Fatalf("requires a fresh empty fixture, tables=%d err=%v", len(tables), err)
			}
			run048Fixture(t, conn)
		})
	}
}

func run048Fixture(t *testing.T, conn *gorm.DB) {
	t.Helper()
	if err := conn.Exec("CREATE TABLE batch_image_jobs (id INTEGER PRIMARY KEY, settled_at BIGINT, hold_amount DOUBLE PRECISION, wallet_settled_at BIGINT, wallet_hold DOUBLE PRECISION, settlement_receipt VARCHAR(96), refund_owed_amount DOUBLE PRECISION)").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("INSERT INTO batch_image_jobs (id,settled_at,hold_amount,refund_owed_amount) VALUES (1,33,12,0),(2,0,7,0)").Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := EnsureBatchWalletFence(conn); err != nil {
			t.Fatal(err)
		}
	}
	var old model.BatchImageJob
	if err := conn.First(&old, 1).Error; err != nil || old.SettledAt != 33 || old.HoldAmount != 12 || old.OldClaim != -1 || old.OldHold != 0 {
		t.Fatalf("claim/quote lost on adoption or re-run: %+v %v", old, err)
	}
	if err := conn.Exec("DELETE FROM batch_image_jobs WHERE id = 1").Error; err == nil {
		t.Fatal("writer erased a historical ambiguous claim")
	}
	if err := conn.Exec("UPDATE batch_image_jobs SET settlement_receipt = 'fixture', refund_owed_amount = 2 WHERE id = 1").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("DELETE FROM batch_image_jobs WHERE id = 1").Error; err == nil {
		t.Fatal("writer erased a debt")
	}
	if err := conn.Exec("UPDATE batch_image_jobs SET refund_owed_amount = 0 WHERE id = 1").Error; err != nil {
		t.Fatal(err)
	}
	if res := conn.Exec("DELETE FROM batch_image_jobs WHERE id = 1"); res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("fully cleared row should be deletable: %+v", res)
	}
}
