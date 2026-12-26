package op

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"gorm.io/gorm"
)

// Task 1: dropped stale stats writes must use SQL that is valid on PostgreSQL
// as well as SQLite (bare WHERE 0 is a PostgreSQL syntax error).
func TestWave3V3StatsChannelDropSQLIsPostgresSafe(t *testing.T) {
	ctx := setupChannelImportTest(t)
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatalf("refresh stats cache: %v", err)
	}
	ch := model.Channel{
		Name: "wave3-v3-stats-sql", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		Model: "wave3-v3-stats-sql-model",
		Keys:  []model.ChannelKey{{Enabled: true, ChannelKey: "wave3-v3-stats-sql-key"}},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if err := StatsChannelUpdate(ch.ID, model.StatsMetrics{RequestSuccess: 9, InputToken: 88}); err != nil {
		t.Fatalf("seed stats: %v", err)
	}
	if err := StatsSaveDB(ctx); err != nil {
		t.Fatalf("persist seed stats: %v", err)
	}

	var (
		mu          sync.Mutex
		capturedSQL string
	)
	cbName := nextCallbackName("test:v3_stats_drop_sql_capture")
	err := db.GetDB().Callback().Update().After("gorm:update").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement == nil || tx.Statement.Table != "stats_channels" {
			return
		}
		mu.Lock()
		capturedSQL = tx.Statement.SQL.String()
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("register SQL capture callback: %v", err)
	}
	t.Cleanup(func() { _ = db.GetDB().Callback().Update().Remove(cbName) })

	// Reset advances the epoch and clears cache/snapshots, so a write carrying
	// the old value must be dropped by the fence.
	resetChannelStatsStateS2(ch.ID)
	stale := model.StatsChannel{
		ChannelID:    ch.ID,
		StatsMetrics: model.StatsMetrics{RequestSuccess: 9, InputToken: 88},
	}
	if err := db.GetDB().Save(&stale).Error; err != nil {
		t.Fatalf("stale save must be a silent no-op, got %v", err)
	}

	mu.Lock()
	gotSQL := capturedSQL
	mu.Unlock()
	if !strings.Contains(gotSQL, "SELECT 1 WHERE 1 = 0") {
		t.Fatalf("dropped stats write SQL = %q, want PostgreSQL-safe SELECT 1 WHERE 1 = 0", gotSQL)
	}
	if strings.Contains(gotSQL, "WHERE 0") {
		t.Fatalf("dropped stats write SQL still contains PostgreSQL-invalid WHERE 0: %q", gotSQL)
	}

	var one int
	if err := db.GetDB().Raw("SELECT 1 WHERE 1 = 0").Scan(&one).Error; err != nil {
		t.Fatalf("PostgreSQL-safe no-op SQL must also execute on SQLite: %v", err)
	}
}

// Task 1: when two writers race out of order inside one epoch, an older
// snapshot must not overwrite a newer snapshot that already committed.
func TestWave3V3StatsChannelOutOfOrderSnapshotDoesNotOverwriteNewer(t *testing.T) {
	ctx := setupChannelImportTest(t)
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatalf("refresh stats cache: %v", err)
	}
	ch := model.Channel{
		Name: "wave3-v3-stats-order", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		Model: "wave3-v3-stats-order-model",
		Keys:  []model.ChannelKey{{Enabled: true, ChannelKey: "wave3-v3-stats-order-key"}},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if err := StatsChannelUpdate(ch.ID, model.StatsMetrics{RequestSuccess: 9, InputToken: 88}); err != nil {
		t.Fatalf("seed V1 stats: %v", err)
	}
	if err := StatsSaveDB(ctx); err != nil {
		t.Fatalf("persist V1 stats: %v", err)
	}
	// Dirty the channel without changing the cached V1 value so the parked save
	// below reads and carries the exact V1 snapshot.
	markStatsChannelDirty(ch.ID)

	parked := make(chan struct{})
	release := make(chan struct{})
	var gateMu sync.Mutex
	parkedOnce := false
	var releaseOnce sync.Once
	openRelease := func() { releaseOnce.Do(func() { close(release) }) }
	cbName := nextCallbackName("test:v3_stats_out_of_order_gate")
	err := db.GetDB().Callback().Update().
		Before("gorm:update").
		Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "stats_channels" {
				return
			}
			shouldPark := false
			gateMu.Lock()
			if !parkedOnce {
				if dest, ok := tx.Statement.Dest.(*model.StatsChannel); ok && dest != nil && dest.RequestSuccess == 9 {
					parkedOnce = true
					shouldPark = true
				}
			}
			gateMu.Unlock()
			if shouldPark {
				close(parked)
				<-release
			}
		})
	if err != nil {
		t.Fatalf("register stats save gate: %v", err)
	}
	t.Cleanup(func() {
		openRelease()
		_ = db.GetDB().Callback().Update().Remove(cbName)
	})

	olderDone := make(chan error, 1)
	go func() { olderDone <- StatsSaveDB(ctx) }()
	select {
	case <-parked:
	case <-time.After(5 * time.Second):
		openRelease()
		t.Fatal("watchdog: older stats save never parked before SQL")
	}

	// While the older writer is parked, update the cache to V2 and let a newer
	// writer persist V2 first.
	if err := StatsChannelUpdate(ch.ID, model.StatsMetrics{RequestSuccess: 1, InputToken: 5}); err != nil {
		openRelease()
		t.Fatalf("concurrent V2 stats update: %v", err)
	}
	if err := StatsSaveDB(ctx); err != nil {
		openRelease()
		t.Fatalf("newer stats save: %v", err)
	}
	var newerRow model.StatsChannel
	if err := db.GetDB().WithContext(ctx).First(&newerRow, "channel_id = ?", ch.ID).Error; err != nil {
		openRelease()
		t.Fatalf("load newer stats row: %v", err)
	}
	if newerRow.RequestSuccess != 10 || newerRow.InputToken != 93 {
		openRelease()
		t.Fatalf("newer save did not persist V2: %+v", newerRow)
	}

	openRelease()
	if err := <-olderDone; err != nil {
		t.Fatalf("older stats save returned error: %v", err)
	}

	var finalRow model.StatsChannel
	if err := db.GetDB().WithContext(ctx).First(&finalRow, "channel_id = ?", ch.ID).Error; err != nil {
		t.Fatalf("load final stats row: %v", err)
	}
	if finalRow.RequestSuccess != 10 || finalRow.InputToken != 93 {
		t.Fatalf("stale V1 snapshot overwrote newer V2 row: %+v", finalRow)
	}
}
