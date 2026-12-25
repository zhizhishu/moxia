package op

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func TestWave3R3ConcurrentChannelKeyFlushesCannotOverwriteNewerStats(t *testing.T) {
	ctx := setupChannelImportTest(t)
	ch := wave3R3TestChannel(t, ctx, "wave3-r3-double-flush")
	key := ch.Keys[0]
	const firstUsedAt = int64(1718001001)
	const secondUsedAt = int64(1718001002)
	if err := ChannelKeyRecordUse(key, 429, firstUsedAt, 1.5); err != nil {
		t.Fatal(err)
	}

	flush1AtSnapshot := make(chan struct{})
	releaseFlush1 := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFlush1) }) }
	var snapshotCalls atomic.Int32
	channelKeyFlushSnapshotReadHook = func(id int) {
		if id != key.ID {
			return
		}
		if snapshotCalls.Add(1) == 1 {
			close(flush1AtSnapshot)
			<-releaseFlush1
		}
	}
	flush2AtBoundary := make(chan struct{})
	var boundaryOnce sync.Once
	t.Cleanup(func() {
		channelKeyFlushSnapshotReadHook = nil
		channelKeyFlushBeforeLockHook = nil
		release()
	})

	flush1Done := make(chan error, 1)
	go func() { flush1Done <- ChannelKeySaveDB(ctx) }()
	select {
	case <-flush1AtSnapshot:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("watchdog: first flush never reached the snapshot barrier")
	}

	if err := ChannelKeyRecordUse(key, 200, secondUsedAt, 5.0); err != nil {
		release()
		t.Fatal(err)
	}

	channelKeyFlushBeforeLockHook = func() {
		boundaryOnce.Do(func() { close(flush2AtBoundary) })
	}
	flush2Done := make(chan error, 1)
	go func() { flush2Done <- ChannelKeySaveDB(ctx) }()
	select {
	case <-flush2AtBoundary:
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("watchdog: second flush never reached the flush boundary")
	}

	if channelKeyFlushMu.TryLock() {
		// A serialization-free path: let the newer flush commit and clear dirty
		// first, then release the stale snapshot to attempt the overwrite.
		channelKeyFlushMu.Unlock()
		select {
		case err := <-flush2Done:
			if err != nil {
				release()
				t.Fatalf("second flush: %v", err)
			}
		case <-time.After(5 * time.Second):
			release()
			t.Fatal("watchdog: second flush did not finish")
		}
		release()
		select {
		case err := <-flush1Done:
			if err != nil {
				t.Fatalf("first flush: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("watchdog: first flush did not finish")
		}
	} else {
		select {
		case err := <-flush2Done:
			release()
			t.Fatalf("second flush completed while first held an older snapshot: %v", err)
		default:
		}
		release()
		for _, wait := range []struct {
			name string
			done chan error
		}{
			{"first", flush1Done},
			{"second", flush2Done},
		} {
			select {
			case err := <-wait.done:
				if err != nil {
					t.Fatalf("%s flush: %v", wait.name, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("watchdog: %s flush did not finish", wait.name)
			}
		}
	}

	var row model.ChannelKey
	if err := db.GetDB().WithContext(ctx).First(&row, key.ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.TotalCost != 6.5 || row.StatusCode != 200 || row.LastUseTimeStamp != secondUsedAt {
		t.Fatalf("older flush overwrote newer key stats: db=%+v", row)
	}
	live, ok := channelKeyCache.Get(key.ID)
	if !ok || live.TotalCost != 6.5 || live.StatusCode != 200 || live.LastUseTimeStamp != secondUsedAt {
		t.Fatalf("key cache diverged after concurrent flush: %+v ok=%v", live, ok)
	}
	if dirty := snapshotChannelKeyDirty(); len(dirty) != 0 {
		t.Fatalf("successful flushes left dirty keys: %v", dirty)
	}
}

func TestWave3R3BackupRejectsNonPositiveParentAccessPlan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		planID int
		build  func(ch model.Channel, planID int) *model.DBDump
	}{
		{
			name:   "access_plan_channels_zero",
			planID: 0,
			build: func(ch model.Channel, planID int) *model.DBDump {
				return &model.DBDump{Version: 3, AccessPlanChannels: []model.AccessPlanChannel{
					{ID: 9411, PlanID: planID, ChannelID: ch.ID},
				}}
			},
		},
		{
			name:   "access_plan_channels_negative",
			planID: -7,
			build: func(ch model.Channel, planID int) *model.DBDump {
				return &model.DBDump{Version: 3, AccessPlanChannels: []model.AccessPlanChannel{
					{ID: 9412, PlanID: planID, ChannelID: ch.ID},
				}}
			},
		},
		{
			name:   "user_access_plans_zero",
			planID: 0,
			build: func(_ model.Channel, planID int) *model.DBDump {
				return &model.DBDump{Version: 3, UserAccessPlans: []model.UserAccessPlan{
					{ID: 9413, UserID: 1, AccessPlanID: planID},
				}}
			},
		},
		{
			name:   "user_access_plans_negative",
			planID: -3,
			build: func(_ model.Channel, planID int) *model.DBDump {
				return &model.DBDump{Version: 3, UserAccessPlans: []model.UserAccessPlan{
					{ID: 9414, UserID: 1, AccessPlanID: planID},
				}}
			},
		},
		{
			name:   "api_key_access_plans_zero",
			planID: 0,
			build: func(_ model.Channel, planID int) *model.DBDump {
				return &model.DBDump{Version: 3, APIKeyAccessPlans: []model.APIKeyAccessPlan{
					{ID: 9415, APIKeyID: 1, AccessPlanID: planID},
				}}
			},
		},
		{
			name:   "api_key_access_plans_negative",
			planID: -9,
			build: func(_ model.Channel, planID int) *model.DBDump {
				return &model.DBDump{Version: 3, APIKeyAccessPlans: []model.APIKeyAccessPlan{
					{ID: 9416, APIKeyID: 1, AccessPlanID: planID},
				}}
			},
		},
		{
			name:   "access_route_targets_zero_rule",
			planID: 0,
			build: func(ch model.Channel, _ int) *model.DBDump {
				return &model.DBDump{Version: 3, AccessRouteTargets: []model.AccessRouteTarget{
					{ID: 9417, RouteRuleID: 0, ChannelID: ch.ID, UpstreamModel: "up", Priority: 1, Weight: 1, Enabled: true},
				}}
			},
		},
		{
			name:   "access_route_targets_negative_rule",
			planID: 0,
			build: func(ch model.Channel, _ int) *model.DBDump {
				return &model.DBDump{Version: 3, AccessRouteTargets: []model.AccessRouteTarget{
					{ID: 9418, RouteRuleID: -4, ChannelID: ch.ID, UpstreamModel: "up", Priority: 1, Weight: 1, Enabled: true},
				}}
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
			ch := wave3R3TestChannel(t, ctx, "wave3-r3-nonpositive-parent")
			dump := tc.build(ch, tc.planID)
			_, err := DBImportIncremental(ctx, dump)
			if err == nil {
				t.Fatal("non-positive parent id must reject import")
			}
			if tc.planID <= 0 && !strings.Contains(err.Error(), "invalid parent") {
				t.Fatalf("error = %v, want invalid parent rejection", err)
			}
			var members, users, keys, targets int64
			if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlanChannel{}).Where("id IN ?", []int{9411, 9412}).Count(&members).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.GetDB().WithContext(ctx).Model(&model.UserAccessPlan{}).Where("id IN ?", []int{9413, 9414}).Count(&users).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.GetDB().WithContext(ctx).Model(&model.APIKeyAccessPlan{}).Where("id IN ?", []int{9415, 9416}).Count(&keys).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteTarget{}).Where("id IN ?", []int{9417, 9418}).Count(&targets).Error; err != nil {
				t.Fatal(err)
			}
			if members != 0 || users != 0 || keys != 0 || targets != 0 {
				t.Fatalf("rejected import persisted children: members=%d users=%d keys=%d targets=%d", members, users, keys, targets)
			}
		})
	}
}

