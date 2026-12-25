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

func TestWave3S2ChannelCreateSameIDDropsOldStatsEpoch(t *testing.T) {
	ctx := setupChannelImportTest(t)
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatalf("refresh stats cache: %v", err)
	}
	const channelID = 9901
	if err := StatsChannelUpdate(channelID, model.StatsMetrics{
		RequestSuccess: 9, RequestFailed: 2, InputToken: 88,
	}); err != nil {
		t.Fatalf("seed old stats cache: %v", err)
	}
	if err := StatsSaveDB(ctx); err != nil {
		t.Fatalf("persist old stats row: %v", err)
	}
	if err := StatsChannelUpdate(channelID, model.StatsMetrics{RequestFailed: 1}); err != nil {
		t.Fatalf("re-dirty old stats cache: %v", err)
	}

	recreated := model.Channel{
		ID:      channelID,
		Name:    "s2-recreate-stats",
		Type:    outbound.OutboundTypeOpenAIChat,
		Enabled: true,
		Model:   "s2-recreate-model",
		Keys:    []model.ChannelKey{{Enabled: true, ChannelKey: "s2-recreate-key"}},
	}
	if err := ChannelCreate(&recreated, ctx); err != nil {
		t.Fatalf("create same-ID channel: %v", err)
	}
	if got := StatsChannelGet(channelID); got.RequestSuccess != 0 || got.RequestFailed != 0 || got.InputToken != 0 {
		t.Fatalf("new channel inherited old cached stats: %+v", got)
	}
	var rows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.StatsChannel{}).
		Where("channel_id = ?", channelID).Count(&rows).Error; err != nil {
		t.Fatalf("count stale stats rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("new channel inherited %d old stats row(s)", rows)
	}

	if err := StatsChannelUpdate(channelID, model.StatsMetrics{RequestSuccess: 1, InputToken: 5}); err != nil {
		t.Fatalf("update new stats: %v", err)
	}
	if err := StatsSaveDB(ctx); err != nil {
		t.Fatalf("persist new stats: %v", err)
	}
	if got := StatsChannelGet(channelID); got.RequestSuccess != 1 || got.RequestFailed != 0 || got.InputToken != 5 {
		t.Fatalf("new channel stats polluted: %+v", got)
	}
	var row model.StatsChannel
	if err := db.GetDB().WithContext(ctx).First(&row, "channel_id = ?", channelID).Error; err != nil {
		t.Fatalf("load new stats row: %v", err)
	}
	if row.RequestSuccess != 1 || row.RequestFailed != 0 || row.InputToken != 5 {
		t.Fatalf("new stats row polluted: %+v", row)
	}
}

func TestWave3S2ChannelUpdateResetFencesStaleDirtyWriteback(t *testing.T) {
	ctx := setupChannelImportTest(t)
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatalf("refresh stats cache: %v", err)
	}
	ch := model.Channel{
		Name:     "s2-update-reset",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		BaseUrls: []model.BaseUrl{{URL: "https://s2-old.example"}},
		Model:    "s2-update-model",
		Keys:     []model.ChannelKey{{Enabled: true, ChannelKey: "s2-update-key"}},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	loaded, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatalf("load channel: %v", err)
	}
	if err := StatsChannelUpdate(ch.ID, model.StatsMetrics{
		RequestSuccess: 9, InputToken: 88,
	}); err != nil {
		t.Fatalf("seed dirty stats: %v", err)
	}

	parked := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	openRelease := func() { releaseOnce.Do(func() { close(release) }) }
	cbName := nextCallbackName("test:s2_stats_save_gate")
	err = db.GetDB().Callback().Update().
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

	nextBase := []model.BaseUrl{{URL: "https://s2-new.example"}}
	rev := loaded.ConfigRevision
	if _, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID: ch.ID, ExpectedRevision: &rev, BaseUrls: &nextBase,
	}, ctx); err != nil {
		openRelease()
		t.Fatalf("update channel identity: %v", err)
	}
	if got := StatsChannelGet(ch.ID); got.RequestSuccess != 0 || got.InputToken != 0 {
		openRelease()
		t.Fatalf("reset did not clear cached stats: %+v", got)
	}
	openRelease()
	if err := <-saveDone; err != nil {
		t.Fatalf("stats save after reset: %v", err)
	}

	if err := statsRefreshCache(ctx); err != nil {
		t.Fatalf("refresh stats cache: %v", err)
	}
	if got := StatsChannelGet(ch.ID); got.RequestSuccess != 0 || got.InputToken != 0 {
		t.Fatalf("stale dirty writeback resurrected old stats: %+v", got)
	}
	var rows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.StatsChannel{}).
		Where("channel_id = ?", ch.ID).Count(&rows).Error; err != nil {
		t.Fatalf("count stats rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("stale dirty writeback persisted %d stats row(s)", rows)
	}
}

func TestWave3S2ChannelDeleteThenRecreateSameIDKeepsNewStats(t *testing.T) {
	ctx := setupChannelImportTest(t)
	if err := statsRefreshCache(ctx); err != nil {
		t.Fatalf("refresh stats cache: %v", err)
	}
	old := model.Channel{
		Name: "s2-del-old", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: "s2-del-model",
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "s2-del-key"}},
	}
	if err := ChannelCreate(&old, ctx); err != nil {
		t.Fatalf("create old channel: %v", err)
	}
	if err := StatsChannelUpdate(old.ID, model.StatsMetrics{RequestSuccess: 7, InputToken: 70}); err != nil {
		t.Fatalf("seed old stats: %v", err)
	}
	if err := StatsSaveDB(ctx); err != nil {
		t.Fatalf("persist old stats: %v", err)
	}
	if err := ChannelDel(old.ID, ctx); err != nil {
		t.Fatalf("delete old channel: %v", err)
	}
	if got := StatsChannelGet(old.ID); got.RequestSuccess != 0 || got.InputToken != 0 {
		t.Fatalf("delete left old stats in cache: %+v", got)
	}
	var oldRows int64
	if err := db.GetDB().WithContext(ctx).Model(&model.StatsChannel{}).
		Where("channel_id = ?", old.ID).Count(&oldRows).Error; err != nil {
		t.Fatalf("count old stats: %v", err)
	}
	if oldRows != 0 {
		t.Fatalf("delete left %d old stats row(s)", oldRows)
	}

	recreated := model.Channel{
		ID: old.ID, Name: "s2-del-new", Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Model: "s2-del-model",
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "s2-del-new-key"}},
	}
	if err := ChannelCreate(&recreated, ctx); err != nil {
		t.Fatalf("recreate same-ID channel: %v", err)
	}
	if err := StatsChannelUpdate(old.ID, model.StatsMetrics{RequestSuccess: 1, InputToken: 5}); err != nil {
		t.Fatalf("seed new stats: %v", err)
	}
	if err := StatsSaveDB(ctx); err != nil {
		t.Fatalf("persist new stats: %v", err)
	}
	if got := StatsChannelGet(old.ID); got.RequestSuccess != 1 || got.InputToken != 5 {
		t.Fatalf("recreated channel stats wrong: %+v", got)
	}
	var row model.StatsChannel
	if err := db.GetDB().WithContext(ctx).First(&row, "channel_id = ?", old.ID).Error; err != nil {
		t.Fatalf("load recreated stats row: %v", err)
	}
	if row.RequestSuccess != 1 || row.InputToken != 5 {
		t.Fatalf("recreated stats row wrong: %+v", row)
	}
}
