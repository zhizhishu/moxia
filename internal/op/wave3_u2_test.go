package op

import (
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"gorm.io/gorm"
)

// Task 4b: the S2 stats epoch fence must not drop a legitimate in-flight save on
// an active (never-reset) channel merely because another stats update landed
// while the save was in progress.
func TestWave3U2ActiveChannelConcurrentStatsSaveNotDropped(t *testing.T) {
	ctx := setupChannelImportTest(t)
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatalf("refresh stats cache: %v", err)
	}
	ch := model.Channel{
		Name: "wave3-u2-active-stats", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: "wave3-u2-active-model",
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "wave3-u2-active-key"}},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if err := StatsChannelUpdate(ch.ID, model.StatsMetrics{RequestSuccess: 9, InputToken: 88}); err != nil {
		t.Fatalf("seed stats: %v", err)
	}

	parked := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	openRelease := func() { releaseOnce.Do(func() { close(release) }) }
	cbName := nextCallbackName("test:u2_stats_save_gate")
	err := db.GetDB().Callback().Update().
		Before("gorm:update").
		Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "stats_channels" {
				return
			}
			once.Do(func() {
				close(parked)
				<-release
			})
		})
	if err != nil {
		t.Fatalf("register stats save gate: %v", err)
	}
	t.Cleanup(func() {
		openRelease()
		_ = db.GetDB().Callback().Update().Remove(cbName)
	})

	saveDone := make(chan error, 1)
	go func() { saveDone <- StatsSaveDB(ctx) }()
	select {
	case <-parked:
	case <-time.After(5 * time.Second):
		openRelease()
		t.Fatal("watchdog: stats save never parked before SQL")
	}
	// A concurrent update on the same active channel (no reset/delete/recreate).
	if err := StatsChannelUpdate(ch.ID, model.StatsMetrics{RequestSuccess: 1, InputToken: 5}); err != nil {
		openRelease()
		t.Fatalf("concurrent stats update: %v", err)
	}
	openRelease()
	if err := <-saveDone; err != nil {
		t.Fatalf("stats save after concurrent update: %v", err)
	}
	var row model.StatsChannel
	if err := db.GetDB().WithContext(ctx).First(&row, "channel_id = ?", ch.ID).Error; err != nil {
		t.Fatalf("in-flight save on active channel was dropped: %v", err)
	}
	if row.RequestSuccess != 9 || row.InputToken != 88 {
		t.Fatalf("in-flight save snapshot wrong: %+v", row)
	}
	if err := StatsSaveDB(ctx); err != nil {
		t.Fatalf("second stats save: %v", err)
	}
	if err := db.GetDB().WithContext(ctx).First(&row, "channel_id = ?", ch.ID).Error; err != nil {
		t.Fatalf("load final stats row: %v", err)
	}
	if row.RequestSuccess != 10 || row.InputToken != 93 {
		t.Fatalf("final stats row wrong: %+v", row)
	}
}
