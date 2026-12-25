package op

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func wave3R3TestChannel(t *testing.T, ctx context.Context, name string) model.Channel {
	t.Helper()
	ch := model.Channel{
		Name: name, Enabled: true, Model: name + "-model",
		Keys: []model.ChannelKey{{Enabled: true, ChannelKey: name + "-key"}},
	}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	got, err := ChannelGet(ch.ID, ctx)
	if err != nil {
		t.Fatalf("load channel %s: %v", name, err)
	}
	return *got
}

func TestWave3R3FlushDuringKeyIndexPublicationKeepsDirtyAndPersists(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := wave3R3TestChannel(t, ctx, "wave3-r3-flush-gap")
	key := ch.Keys[0]
	const usedAt = int64(1718000999)
	if err := ChannelKeyRecordUse(key, 429, usedAt, 7.5); err != nil {
		t.Fatal(err)
	}

	parked := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	channelCachePublishStageHook = func(stage string) {
		if stage != "key_index_cleared" {
			return
		}
		once.Do(func() {
			close(parked)
			<-release
		})
	}
	t.Cleanup(func() {
		channelCachePublishStageHook = nil
		select {
		case <-release:
		default:
			close(release)
		}
	})

	refreshDone := make(chan error, 1)
	go func() { refreshDone <- channelRefreshCacheByID(ch.ID, ctx) }()
	select {
	case <-parked:
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog: refresh never parked inside key index publication")
	}

	flushAtLock := make(chan struct{})
	var lockOnce sync.Once
	channelKeyFlushBeforeSnapshotLockHook = func() {
		lockOnce.Do(func() { close(flushAtLock) })
	}
	t.Cleanup(func() { channelKeyFlushBeforeSnapshotLockHook = nil })
	flushDone := make(chan error, 1)
	go func() { flushDone <- ChannelKeySaveDB(ctx) }()
	select {
	case <-flushAtLock:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("watchdog: flush never reached the publication lock boundary")
	}
	// Refresh still owns the publication lock at the key-index gap, so the
	// flush (which has reached that lock boundary) cannot complete yet.
	select {
	case err := <-flushDone:
		close(release)
		t.Fatalf("flush completed while key index was between delete and set: %v", err)
	default:
	}

	close(release)
	select {
	case err := <-refreshDone:
		if err != nil {
			t.Fatalf("refresh: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog: refresh did not finish")
	}
	select {
	case err := <-flushDone:
		if err != nil {
			t.Fatalf("flush: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog: flush did not finish")
	}

	var row model.ChannelKey
	if err := db.GetDB().WithContext(ctx).First(&row, key.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.TotalCost != 7.5 || row.StatusCode != 429 || row.LastUseTimeStamp != usedAt {
		t.Fatalf("flush lost runtime during publication gap: db=%+v", row)
	}
	live, ok := channelKeyCache.Get(key.ID)
	if !ok || live.TotalCost != 7.5 || live.StatusCode != 429 || live.LastUseTimeStamp != usedAt {
		t.Fatalf("key cache after refresh+flush = %+v ok=%v", live, ok)
	}
	if dirty := snapshotChannelKeyDirty(); len(dirty) != 0 {
		t.Fatalf("successful flush left dirty keys: %v", dirty)
	}
	if len(channelKeyLastMutation) != 0 {
		t.Fatalf("historical mutation map was not pruned after refresh release: %v", channelKeyLastMutation)
	}
}

func TestWave3R3BackupScopeExpansionRollsBackAndRetries(t *testing.T) {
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
	sibling := model.AccessPlan{
		Slug: "wave3-r3-scope-sibling", DisplayName: "Wave3 R3 Scope Sibling", Enabled: true,
		RouteProfileID: vip.RouteProfileID, BillingProfileID: vip.BillingProfileID,
	}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatalf("create sibling plan: %v", err)
	}
	chA := wave3R3TestChannel(t, ctx, "wave3-r3-scope-a")
	chB := wave3R3TestChannel(t, ctx, "wave3-r3-scope-b")
	chC := wave3R3TestChannel(t, ctx, "wave3-r3-scope-c")
	seed := model.AccessPlanChannel{ID: 9301, PlanID: vip.ID, ChannelID: chA.ID}
	if err := db.GetDB().WithContext(ctx).Create(&seed).Error; err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	dump := &model.DBDump{
		Version: 3,
		AccessPlanChannels: []model.AccessPlanChannel{
			{ID: seed.ID, PlanID: vip.ID, ChannelID: chB.ID},
		},
	}

	var mu sync.Mutex
	type lockCall struct {
		plans    []int
		profiles []int
		channels []int
	}
	var calls []lockCall
	retries := 0
	importedAccessScopeLockHook = func(planIDs, profileIDs, channelIDs []int) {
		mu.Lock()
		calls = append(calls, lockCall{
			plans: append([]int(nil), planIDs...), profiles: append([]int(nil), profileIDs...),
			channels: append([]int(nil), channelIDs...),
		})
		mu.Unlock()
	}
	importedAccessScopeAfterLockHook = func(attempt int, _ importedAccessScopeQ2) {
		if attempt == 0 {
			dump.AccessPlanChannels = append(dump.AccessPlanChannels, model.AccessPlanChannel{ID: 9302, PlanID: sibling.ID, ChannelID: chC.ID})
		}
	}
	importedAccessScopeRetryHook = func(int) {
		mu.Lock()
		retries++
		mu.Unlock()
	}
	t.Cleanup(func() {
		importedAccessScopeLockHook = nil
		importedAccessScopeAfterLockHook = nil
		importedAccessScopeRetryHook = nil
	})

	beforeA, beforeB, beforeC := chA.ConfigRevision, chB.ConfigRevision, chC.ConfigRevision
	if _, err := DBImportIncremental(ctx, dump); err != nil {
		t.Fatalf("incremental import with scope expansion: %v", err)
	}
	mu.Lock()
	gotRetries := retries
	gotCalls := append([]lockCall(nil), calls...)
	mu.Unlock()
	if gotRetries == 0 {
		t.Fatal("scope expansion did not roll back and retry")
	}
	if len(gotCalls) < 2 {
		t.Fatalf("expected at least two lock attempts, got %d", len(gotCalls))
	}
	second := gotCalls[len(gotCalls)-1]
	if !containsInt(second.plans, sibling.ID) || !containsInt(second.channels, chC.ID) {
		t.Fatalf("retry did not lock expanded scope from scratch: %+v", second)
	}
	var moved model.AccessPlanChannel
	if err := db.GetDB().WithContext(ctx).First(&moved, seed.ID).Error; err != nil {
		t.Fatal(err)
	}
	if moved.ChannelID != chB.ID {
		t.Fatalf("moved membership channel = %d, want %d", moved.ChannelID, chB.ID)
	}
	var added model.AccessPlanChannel
	if err := db.GetDB().WithContext(ctx).First(&added, 9302).Error; err != nil {
		t.Fatalf("expanded membership not persisted: %v", err)
	}
	if added.PlanID != sibling.ID || added.ChannelID != chC.ID {
		t.Fatalf("expanded membership = %+v", added)
	}
	for _, tc := range []struct {
		id     int
		before int
		name   string
	}{
		{chA.ID, beforeA, "old ownership A"},
		{chB.ID, beforeB, "new ownership B"},
		{chC.ID, beforeC, "expanded ownership C"},
	} {
		row, err := ChannelGet(tc.id, ctx)
		if err != nil {
			t.Fatal(err)
		}
		if row.ConfigRevision <= tc.before {
			t.Fatalf("%s revision did not advance: %d -> %d", tc.name, tc.before, row.ConfigRevision)
		}
	}
}

func containsInt(values []int, want int) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestWave3R3BackupRejectsMissingParentAccessPlan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(ch model.Channel) *model.DBDump
	}{
		{
			name: "access_plan_channels",
			build: func(ch model.Channel) *model.DBDump {
				return &model.DBDump{
					Version:            3,
					AccessPlanChannels: []model.AccessPlanChannel{{ID: 9401, PlanID: 999999, ChannelID: ch.ID}},
				}
			},
		},
		{
			name: "user_access_plans",
			build: func(model.Channel) *model.DBDump {
				return &model.DBDump{
					Version: 3,
					UserAccessPlans: []model.UserAccessPlan{
						{ID: 9402, UserID: 1, AccessPlanID: 999999, IsDefault: false},
					},
				}
			},
		},
		{
			name: "api_key_access_plans",
			build: func(model.Channel) *model.DBDump {
				return &model.DBDump{
					Version: 3,
					APIKeyAccessPlans: []model.APIKeyAccessPlan{
						{ID: 9403, APIKeyID: 1, AccessPlanID: 999999, IsDefault: false},
					},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			ch := wave3R3TestChannel(t, ctx, "wave3-r3-missing-parent")
			dump := tc.build(ch)
			_, err := DBImportIncremental(ctx, dump)
			if err == nil || !strings.Contains(err.Error(), "parent access plan 999999 not found") {
				t.Fatalf("missing parent access plan must reject import, got %v", err)
			}
			var members int64
			var users int64
			var keys int64
			if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlanChannel{}).Where("id = ?", 9401).Count(&members).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.GetDB().WithContext(ctx).Model(&model.UserAccessPlan{}).Where("id = ?", 9402).Count(&users).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.GetDB().WithContext(ctx).Model(&model.APIKeyAccessPlan{}).Where("id = ?", 9403).Count(&keys).Error; err != nil {
				t.Fatal(err)
			}
			if members != 0 || users != 0 || keys != 0 {
				t.Fatalf("rejected import persisted dangling children: members=%d users=%d keys=%d", members, users, keys)
			}
		})
	}
}