func TestWave3R3BackupBindingAndTargetOnlyLockParentScope(t *testing.T) {
	t.Run("binding_only_locks_parent_plan_and_profile", func(t *testing.T) {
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
		var lockedPlans, lockedProfiles []int
		importedAccessScopeLockHook = func(planIDs, profileIDs, channelIDs []int) {
			lockedPlans = append([]int(nil), planIDs...)
			lockedProfiles = append([]int(nil), profileIDs...)
		}
		t.Cleanup(func() { importedAccessScopeLockHook = nil })
		dump := &model.DBDump{
			Version: 3,
			UserAccessPlans: []model.UserAccessPlan{
				{ID: 9421, UserID: 1, AccessPlanID: vip.ID, IsDefault: false},
			},
		}
		if _, err := DBImportIncremental(ctx, dump); err != nil {
			t.Fatalf("binding-only import: %v", err)
		}
		if !containsInt(lockedPlans, vip.ID) {
			t.Fatalf("binding-only import did not lock parent plan %d: %v", vip.ID, lockedPlans)
		}
		if !containsInt(lockedProfiles, vip.RouteProfileID) {
			t.Fatalf("binding-only import did not lock parent profile %d: %v", vip.RouteProfileID, lockedProfiles)
		}
		var row model.UserAccessPlan
		if err := db.GetDB().WithContext(ctx).First(&row, 9421).Error; err != nil {
			t.Fatal(err)
		}
		if row.AccessPlanID != vip.ID || row.UserID != 1 {
			t.Fatalf("binding row = %+v", row)
		}
	})

	t.Run("target_only_locks_new_rule_parent_profile_and_plan", func(t *testing.T) {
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
		ch := wave3R3TestChannel(t, ctx, "wave3-r3-target-only")
		rule := model.AccessRouteRule{RouteProfileID: vip.RouteProfileID, RequestModel: "wave3-r3-target-only-model"}
		if err := db.GetDB().WithContext(ctx).Create(&rule).Error; err != nil {
			t.Fatalf("seed route rule: %v", err)
		}
		var lockedPlans, lockedProfiles, lockedChannels []int
		importedAccessScopeLockHook = func(planIDs, profileIDs, channelIDs []int) {
			lockedPlans = append([]int(nil), planIDs...)
			lockedProfiles = append([]int(nil), profileIDs...)
			lockedChannels = append([]int(nil), channelIDs...)
		}
		t.Cleanup(func() { importedAccessScopeLockHook = nil })
		dump := &model.DBDump{
			Version: 3,
			AccessRouteTargets: []model.AccessRouteTarget{
				{ID: 9422, RouteRuleID: rule.ID, ChannelID: ch.ID, UpstreamModel: "wave3-r3-target-only-up", Priority: 1, Weight: 1, Enabled: true},
			},
		}
		if _, err := DBImportIncremental(ctx, dump); err != nil {
			t.Fatalf("target-only import: %v", err)
		}
		if !containsInt(lockedPlans, vip.ID) {
			t.Fatalf("target-only import did not lock parent plan %d: %v", vip.ID, lockedPlans)
		}
		if !containsInt(lockedProfiles, vip.RouteProfileID) {
			t.Fatalf("target-only import did not lock parent profile %d: %v", vip.RouteProfileID, lockedProfiles)
		}
		if !containsInt(lockedChannels, ch.ID) {
			t.Fatalf("target-only import did not lock target channel %d: %v", ch.ID, lockedChannels)
		}
		var row model.AccessRouteTarget
		if err := db.GetDB().WithContext(ctx).First(&row, 9422).Error; err != nil {
			t.Fatal(err)
		}
		if row.RouteRuleID != rule.ID || row.ChannelID != ch.ID || row.UpstreamModel != "wave3-r3-target-only-up" {
			t.Fatalf("target row = %+v", row)
		}
	})
}

