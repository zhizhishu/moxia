package op

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func q2TestChannel(t *testing.T, ctx context.Context, name string) model.Channel {
	t.Helper()
	ch := model.Channel{Name: name, Enabled: true, Model: name + "-model", Keys: []model.ChannelKey{{Enabled: true, ChannelKey: name + "-key"}}}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	got, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatalf("load channel %s: %v", name, err)
	}
	return *got
}

func TestChannelKeyFlushInterleavesWithRefreshKeepsRuntime(t *testing.T) {
	t.Run("refresh_while_flush_write_in_flight", func(t *testing.T) {
		ctx := setupChannelImportTest(t)
		ch := q2TestChannel(t, ctx, "q2-flush-interleave")
		key := ch.Keys[0]
		if err := ChannelKeyRecordUse(key, 429, 1718000111, 7.5); err != nil {
			t.Fatal(err)
		}
		parked := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		name := nextCallbackName("test:q2_flush_update_gate")
		err := db.GetDB().Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "channel_keys" {
				return
			}
			once.Do(func() {
				close(parked)
				<-release
			})
		})
		if err != nil {
			t.Fatalf("register update gate: %v", err)
		}
		t.Cleanup(func() { _ = db.GetDB().Callback().Update().Remove(name) })
		done := make(chan error, 1)
		go func() { done <- ChannelKeySaveDB(ctx) }()
		select {
		case <-parked:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("watchdog: flush update never parked")
		}
		// Refresh SELECT still sees the pre-flush DB value while the flush write is
		// in flight. The dirty/in-flight marker must keep the live runtime in cache.
		if err := channelRefreshCache(ctx); err != nil {
			close(release)
			t.Fatal(err)
		}
		live, ok := channelKeyCache.Get(key.ID)
		if !ok || live.TotalCost != 7.5 || live.StatusCode != 429 {
			close(release)
			t.Fatalf("refresh during in-flight flush lost runtime: %+v ok=%v", live, ok)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("flush: %v", err)
		}
		var row model.ChannelKey
		if err := db.GetDB().First(&row, key.ID).Error; err != nil {
			t.Fatal(err)
		}
		live, _ = channelKeyCache.Get(key.ID)
		if row.TotalCost != 7.5 || live.TotalCost != 7.5 || live.StatusCode != 429 {
			t.Fatalf("final state diverged: db=%+v cache=%+v", row, live)
		}
		if dirty := snapshotChannelKeyDirty(); len(dirty) != 0 {
			t.Fatalf("successful flush left dirty keys: %v", dirty)
		}
	})

	t.Run("refresh_started_before_flush_publishes_after_clear", func(t *testing.T) {
		ctx := setupChannelImportTest(t)
		ch := q2TestChannel(t, ctx, "q2-refresh-before-flush")
		key := ch.Keys[0]
		if err := ChannelKeyRecordUse(key, 429, 1718000222, 9.25); err != nil {
			t.Fatal(err)
		}
		gate, gatedCtx, uninstall := installChannelQueryGate(t, "channels", 0)
		defer func() {
			gate.open()
			uninstall()
		}()
		refreshDone := make(chan error, 1)
		go func() { refreshDone <- channelRefreshCache(gatedCtx) }()
		gate.waitParked(t)
		// Refresh already read the pre-flush DB row; let the flush commit and clear
		// dirty while the refresh is still parked before publish.
		if err := ChannelKeySaveDB(ctx); err != nil {
			gate.open()
			t.Fatal(err)
		}
		gate.open()
		if err := <-refreshDone; err != nil {
			t.Fatal(err)
		}
		live, ok := channelKeyCache.Get(key.ID)
		if !ok || live.TotalCost != 9.25 || live.StatusCode != 429 || live.LastUseTimeStamp != 1718000222 {
			t.Fatalf("late refresh overwrote flushed runtime: %+v ok=%v", live, ok)
		}
	})
}

func TestChannelDeleteThenRecreateSameIDSurvivesLateFullRefresh(t *testing.T) {
	ctx := setupChannelImportTest(t)
	old := q2TestChannel(t, ctx, "q2-recreate-old")
	gate, gatedCtx, uninstall := installChannelQueryGate(t, "channels", 0)
	defer func() {
		gate.open()
		uninstall()
	}()
	refreshDone := make(chan error, 1)
	go func() { refreshDone <- channelRefreshCache(gatedCtx) }()
	gate.waitParked(t)

	if err := ChannelDel(old.ID, ctx); err != nil {
		gate.open()
		t.Fatalf("delete old channel: %v", err)
	}
	recreated := model.Channel{
		ID: old.ID, Name: "q2-recreate-new", Enabled: true, Model: "q2-recreate-new-model",
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "q2-recreate-new-key"}},
	}
	if err := ChannelCreate(&recreated, ctx); err != nil {
		gate.open()
		t.Fatalf("recreate channel with same id: %v", err)
	}
	gate.open()
	if err := <-refreshDone; err != nil {
		t.Fatalf("late full refresh: %v", err)
	}
	got, err := ChannelGet(old.ID, ctx)
	if err != nil {
		t.Fatalf("recreated channel disappeared from cache after late refresh: %v", err)
	}
	if got.Name != "q2-recreate-new" || got.Model != "q2-recreate-new-model" || len(got.Keys) != 1 || got.Keys[0].ChannelKey != "q2-recreate-new-key" {
		t.Fatalf("late refresh replaced recreated channel with old snapshot: %+v", got)
	}
	if _, ok := channelKeyCache.Get(old.Keys[0].ID); ok {
		t.Fatal("deleted old key resurrected in key cache")
	}
	var row model.Channel
	if err := db.GetDB().WithContext(ctx).First(&row, old.ID).Error; err != nil {
		t.Fatalf("read recreated DB row: %v", err)
	}
	if row.Name != "q2-recreate-new" {
		t.Fatalf("DB row = %+v", row)
	}
}

