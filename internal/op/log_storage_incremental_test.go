package op

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func resetTickFixture(t *testing.T) {
	t.Helper()
	old := tickReclaimNext.Swap(0)
	known := tickReclaimKnownFree.Swap(0)
	t.Cleanup(func() {
		tickReclaimNext.Store(old)
		tickReclaimKnownFree.Store(known)
	})
	if err := SettingSetString(model.SettingKeyRelayLogReclaimEnabled, "true"); err != nil {
		t.Fatal(err)
	}
}

func tickFixtureFree(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := db.GetDB().Raw("PRAGMA freelist_count").Row().Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestContinuationReleasesFilePagesAcrossTicksWithoutTouchingRegularCooldown(t *testing.T) {
	ctx, before := seedIncrementalVacuum(t, 3500)
	resetTickFixture(t)
	incrementalVacuumAutoMaxPages = 512
	// A regular 6h cooldown must neither block the tick nor be cleared by it.
	recordReclaimCooldown(false)
	stamp := relayLogLastReclaimUnix.Load()
	if err := sqliteWALCheckpointPassive(ctx); err != nil {
		t.Fatal(err)
	}
	path := sqliteMainPath(ctx)
	bytesBefore := reclaimFileBytes(path)
	RelayLogReclaimIncrementalTick(ctx)
	first := tickFixtureFree(t)
	if first != before-512 || tickReclaimNext.Load() <= time.Now().UnixNano() {
		t.Fatalf("first: before=%d after=%d", before, first)
	}
	RelayLogReclaimIncrementalTick(ctx)
	if got := tickFixtureFree(t); got != first {
		t.Fatalf("duplicate tick moved %d pages", first-got)
	}
	tickReclaimNext.Store(0) // independently due; no sleeps or six-hour jump
	RelayLogReclaimIncrementalTick(ctx)
	if got := tickFixtureFree(t); got != first-512 {
		t.Fatalf("second: before=%d after=%d", first, got)
	}
	if after := reclaimFileBytes(path); after <= 0 || after >= bytesBefore {
		t.Fatalf("uncontended main file did not shrink: %d -> %d", bytesBefore, after)
	}
	if relayLogLastReclaimUnix.Load() != stamp || relayLogReclaimShortCooldown.Load() {
		t.Fatal("tick overwrote regular cooldown")
	}
}

func TestContinuationHonorsDisabledSettingAndVacuumMutex(t *testing.T) {
	ctx, free := seedIncrementalVacuum(t, 2400)
	resetTickFixture(t)
	if err := SettingSetString(model.SettingKeyRelayLogReclaimEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	RelayLogReclaimIncrementalTick(ctx)
	if got := tickFixtureFree(t); got != free || tickReclaimNext.Load() != 0 {
		t.Fatal("disabled tick attempted reclaim")
	}
	if err := SettingSetString(model.SettingKeyRelayLogReclaimEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	dbVacuumMu.Lock()
	func() {
		defer dbVacuumMu.Unlock()
		RelayLogReclaimIncrementalTick(ctx)
	}()
	if got := tickFixtureFree(t); got != free || tickReclaimNext.Load() == 0 {
		t.Fatal("mutex contention must skip the eligible attempt")
	}
}

func TestContinuationNeverConvertsNonIncrementalDatabase(t *testing.T) {
	ctx, _ := seedIncrementalVacuum(t, 16)
	resetTickFixture(t)
	pool, err := db.GetDB().DB()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, q := range []string{"PRAGMA auto_vacuum=NONE", "VACUUM", "INSERT INTO reclaim_fixture VALUES(zeroblob(12582912))", "DELETE FROM reclaim_fixture"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	before := tickFixtureFree(t)
	if before < 1024 {
		t.Fatal("fixture did not produce enough free pages")
	}
	RelayLogReclaimIncrementalTick(ctx)
	var mode int
	if err := db.GetDB().Raw("PRAGMA auto_vacuum").Row().Scan(&mode); err != nil || mode != 0 || tickFixtureFree(t) != before || tickReclaimNext.Load() != 0 {
		t.Fatalf("non-incremental tick touched file: mode=%d err=%v", mode, err)
	}
}

func TestContinuationYieldsToForegroundWriterAndRestoresTimeout(t *testing.T) {
	ctx, before := seedIncrementalVacuum(t, 2200)
	pool, err := db.GetDB().DB()
	if err != nil {
		t.Fatal(err)
	}
	prev := pool.Stats().MaxOpenConnections
	pool.SetMaxOpenConns(2)
	defer pool.SetMaxOpenConns(prev)
	holder, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer holder.ExecContext(ctx, "ROLLBACK")
	var original int
	if err := pool.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&original); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	step, err := lowPriorityReclaimBatch(short, 2048)
	if !(isSQLiteBusyErr(err) || errors.Is(err, ErrDBCompactBusy)) || short.Err() != nil || step.moved != 0 {
		t.Fatalf("foreground was not given priority: step=%+v err=%v ctx=%v", step, err, short.Err())
	}
	var restored int
	if err := pool.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&restored); err != nil || restored != original || tickFixtureFree(t) != before {
		t.Fatalf("pool timeout changed: %d -> %d err=%v", original, restored, err)
	}
}