func TestWave3R3BackupValidatesParentAfterLock(t *testing.T) {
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
	importedAccessPlanBeforeValidateHook = func(tx *gorm.DB) {
		if err := tx.Where("id = ?", vip.ID).Delete(&model.AccessPlan{}).Error; err != nil {
			t.Errorf("delete parent inside locked tx: %v", err)
		}
	}
	t.Cleanup(func() { importedAccessPlanBeforeValidateHook = nil })
	dump := &model.DBDump{
		Version: 3,
		UserAccessPlans: []model.UserAccessPlan{
			{ID: 9431, UserID: 1, AccessPlanID: vip.ID, IsDefault: false},
		},
	}
	_, err := DBImportIncremental(ctx, dump)
	if err == nil || !strings.Contains(err.Error(), "parent access plan") {
		t.Fatalf("deleted parent after lock must reject import, got %v", err)
	}
	var bindingCount int64
	if err := db.GetDB().WithContext(ctx).Model(&model.UserAccessPlan{}).Where("id = ?", 9431).Count(&bindingCount).Error; err != nil {
		t.Fatal(err)
	}
	if bindingCount != 0 {
		t.Fatalf("rejected import persisted binding count=%d", bindingCount)
	}
	var planCount int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("id = ?", vip.ID).Count(&planCount).Error; err != nil {
		t.Fatal(err)
	}
	if planCount != 1 {
		t.Fatalf("failed import did not roll back parent delete: plan count=%d", planCount)
	}
}