func TestIncrementalBackupMoveAccessPlanMembershipBumpsBothChannels(t *testing.T) {
	ctx := setupSettingTest(t)
	seedDefaultAdmin(t, ctx)
	if err := userRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}
	vip := planBySlug(t, ctx, "vip")
	a := q2TestChannel(t, ctx, "q2-backup-move-a")
	b := q2TestChannel(t, ctx, "q2-backup-move-b")
	row := model.AccessPlanChannel{ID: 9201, PlanID: vip.ID, ChannelID: a.ID}
	if err := db.GetDB().WithContext(ctx).Create(&row).Error; err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	beforeA, beforeB := a.ConfigRevision, b.ConfigRevision
	dump := &model.DBDump{
		Version: 3,
		AccessPlanChannels: []model.AccessPlanChannel{
			{ID: row.ID, PlanID: vip.ID, ChannelID: b.ID},
		},
	}
	if _, err := DBImportIncremental(ctx, dump); err != nil {
		t.Fatalf("incremental import: %v", err)
	}
	var stored model.AccessPlanChannel
	if err := db.GetDB().WithContext(ctx).First(&stored, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.ChannelID != b.ID {
		t.Fatalf("membership moved to channel %d, want %d", stored.ChannelID, b.ID)
	}
	var dbA, dbB model.Channel
	if err := db.GetDB().WithContext(ctx).First(&dbA, a.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().WithContext(ctx).First(&dbB, b.ID).Error; err != nil {
		t.Fatal(err)
	}
	if dbA.ConfigRevision <= beforeA || dbB.ConfigRevision <= beforeB {
		t.Fatalf("old/new ownership channels must both bump: A %d->%d B %d->%d", beforeA, dbA.ConfigRevision, beforeB, dbB.ConfigRevision)
	}
	cachedA, err := ChannelGet(a.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	cachedB, err := ChannelGet(b.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cachedA.ConfigRevision != dbA.ConfigRevision || cachedB.ConfigRevision != dbB.ConfigRevision {
		t.Fatalf("cache revisions diverged: cacheA=%d dbA=%d cacheB=%d dbB=%d", cachedA.ConfigRevision, dbA.ConfigRevision, cachedB.ConfigRevision, dbB.ConfigRevision)
	}
}

func TestRouteRuleAndProfileDeleteBumpAffectedChannelRevision(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	ch := q2TestChannel(t, ctx, "q2-route-delete-channel")

	rule := model.AccessRouteRule{RouteProfileID: vip.RouteProfileID, RequestModel: "q2-route-delete-rule"}
	if err := AccessRouteRuleCreate(&rule, ctx); err != nil {
		t.Fatal(err)
	}
	target := model.AccessRouteTarget{RouteRuleID: rule.ID, ChannelID: ch.ID, UpstreamModel: "q2-route-delete-up", Priority: 1, Weight: 1, Enabled: true}
	if err := AccessRouteTargetCreate(&target, ctx); err != nil {
		t.Fatal(err)
	}
	beforeRule, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := AccessRouteRuleDelete(rule.ID, ctx); err != nil {
		t.Fatal(err)
	}
	afterRule, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterRule.ConfigRevision <= beforeRule.ConfigRevision {
		t.Fatalf("rule delete did not bump channel revision: %d -> %d", beforeRule.ConfigRevision, afterRule.ConfigRevision)
	}
	var targetCount int64
	if err := db.GetDB().Model(&model.AccessRouteTarget{}).Where("route_rule_id = ?", rule.ID).Count(&targetCount).Error; err != nil || targetCount != 0 {
		t.Fatalf("rule delete left targets: %d err=%v", targetCount, err)
	}

	profile := model.AccessRouteProfile{Name: "q2-route-delete-profile"}
	if err := AccessRouteProfileCreate(&profile, ctx); err != nil {
		t.Fatal(err)
	}
	profileRule := model.AccessRouteRule{RouteProfileID: profile.ID, RequestModel: "q2-profile-delete-rule"}
	if err := AccessRouteRuleCreate(&profileRule, ctx); err != nil {
		t.Fatal(err)
	}
	profileTarget := model.AccessRouteTarget{RouteRuleID: profileRule.ID, ChannelID: ch.ID, UpstreamModel: "q2-profile-delete-up", Priority: 1, Weight: 1, Enabled: true}
	if err := AccessRouteTargetCreate(&profileTarget, ctx); err != nil {
		t.Fatal(err)
	}
	beforeProfile, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := AccessRouteProfileDelete(profile.ID, ctx); err != nil {
		t.Fatal(err)
	}
	afterProfile, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterProfile.ConfigRevision <= beforeProfile.ConfigRevision {
		t.Fatalf("profile delete did not bump channel revision: %d -> %d", beforeProfile.ConfigRevision, afterProfile.ConfigRevision)
	}
	var rules int64
	if err := db.GetDB().Model(&model.AccessRouteRule{}).Where("route_profile_id = ?", profile.ID).Count(&rules).Error; err != nil || rules != 0 {
		t.Fatalf("profile delete left rules: %d err=%v", rules, err)
	}
}
