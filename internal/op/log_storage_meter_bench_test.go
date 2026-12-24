package op

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/db/migrate"
	"gorm.io/gorm/logger"
)

type meterCounter struct {
	logger.Interface
	calls *atomic.Int64
}

func (c meterCounter) Trace(ctx context.Context, start time.Time, f func() (string, int64), err error) {
	c.calls.Add(1)
	c.Interface.Trace(ctx, start, f, err)
}

// Same SQLite version, schema, bytes, projection distribution and update loop.
// FullScan has no maintenance triggers; Incremental includes trigger writes,
// reconciliation and reads. Temporary local files only; no ambient test DSNs.
func BenchmarkStorageMeter(b *testing.B) {
	for _, n := range []int{10000, 100000, 1000000} {
		for _, changes := range []int{0, 1, n / 1000, n / 100} {
			for _, mode := range []string{"FullScan", "Incremental"} {
				b.Run(fmt.Sprintf("N%d/Changed%d/%s", n, changes, mode), func(b *testing.B) {
					newMeterFixture(b)
					for i := range 3 {
						for _, event := range []string{"i", "u", "d"} {
							meterSQL(b, fmt.Sprintf("DROP TRIGGER mx_meter_v1_%d_%s", i, event))
						}
					}
					meterSQL(b, "WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO relay_logs(id,request_content) SELECT i,'合成🙂' FROM n", n)
					meterSQL(b, "INSERT INTO relay_log_search(id,error) SELECT id,'projection' FROM relay_logs")
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
					defer cancel()
					reader, writer := db.GetReadDB(), db.GetDB()
					var calls atomic.Int64
					rlog, wlog := reader.Logger, writer.Logger
					reader.Logger = meterCounter{rlog, &calls}
					writer.Logger = meterCounter{wlog, &calls}
					defer func() { reader.Logger, writer.Logger = rlog, wlog }()
					measure := func() relayLogStorageMeasurement {
						if mode == "FullScan" {
							m, err := relayLogMeasureStorage(ctx, reader, nil, true)
							if err != nil {
								b.Fatal(err)
							}
							return m
						}
						for {
							m, err := relayLogMeasureMeter(ctx, reader)
							if err == nil {
								return m
							}
							// Large upgrades may intentionally span multiple 20s slices.
							if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
								b.Fatal(err)
							}
						}
					}
					start := time.Now()
					if mode == "Incremental" {
						if err := migrate.EnsureLogMeter(writer); err != nil {
							b.Fatal(err)
						}
					}
					m := measure()
					coldNS, coldSQL := time.Since(start).Nanoseconds(), calls.Swap(0)
					if m.Rows != int64(n) {
						b.Fatal(m)
					}
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						if changes > 0 {
							lo := i%(n-changes+1) + 1
							meterSQL(b, "UPDATE relay_logs SET error=? WHERE id>=? AND id<?", fmt.Sprint(i), lo, lo+changes)
						}
						if got := measure(); got.Rows != int64(n) || got.OrphanBytes != 0 || got.IndexBytes != m.IndexBytes {
							b.Fatal(got)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(coldNS)/1e6, "cold-ms")
					b.ReportMetric(float64(coldSQL), "cold-SQL")
					b.ReportMetric(float64(calls.Load())/float64(b.N), "SQL/op")
				})
			}
		}
	}
}
