package migrate

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func open050DB(t *testing.T, path string) *gorm.DB {
	t.Helper()
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestMigration050IdempotentAcrossRestart(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "migration050.db")
		for attempt := 0; attempt < 2; attempt++ {
			db := open050DB(t, path)
			for _, statement := range []string{
				"CREATE TABLE IF NOT EXISTS channels (id INTEGER PRIMARY KEY, name TEXT NOT NULL)",
				"CREATE TABLE IF NOT EXISTS channel_keys (id INTEGER PRIMARY KEY, channel_id INTEGER)",
				"CREATE TABLE IF NOT EXISTS response_sessions (response_id_hash TEXT PRIMARY KEY)",
			} {
				if err := db.Exec(statement).Error; err != nil {
					t.Fatal(err)
				}
			}
			if attempt == 0 {
				if err := db.Exec("INSERT INTO channels (id, name) VALUES (1, 'legacy')").Error; err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := migrateChannelRevisionAndCredentialGeneration(db); err != nil {
					t.Fatalf("attempt %d migration 050: %v", attempt, err)
				}
			}
			assert050Columns(t, db)
			var row model.Channel
			if err := db.First(&row, 1).Error; err != nil {
				t.Fatal(err)
			}
			if row.ConfigRevision != 0 || row.CredentialGeneration != 0 {
				t.Fatalf("legacy row must stay at unknown 0/0, got %d/%d", row.ConfigRevision, row.CredentialGeneration)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			_ = sqlDB.Close()
		}
	})

	// MySQL/PostgreSQL use the same behavioral assertion, not SQL string snapshots.
	// Opt-in ports point only to disposable loopback services with a dedicated empty DB.
	for _, dialect := range []string{"mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			key := map[string]string{"mysql": "MOXIA_MX6_TEST_MYSQL_PORT", "postgres": "MOXIA_MX6_TEST_POSTGRES_PORT"}[dialect]
			raw := os.Getenv(key)
			if raw == "" {
				t.Skip("set " + key + " for the empty disposable mx6_050_test fixture")
			}
			port, err := strconv.ParseUint(raw, 10, 16)
			if err != nil || port == 0 {
				t.Fatal("invalid fixture port")
			}
			var driver gorm.Dialector
			if dialect == "mysql" {
				driver = mysql.Open(fmt.Sprintf("mx6fixture:mx6fixture@tcp(127.0.0.1:%d)/mx6_050_test?parseTime=true", port))
			} else {
				driver = postgres.Open(fmt.Sprintf("host=127.0.0.1 port=%d user=mx6fixture password=mx6fixture dbname=mx6_050_test sslmode=disable", port))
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
			for range 2 {
				if err := migrateChannelRevisionAndCredentialGeneration(conn); err != nil {
					t.Fatalf("migration 050 restart: %v", err)
				}
				assert050Columns(t, conn)
			}
		})
	}
}

func assert050Columns(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, table := range []struct {
		row     any
		columns []string
	}{
		{&model.Channel{}, []string{"ConfigRevision", "CredentialGeneration"}},
		{&model.ChannelKey{}, []string{"CredentialGeneration"}},
		{&model.ResponseSession{}, []string{"CredentialGeneration"}},
	} {
		for _, col := range table.columns {
			if !db.Migrator().HasColumn(table.row, col) {
				t.Fatalf("missing column %s", col)
			}
		}
	}
}
