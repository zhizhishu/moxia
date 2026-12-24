package op

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// Saturated admissions only: same incoming row, cap, byte estimate and FIFO.
// Old reproduces the base survivor copy, not a disk benchmark.
func BenchmarkRelayPendingFull(b *testing.B) {
	for _, mode := range []string{"Before", "After"} {
		b.Run(mode, func(b *testing.B) {
			row := model.RelayLog{ID: 1, ResponseContent: "synthetic payload"}
			var ring relayPendingRing
			old := make([]model.RelayLog, relayLogPendingMaxSize, relayLogPendingMaxSize+relayLogMaxSize)
			var bytes int64
			for i := range old {
				old[i] = row
				n := relayLogPendingBytesOf(row)
				bytes += n
				ring.admit(row, n)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				row.ID = int64(i + 2)
				n := relayLogPendingBytesOf(row)
				if mode == "Before" {
					old = append(old, row)
					bytes += n - relayLogPendingBytesOf(old[0])
					old[0] = model.RelayLog{}
					kept := make([]model.RelayLog, len(old)-1, relayLogPendingMaxSize+relayLogMaxSize)
					copy(kept, old[1:])
					old = kept
				} else {
					ring.admit(row, n)
				}
			}
			b.StopTimer()
			if ring.bytes != bytes || ring.n != len(old) {
				b.Fatal("mismatched accounting")
			}
		})
	}
}

// One scheduled no-hit pass, NOT a full lap or a throughput multiplier.
// Before GC is the actual exhaustive path retained for capacity eviction.
// Before legacy is the former three-column predicate with no PK work window.
func BenchmarkRelayBodyMaintenancePass(b *testing.B) {
	ctx := context.Background()
	if err := db.InitDB("sqlite", filepath.Join(b.TempDir(), "bench.db"), false); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	for base := 0; base < 8192; base += 16 {
		var logs []model.RelayLog
		var chunks []model.RelayLogBodyChunk
		var refs []model.RelayLogBodyRef
		for i := 1; i <= 16; i++ {
			id := int64(base + i)
			hash := fmt.Sprintf("%064x", id)
			logs = append(logs, model.RelayLog{ID: id, RequestContent: "short"})
			chunks = append(chunks, model.RelayLogBodyChunk{Hash: hash, RawSize: 1, StoredSize: 1, Data: []byte{1}})
			refs = append(refs, model.RelayLogBodyRef{LogID: id, Hash: hash})
		}
		for _, rows := range []any{&logs, &chunks, &refs} {
			if err := db.GetDB().Create(rows).Error; err != nil {
				b.Fatal(err)
			}
		}
	}
	octet, err := relayLogHasOctetLength(ctx, db.GetReadDB())
	if err != nil {
		b.Fatal(err)
	}
	for _, mode := range []string{"Orphan/Before", "Orphan/After", "Legacy/Before", "Legacy/After"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var err error
				switch mode {
				case "Orphan/Before":
					_, _, err = relayBodySweepBeforeLiveEviction(ctx, 2000)
				case "Orphan/After":
					_, _, err = RelayLogSweepOrphanBodyChunks(ctx, 2000)
				case "Legacy/Before":
					var rows []model.RelayLog
					err = relayBodyLegacyFilter(db.GetReadDB().WithContext(ctx), octet).Where("id > 0").
						Select(relayBodyProjection).Order("id DESC").Limit(16).Find(&rows).Error
				case "Legacy/After":
					_, _, err = RelayLogCompactLegacyBodies(ctx, 128, 20*time.Second)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
