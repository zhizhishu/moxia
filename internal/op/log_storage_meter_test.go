package op

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func newMeterFixture(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "meter.sqlite")
	if err := db.InitDB("sqlite", path, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	})
	return path
}

func meterSQL(t testing.TB, sql string, args ...any) {
	t.Helper()
	if err := db.GetDB().Exec(sql, args...).Error; err != nil {
		t.Fatal(err)
	}
}

func checkMeterOracle(t *testing.T) relayLogStorageMeasurement {
	t.Helper()
	ctx, conn := context.Background(), db.GetReadDB()
	got, err := relayLogMeasureForCache(ctx, conn, nil, true)
	if err != nil || got.MeterSerial < 1 {
		t.Fatalf("incremental: %+v %v", got, err)
	}
	want, err := relayLogMeasureStorage(ctx, conn, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	want.MeterSerial = got.MeterSerial
	want.MeterToken = got.MeterToken
	if got != want {
		t.Fatalf("ledger=%+v scan=%+v", got, want)
	}
	return got
}

func TestStorageMeterLifecycleMatchesOracle(t *testing.T) {
	newMeterFixture(t)
	ctx := context.Background()
	checkMeterOracle(t)
	meterSQL(t, "INSERT INTO relay_log_search(id,error) VALUES(7,?)", "孤儿\x00🙂")
	m := checkMeterOracle(t)
	if m.Rows != 0 || m.OrphanBytes != 256+int64(len("孤儿\x00🙂")) {
		t.Fatal(m)
	}
	// Projection first, then main; shared payloads are counted once, never per ref.
	meterSQL(t, "INSERT INTO relay_logs(id,user_id,request_content) VALUES(7,1,?),(3,2,NULL)", "主\x00🙂")
	meterSQL(t, "INSERT INTO relay_log_body_chunks(hash,data,stored_size) VALUES('shared',x'1234',2)")
	meterSQL(t, "INSERT INTO relay_log_body_refs(log_id,hash) VALUES(7,'shared'),(3,'shared')")
	m = checkMeterOracle(t)
	if m.OrphanBytes != 0 || m.ChunkBytes != 130 || m.Rows != 2 {
		t.Fatal(m)
	}
	abort := errors.New("synthetic rollback")
	if err := db.GetDB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE relay_logs SET request_content='rollback' WHERE id=3").Error; err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if after := checkMeterOracle(t); after != m {
		t.Fatalf("rolled-back write dirtied the ledger: %+v %+v", after, m)
	}
	meterSQL(t, "UPDATE relay_logs SET id=9,request_content='manifest' WHERE id=7")
	meterSQL(t, "UPDATE relay_log_body_chunks SET stored_size=1,data=x'12' WHERE hash='shared'")
	meterSQL(t, "INSERT OR REPLACE INTO relay_log_search(id,error) VALUES(7,'replaced')")
	if after := checkMeterOracle(t); after.OrphanBytes != 264 || after.ChunkBytes != 129 {
		t.Fatal(after)
	}
	// Redaction and user scope must use the old scoped meter, not global bytes.
	scope := &model.RelayLogScope{UserID: 2, UserProjection: true}
	scoped, err := relayLogMeasureForCache(ctx, db.GetReadDB(), scope, false)
	if err != nil || scoped.MeterSerial != 0 || scoped.Rows != 1 || scoped.ChunkBytes != 0 || scoped.IndexBytes != 0 {
		t.Fatalf("scoped=%+v err=%v", scoped, err)
	}
	meterSQL(t, "DELETE FROM relay_log_body_refs")
	meterSQL(t, "DELETE FROM relay_log_body_chunks")
	meterSQL(t, "DELETE FROM relay_logs")
	meterSQL(t, "DELETE FROM relay_log_search")
	if after := checkMeterOracle(t); after.MainBytes+after.IndexBytes+after.ChunkBytes+after.Rows != 0 {
		t.Fatal(after)
	}
}

func TestStorageMeterResumeIncompleteBackfillAndMissingTrigger(t *testing.T) {
	path := newMeterFixture(t)
	// Simulate old rows existing before instrumentation, not a fresh empty DB.
	meterSQL(t, "DROP TRIGGER mx_meter_v1_0_i")
	meterSQL(t, "WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<400) INSERT INTO relay_logs(id,request_content) SELECT i,'legacy' FROM n")
	reopen := func() {
		t.Helper()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if err := db.InitDB("sqlite", path, false); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	m, err := relayLogMeasureForCache(ctx, db.GetReadDB(), nil, true)
	if err != nil || m.MeterSerial != 0 || m.Rows != 400 {
		t.Fatalf("missing trigger must use full oracle: %+v %v", m, err)
	}
	reopen()
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error { return meterReconcileBatch(tx, true) }); err != nil {
		t.Fatal(err)
	}
	var cursor int64
	if err := db.GetDB().Raw("SELECT id_cursor FROM mx_meter_state WHERE id=1").Row().Scan(&cursor); err != nil || cursor != meterBatch {
		t.Fatalf("partial cursor=%d err=%v", cursor, err)
	}
	if _, ready, err := meterSnapshot(db.GetReadDB()); err != nil || ready {
		t.Fatalf("partial snapshot should not authorize deletion: ready=%t err=%v", ready, err)
	}
	reopen()
	meterSQL(t, "DELETE FROM relay_logs WHERE id=1")
	meterSQL(t, "UPDATE relay_logs SET request_content=? WHERE id=4", strings.Repeat("old-id", 1024))
	if m := checkMeterOracle(t); m.Rows != 399 {
		t.Fatal(m)
	}
}

