package op

import (
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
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


	// A save that read its snapshot before the reset carries the old epoch, so
	// the explicit fence at the save site must drop it silently.
	stale, epoch, rev, ok := statsChannelSnapshot(ch.ID)
	if !ok {
		t.Fatal("seed stats missing from cache")
	}
	resetChannelStatsStateS2(ch.ID)
	if err := db.GetDB().WithContext(ctx).Where("channel_id = ?", ch.ID).Delete(&model.StatsChannel{}).Error; err != nil {
		t.Fatalf("delete persisted seed row: %v", err)
	}
	if err := saveStatsChannelSnapshot(db.GetDB().WithContext(ctx), stale, epoch, rev); err != nil {
		t.Fatalf("stale save must be a silent no-op, got %v", err)
	}

	var rows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.StatsChannel{}).
		Where("channel_id = ?", ch.ID).Count(&rows).Error; err != nil {
		t.Fatalf("count stats rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("stale snapshot from before reset was persisted (%d row(s))", rows)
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
	statsChannelBeforeWriteHook = func(int) {
		gateMu.Lock()
		first := !parkedOnce
		parkedOnce = true
		gateMu.Unlock()
		if first {
			close(parked)
			<-release
		}
	}
	t.Cleanup(func() {
		openRelease()
		statsChannelBeforeWriteHook = nil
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
