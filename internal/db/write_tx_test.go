package db

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func db22OpenSQLite(t *testing.T, dsn string) error {
	t.Helper()
	_ = closeReadDB()
	cfg := gorm.Config{Logger: logger.Discard, SkipDefaultTransaction: true, CreateBatchSize: 100}
	conn, err := initSQLite(dsn, &cfg)
	if err != nil {
		return err
	}
	db = conn
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	configurePool("sqlite", sqlDB)
	// Materialize the SQLite file without running one-shot global migrations so
	// package db_test's first-startup migration tests remain untouched.
	if err := db.Exec("PRAGMA user_version = 1").Error; err != nil {
		return err
	}
	return attachSQLiteReadPool(dsn, &cfg)
}

func db22OpenFile(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pool.db")
	prevDB, prevRead := db, readDB
	db, readDB = nil, nil
	t.Cleanup(func() {
		if err := Close(); err != nil {
			t.Error(err)
		}
		db, readDB = prevDB, prevRead
	})
	if err := db22OpenSQLite(t, path); err != nil {
		t.Fatal(err)
	}
}

func TestDB22ReadPoolAndReinit(t *testing.T) {
	db22OpenFile(t)
	writer, reader := GetDB(), GetReadDB()
	if reader == nil || writer == reader {
		t.Fatal("file database did not get an independent read pool")
	}
	oldRead, err := reader.DB()
	if err != nil {
		t.Fatal(err)
	}
	oldWrite, err := writer.DB()
	if err != nil {
		t.Fatal(err)
	}
	if oldRead.Stats().MaxOpenConnections != 16 || oldWrite.Stats().MaxOpenConnections != 16 {
		t.Fatal("unexpected SQLite pool limits")
	}
	for i, conn := range []*gorm.DB{writer, reader} {
		var readOnly, timeout int
		if err := conn.Raw("PRAGMA query_only").Scan(&readOnly).Error; err != nil || readOnly != i {
			t.Fatalf("pool %d query_only=%d: %v", i, readOnly, err)
		}
		if err := conn.Raw("PRAGMA busy_timeout").Scan(&timeout).Error; err != nil || timeout != SQLiteBusyTimeoutMs {
			t.Fatalf("pool %d busy_timeout=%d: %v", i, timeout, err)
		}
	}
	if err := writer.Exec("CREATE TABLE db22_w (n INTEGER NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{"CREATE TABLE db22_ro (n INTEGER)", "INSERT INTO db22_w VALUES (1)"} {
		if err := reader.Exec(sql).Error; err == nil {
			t.Fatalf("read pool accepted %s", sql)
		}
	}
	// Reopening ":memory:" closes the old read pool, not the caller's old writer.
	defer oldWrite.Close()
	if err := db22OpenSQLite(t, ":memory:"); err != nil {
		t.Fatal(err)
	}
	if GetReadDB() != GetDB() || oldRead.Ping() == nil {
		t.Fatal("stale file reader after memory reinitialization")
	}
	for _, uri := range []string{"", ":memory:", "file::memory:?cache=shared", "file:named?cache=shared&mode=memory"} {
		if isSQLiteFileDSN(uri) {
			t.Errorf("treated memory URI as a file: %q", uri)
		}
	}
}

