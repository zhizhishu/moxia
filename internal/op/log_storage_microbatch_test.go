package op

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"gorm.io/gorm"
)

func TestReclaimResumesAfterForegroundWithoutChargingFailedAdmission(t *testing.T) {
	t.Setenv("OCT_TEST_DB_TYPE", "")
	ctx, _ := seedIncrementalVacuum(t, 2400)
	resetTickFixture(t)
	conn := db.GetDB().WithContext(ctx)
	if err := conn.Exec("CREATE TABLE keep_reclaim_balance (owner INTEGER PRIMARY KEY, cents INTEGER NOT NULL)").Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("INSERT INTO keep_reclaim_balance VALUES(7,9101)").Error; err != nil {
		t.Fatal(err)
	}
	initial := tickFixtureFree(t)
	var pagesBefore int64
	if err := conn.Raw("PRAGMA page_count").Row().Scan(&pagesBefore); err != nil {
		t.Fatal(err)
	}
	pool, err := conn.DB()
	if err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer holder.ExecContext(ctx, "ROLLBACK")
	calls := 0
	batch := func(ctx context.Context, n int64) (reclaimBatchStep, error) {
		calls++
		step, err := lowPriorityReclaimBatch(ctx, n)
		if calls == 1 {
			if !isSQLiteBusyErr(err) || !step.missed || step.moved != 0 || step.stop != "begin_busy" {
				t.Fatalf("expected pre-BEGIN writer contention, got %+v %v", step, err)
			}
			// Deterministic idle window for the second reservation, no timing race.
			if _, e := holder.ExecContext(ctx, "COMMIT"); e != nil {
				t.Fatal(e)
			}
		}
		return step, err
	}
	r, err := microReclaim(ctx, incrementalVacuumOptions{MaxPages: 32}, true,
		incrementalVacuumResult{RemainingFree: initial}, batch)
	var pagesAfter, cents int64
	if err != nil || calls != 2 || r.Batches != 1 || !r.HitBudget || r.ReclaimedPages != 32 || tickFixtureFree(t) != initial-32 {
		t.Fatalf("admissions=%d r=%+v err=%v", calls, r, err)
	}
	if err := conn.Raw("PRAGMA page_count").Row().Scan(&pagesAfter); err != nil || pagesBefore-pagesAfter < 32 {
		t.Fatalf("logical pages: %d -> %d err=%v", pagesBefore, pagesAfter, err)
	}
	if err := conn.Raw("SELECT cents FROM keep_reclaim_balance WHERE owner=7").Row().Scan(&cents); err != nil || cents != 9101 {
		t.Fatalf("surviving owner/balance changed: %d err=%v", cents, err)
	}
}

func TestReclaimSkipsForegroundGateWithoutTakingSQLiteWriter(t *testing.T) {
	t.Setenv("OCT_TEST_DB_TYPE", "")
	ctx, free := seedIncrementalVacuum(t, 2200)
	err := db.WriteExec(ctx, func(_ *gorm.DB) error {
		// Foreground admission without a SQLite write lock. A spare pooled
		// connection is not permission to jump the software writer queue.
		step, err := lowPriorityReclaimBatch(ctx, 32)
		if !errors.Is(err, ErrDBCompactBusy) || step.stop != "foreground_gate" || !step.missed || step.moved != 0 {
			t.Fatalf("foreground gate ignored: %+v err=%v", step, err)
		}
		return nil
	})
	if err != nil || tickFixtureFree(t) != free {
		t.Fatalf("gate result: %v", err)
	}
}

func TestReclaimNeverRetriesUnconfirmedCommit(t *testing.T) {
	calls := 0
	r, err := microReclaim(t.Context(), incrementalVacuumOptions{MaxPages: 64}, false,
		incrementalVacuumResult{RemainingFree: 4096}, func(context.Context, int64) (reclaimBatchStep, error) {
			calls++
			return reclaimBatchStep{stop: "commit_busy"}, errors.New("SQLITE_BUSY")
		})
	if err == nil || calls != 1 || r.ReclaimedPages != 0 || r.RemainingFree != 4096 || r.stop != "commit_busy" {
		t.Fatalf("ambiguous commit replayed/credited: calls=%d r=%+v err=%v", calls, r, err)
	}
}

func TestReclaimWALReaderCanDelayPhysicalShrinkWithoutLosingLogicalProgress(t *testing.T) {
	t.Setenv("OCT_TEST_DB_TYPE", "")
	ctx, _ := seedIncrementalVacuum(t, 2400)
	conn := db.GetDB().WithContext(ctx)
	if err := sqliteWALCheckpointPassive(ctx); err != nil {
		t.Fatal(err)
	}
	var journal string
	if err := conn.Raw("PRAGMA journal_mode").Row().Scan(&journal); err != nil || !strings.EqualFold(journal, "wal") {
		t.Fatalf("expected WAL fixture: %s %v", journal, err)
	}
	path := sqliteMainPath(ctx)
	before := reclaimFileBytes(path)
	if before <= 0 {
		t.Fatal("missing checkpointed main file")
	}
	tx := db.GetReadDB().WithContext(ctx).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	var liveRows int
	if err := tx.Raw("SELECT count(*) FROM reclaim_fixture").Row().Scan(&liveRows); err != nil || liveRows != 0 {
		t.Fatalf("reader snapshot rows=%d err=%v", liveRows, err)
	}
	var oldPages int64
	if err := tx.Raw("PRAGMA page_count").Row().Scan(&oldPages); err != nil {
		t.Fatal(err)
	}
	s, err := lowPriorityReclaimBatch(ctx, 32)
	if err != nil || s.moved != 32 {
		t.Fatalf("long reader prevented WAL commit: %+v %v", s, err)
	}
	if err := sqliteWALCheckpointPassive(ctx); err != nil {
		t.Fatal(err)
	}
	var newPages int64
	if err := conn.Raw("PRAGMA page_count").Row().Scan(&newPages); err != nil || newPages >= oldPages || reclaimFileBytes(path) != before {
		t.Fatalf("logical vs physical mismatch: pages %d -> %d, main %d -> %d, err %v", oldPages, newPages, before, reclaimFileBytes(path), err)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	if err := sqliteWALCheckpointPassive(ctx); err != nil || reclaimFileBytes(path) >= before {
		t.Fatalf("main file did not shrink after reader left: %v", err)
	}
}
