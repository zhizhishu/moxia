package op

import (
	"context"
	"database/sql"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// Uses only helpers present on mx/b3: copy this file unchanged to the base
// checkout for paired benchmarks. These are disposable file-backed databases.
func BenchmarkMX14SQLiteReclaim(b *testing.B) {
	for _, workload := range []string{"idle", "brief_writer", "steady_writer"} {
		b.Run(workload, func(b *testing.B) { benchmarkReclaimWorkload(b, workload) })
	}
}

func benchmarkReclaimWorkload(b *testing.B, workload string) {
	ctx := context.Background()
	path := filepath.Join(b.TempDir(), "bench.db")
	if err := db.InitDB("sqlite", path, false); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	if err := settingRefreshCache(ctx); err != nil {
		b.Fatal(err)
	}
	if err := SettingSetString(model.SettingKeyRelayLogReclaimEnabled, "true"); err != nil {
		b.Fatal(err)
	}
	pool, err := db.GetDB().DB()
	if err != nil {
		b.Fatal(err)
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		b.Fatal(err)
	}
	defer conn.Close()
	exec := func(q string) {
		b.Helper()
		if _, err := conn.ExecContext(ctx, q); err != nil {
			b.Fatal(err)
		}
	}
	for _, q := range []string{
		"PRAGMA auto_vacuum=INCREMENTAL", "VACUUM",
		"CREATE TABLE reclaim_bench (v BLOB)", "CREATE TABLE reclaim_owner (id INTEGER PRIMARY KEY, cents INTEGER, heartbeat INTEGER)",
		"INSERT INTO reclaim_owner VALUES(7,9101,0)",
	} {
		exec(q)
	}
	prev := incrementalVacuumAutoMaxPages
	incrementalVacuumAutoMaxPages = 512
	defer func() { incrementalVacuumAutoMaxPages = prev }()
	var movedTotal, positive, fileDelta, walDelta int64
	var waits []time.Duration
	var writes int64
	b.ReportAllocs()
	b.ResetTimer()
	b.StopTimer()
	for i := 0; i < b.N; i++ {
		exec("INSERT INTO reclaim_bench VALUES(zeroblob(16777216))")
		exec("DELETE FROM reclaim_bench")
		if err := sqliteWALCheckpointPassive(ctx); err != nil {
			b.Fatal(err)
		}
		var before, after int64
		free := func(n *int64) {
			if err := conn.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(n); err != nil {
				b.Fatal(err)
			}
		}
		free(&before)
		main, wal := reclaimFileBytes(path), reclaimFileBytes(path+"-wal")
		stop := make(chan struct{})
		var wg sync.WaitGroup
		var workerErr error
		switch workload {
		case "brief_writer":
			exec("BEGIN IMMEDIATE")
			wg.Add(1)
			go func(c *sql.Conn) {
				defer wg.Done()
				time.Sleep(12 * time.Millisecond)
				_, workerErr = c.ExecContext(ctx, "COMMIT")
			}(conn)
		case "steady_writer":
			ready := make(chan struct{})
			wg.Add(1)
			go func() {
				defer wg.Done()
				first := true
				for {
					t0 := time.Now()
					workerErr = db.WriteExec(ctx, func(tx *gorm.DB) error {
						return tx.Exec("UPDATE reclaim_owner SET heartbeat=heartbeat+1 WHERE id=7").Error
					})
					waits = append(waits, time.Since(t0))
					if first {
						close(ready)
						first = false
					}
					if workerErr != nil {
						return
					}
					writes++
					select {
					case <-stop:
						return
					case <-time.After(2 * time.Millisecond):
					}
				}
			}()
			<-ready
		}
		b.StartTimer()
		moved, _, _ := runLowPriorityReclaim(ctx, before)
		b.StopTimer()
		close(stop)
		wg.Wait()
		if workerErr != nil {
			b.Fatal(workerErr)
		}
		free(&after)
		if moved != before-after || moved < 0 || moved > 512 {
			b.Fatalf("invalid commit accounting: before=%d after=%d moved=%d", before, after, moved)
		}
		if moved > 0 {
			positive++
		}
		movedTotal += moved
		fileDelta += main - reclaimFileBytes(path)
		walDelta += reclaimFileBytes(path+"-wal") - wal
	}
	var cents, heartbeat int64
	if err := conn.QueryRowContext(ctx, "SELECT cents,heartbeat FROM reclaim_owner WHERE id=7").Scan(&cents, &heartbeat); err != nil || cents != 9101 || heartbeat != writes {
		b.Fatalf("owner/balance/foreground commits changed: %d/%d want 9101/%d err=%v", cents, heartbeat, writes, err)
	}
	ops := float64(b.N)
	b.ReportMetric(float64(movedTotal)/ops, "committed-pages/op")
	b.ReportMetric(100*float64(positive)/ops, "progress-%")
	b.ReportMetric(float64(fileDelta)/ops, "main-shrink-B/op")
	b.ReportMetric(float64(walDelta)/ops, "wal-growth-B/op")
	if len(waits) > 0 {
		sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
		b.ReportMetric(float64(waits[(99*len(waits)+99)/100-1].Microseconds()), "writer-p99-us")
		b.ReportMetric(float64(len(waits))/ops, "writer-samples/op")
	}
}