func TestStorageMeterStaleDeleteFailsBeforePruning(t *testing.T) {
	newMeterFixture(t)
	ctx := context.Background()
	meterSQL(t, "INSERT INTO relay_logs(id,request_content) VALUES(1,'oldest'),(2,'keep'),(3,?)", strings.Repeat("s", 10000))
	m := checkMeterOracle(t)
	meterSQL(t, "UPDATE relay_logs SET request_content='' WHERE id=3")
	try := func() {
		t.Helper()
		err := db.WriteTx(ctx, func(tx *gorm.DB) error {
			if err := meterCheckForDelete(tx, m); err != nil {
				return err
			}
			return relayLogDeleteBatchTx(tx, []int64{1})
		})
		if !errors.Is(err, errLogStorageChanged) {
			t.Fatalf("stale meter authorized delete: %v", err)
		}
	}
	try() // dirty, not yet reconciled
	abort := errors.New("rollback interrupted reconciliation")
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if err := meterReconcileBatch(tx, true); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	try() // rolled-back journal acknowledgment cannot clear the dirty key
	checkMeterOracle(t)
	try() // clean, but a different serial
	if after := checkMeterOracle(t); after.Rows != 3 || after.Upper != 3 {
		t.Fatal(after)
	}
}

func TestStorageMeterDirtyWorkBounded(t *testing.T) {
	newMeterFixture(t)
	meterSQL(t, "WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<512) INSERT INTO relay_logs(id,request_content) SELECT i,'x' FROM n")
	first := checkMeterOracle(t)
	for i := 0; i < 5; i++ {
		meterSQL(t, "UPDATE relay_logs SET error=? WHERE id=3", fmt.Sprint(i))
	}
	var dirty int
	if err := db.GetDB().Raw("SELECT COUNT(*) FROM mx_meter_dirty").Row().Scan(&dirty); err != nil || dirty != 1 {
		t.Fatalf("dirty keys=%d err=%v", dirty, err)
	}
	after := checkMeterOracle(t)
	if after.MeterSerial != first.MeterSerial+1 || after.MainBytes != first.MainBytes+1 {
		t.Fatalf("expected one committed one-key batch: before=%+v after=%+v", first, after)
	}
	// With no measurement between insert and delete, a never-counted transient
	// row must not leak a dirty key forever (e.g. a disabled quota).
	meterSQL(t, "INSERT INTO relay_logs(id) VALUES(600)")
	meterSQL(t, "INSERT INTO relay_log_search(id) VALUES(600)")
	meterSQL(t, "DELETE FROM relay_logs WHERE id=600")
	meterSQL(t, "DELETE FROM relay_log_search WHERE id=600")
	if err := db.GetDB().Raw("SELECT COUNT(*) FROM mx_meter_dirty").Row().Scan(&dirty); err != nil || dirty != 0 {
		t.Fatalf("expired unseen row left %d dirty keys: %v", dirty, err)
	}
}

func TestStorageMeterCleanupMultipleBatchesKeepsExactPrefix(t *testing.T) {
	newMeterFixture(t)
	ctx := context.Background()
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	meterSQL(t, "WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<480) INSERT INTO relay_logs(id,request_content) SELECT i,'fixed' FROM n")
	oracle, err := relayLogMeasureStorage(ctx, db.GetReadDB(), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	limit := 3*(oracle.MainBytes/oracle.Rows) + 1
	if err := SettingSetString(model.SettingKeyRelayLogMaxStorageGB, fmt.Sprintf("%.12f", float64(limit)/bytesPerGB)); err != nil {
		t.Fatal(err)
	}
	n, err := relayLogCleanupStorageMeasured(ctx)
	if err != nil || n != 477 {
		t.Fatalf("removed=%d want 477 err=%v", n, err)
	}
	var ids []int64
	if err := db.GetDB().Table("relay_logs").Order("id").Pluck("id", &ids).Error; err != nil || fmt.Sprint(ids) != "[478 479 480]" {
		t.Fatalf("survivors=%v err=%v", ids, err)
	}
	checkMeterOracle(t)
}