func TestWave3R3SharedProfileReplaceBumpsOldTargetChannelRevision(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	sibling := model.AccessPlan{
		Slug: "wave3-r3-shared-sibling", DisplayName: "Wave3 R3 Shared Sibling", Enabled: true,
		RouteProfileID: vip.RouteProfileID, BillingProfileID: vip.BillingProfileID,
	}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatalf("create sibling plan: %v", err)
	}
	oldCh := wave3R3TestChannel(t, ctx, "wave3-r3-shared-old")
	newCh := wave3R3TestChannel(t, ctx, "wave3-r3-shared-new")
	if _, err := AccessPlanUpdateRouteTargets(sibling.ID, []model.AccessRouteTarget{{
		RequestModel: "wave3-r3-shared-model", ChannelID: oldCh.ID, UpstreamModel: "shared-up",
		Priority: 1, Weight: 1, Enabled: true,
	}}, ctx); err != nil {
		t.Fatalf("seed sibling target on shared profile: %v", err)
	}
	beforeOld, err := ChannelGet(oldCh.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	beforeNew, err := ChannelGet(newCh.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AccessPlanUpdateRouteTargets(vip.ID, []model.AccessRouteTarget{{
		RequestModel: "wave3-r3-shared-model", ChannelID: newCh.ID, UpstreamModel: "shared-up",
		Priority: 1, Weight: 1, Enabled: true,
	}}, ctx); err != nil {
		t.Fatalf("replace shared profile targets: %v", err)
	}
	afterOld, err := ChannelGet(oldCh.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	afterNew, err := ChannelGet(newCh.ID, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterOld.ConfigRevision <= beforeOld.ConfigRevision {
		t.Fatalf("old shared-profile target channel revision did not advance: %d -> %d", beforeOld.ConfigRevision, afterOld.ConfigRevision)
	}
	if afterNew.ConfigRevision <= beforeNew.ConfigRevision {
		t.Fatalf("new target channel revision did not advance: %d -> %d", beforeNew.ConfigRevision, afterNew.ConfigRevision)
	}
	var oldRow, newRow model.Channel
	if err := db.GetDB().WithContext(ctx).First(&oldRow, oldCh.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().WithContext(ctx).First(&newRow, newCh.ID).Error; err != nil {
		t.Fatal(err)
	}
	if oldRow.ConfigRevision != afterOld.ConfigRevision || newRow.ConfigRevision != afterNew.ConfigRevision {
		t.Fatalf("cache/db revisions diverged: old cache=%d db=%d new cache=%d db=%d",
			afterOld.ConfigRevision, oldRow.ConfigRevision, afterNew.ConfigRevision, newRow.ConfigRevision)
	}
}