func TestDB22NestedWritesUseOuterTransaction(t *testing.T) {
	db22OpenFile(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := GetDB().Exec("CREATE TABLE db22_nested (n INTEGER)").Error; err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("rollback")
	var expired context.Context
	err := WriteTx(ctx, func(tx *gorm.DB) error {
		held := tx.Statement.Context
		expired = held
		if err := WriteExec(held, func(conn *gorm.DB) error {
			return conn.Exec("INSERT INTO db22_nested VALUES (1)").Error
		}); err != nil {
			return err
		}
		if err := WriteTx(held, func(inner *gorm.DB) error {
			return WriteExec(inner.Statement.Context, func(conn *gorm.DB) error {
				return conn.Exec("INSERT INTO db22_nested VALUES (2)").Error
			})
		}); err != nil {
			return err
		}
		if err := WriteTx(held, func(inner *gorm.DB) error {
			if err := inner.Exec("INSERT INTO db22_nested VALUES (3)").Error; err != nil {
				return err
			}
			return rollback
		}); !errors.Is(err, rollback) {
			return fmt.Errorf("savepoint returned %v", err)
		}
		var n int64
		if err := tx.Table("db22_nested").Count(&n).Error; err != nil || n != 2 {
			return fmt.Errorf("savepoint count=%d, error=%v", n, err)
		}
		outside, stop := context.WithTimeout(ctx, 25*time.Millisecond)
		defer stop()
		if err := WriteExec(outside, func(*gorm.DB) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("original context incorrectly admitted: %v", err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var n int64
	if err := GetReadDB().Table("db22_nested").Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("outer rollback count=%d, error=%v", n, err)
	}
	if err := WriteExec(expired, func(*gorm.DB) error { return nil }); err == nil {
		t.Fatal("escaped callback context was accepted")
	}
}

func TestDB22ConcurrentReadersAndWriters(t *testing.T) {
	db22OpenFile(t)
	w := GetDB()
	for _, sql := range []string{"CREATE TABLE db22_counter (id INTEGER PRIMARY KEY, n INTEGER NOT NULL)", "INSERT INTO db22_counter VALUES (1, 0)"} {
		if err := w.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const writers, readers, rounds = 64, 32, 4
	start := make(chan struct{})
	errs := make(chan error, writers+readers)
	var wg sync.WaitGroup
	for i := 0; i < writers+readers; i++ {
		wg.Add(1)
		go func(write bool) {
			defer wg.Done()
			<-start
			for j := 0; j < rounds; j++ {
				var n int
				var err error
				if write {
					err = WriteTx(ctx, func(tx *gorm.DB) error {
						if err := tx.Raw("SELECT n FROM db22_counter WHERE id = 1").Scan(&n).Error; err != nil {
							return err
						}
						return tx.Exec("UPDATE db22_counter SET n = ? WHERE id = 1", n+1).Error
					})
				} else {
					err = GetReadDB().WithContext(ctx).Raw("SELECT n FROM db22_counter WHERE id = 1").Scan(&n).Error
				}
				if err != nil {
					errs <- err
					return
				}
			}
		}(i < writers)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("SQLITE_BUSY=%v: %v", IsBusyError(err), err)
	}
	var n int
	if err := GetReadDB().Raw("SELECT n FROM db22_counter WHERE id = 1").Scan(&n).Error; err != nil || n != writers*rounds {
		t.Fatalf("counter=%d want=%d: %v", n, writers*rounds, err)
	}
}

func TestDB22PostgresBodyChunkType(t *testing.T) {
	conn, err := gorm.Open(postgres.Open("host=localhost dbname=unused"), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := prepareBodyChunkSchema(conn); err != nil {
		t.Fatal(err)
	}
	stmt := &gorm.Statement{DB: conn.Session(&gorm.Session{})}
	if err := stmt.Parse(&model.RelayLogBodyChunk{}); err != nil {
		t.Fatal(err)
	}
	sql := conn.Migrator().FullDataTypeOf(stmt.Schema.LookUpField("Data")).SQL
	if !strings.EqualFold(sql, "bytea NOT NULL") {
		t.Fatalf("PostgreSQL payload type = %q", sql)
	}
}

type db22Code int

func (e db22Code) Error() string { return "driver error" }
func (e db22Code) Code() int     { return int(e) }

func TestDB22BusyRetries(t *testing.T) {
	if !IsBusyError(fmt.Errorf("wrapped: %w", db22Code(517))) || !IsBusyError(db22Code(262)) || IsBusyError(db22Code(19)) {
		t.Fatal("incorrect SQLite extended error classification")
	}
	n := 0
	err := RetryOnBusy(nil, 3, func() error {
		n++
		if n < 3 {
			return errors.New("database table is locked")
		}
		return nil
	})
	if err != nil || n != 3 {
		t.Fatalf("attempts=%d, err=%v", n, err)
	}
	n = 0
	err = RetryOnBusy(nil, 0, func() error { n++; return db22Code(5) })
	if !IsBusyError(err) || n != 1 {
		t.Fatalf("zero attempt limit: attempts=%d, err=%v", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	n = 0
	err = RetryOnBusy(ctx, 5, func() error { n++; cancel(); return db22Code(6) })
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("cancellation: attempts=%d, err=%v", n, err)
	}
}
