package op

import (
	"reflect"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestUserAndKeyUsageRetentionSnapshots(t *testing.T) {
	ctx := setupUserTest(t)
	user := newAdminTestUser(t, ctx, "usage-rollup", model.UserRoleUser, 0)
	const a, b = 93301, 93302
	for _, id := range []int{a, b} {
		old, ok := apiKeyCache.Get(id)
		apiKeyCache.Set(id, model.APIKey{ID: id, UserID: user.ID})
		t.Cleanup(func() {
			if ok {
				apiKeyCache.Set(id, old)
			} else {
				apiKeyCache.Del(id)
			}
		})
	}
	now := time.Date(2026, 10, 31, 2, 30, 0, 0, time.UTC)
	day := func(back int) int64 { return now.AddDate(0, 0, -back).Unix() }
	rows := []model.RelayLog{
		{ID: 1, Time: day(0), UserID: user.ID, APIKeyID: a, RequestModelName: "alpha", InputTokens: 10, OutputTokens: 2, Cost: 1.5},
		// Yesterday in UTC, today in CST.
		{ID: 2, Time: now.Add(-9 * time.Hour).Unix(), UserID: user.ID, APIKeyID: b, ActualModelName: "beta", InputTokens: 20, OutputTokens: 4, Cost: 0.25},
		{ID: 3, Time: day(3), UserID: user.ID, APIKeyID: a, RequestModelName: "alpha", InputTokens: 30, OutputTokens: 6, Error: "upstream 502",
			FinalInputCost: 0.25, FinalOutputCost: 0.5, FinalCacheReadCost: 0.125, FinalCacheWriteCost: 0.125},
		{ID: 4, Time: day(10), UserID: user.ID, APIKeyID: a, RequestModelName: "alpha", InputTokens: 40, OutputTokens: 8, Cost: 2},
		// Two same-model/same-hour records with distinct channel dimensions.
		{ID: 5, Time: day(10) + 60, UserID: user.ID, APIKeyID: a, ChannelId: 45, BillingModel: "alpha", InputTokens: 5, OutputTokens: 1, Cost: 0.5},
		{ID: 6, Time: day(25), UserID: user.ID, APIKeyID: b, ActualModelName: "beta", InputTokens: 50, OutputTokens: 10,
			Error: "upstream 503", FinalInputCost: 1, FinalOutputCost: 2, FinalCacheReadCost: 0.5, FinalCacheWriteCost: 0.5},
		{ID: 7, Time: day(40), UserID: user.ID, APIKeyID: a, InputTokens: 60, OutputTokens: 12, Cost: 8},
		// A canceled live row must be excluded even without a stats_counted marker.
		{ID: 8, Time: day(0), UserID: user.ID, APIKeyID: a, ErrorCode: "octopus_client_canceled", Cost: 1024},
		{ID: 9, Time: day(10), UserID: user.ID, APIKeyID: a, ErrorStrategy: statsNotCountedMarker, Cost: 2048},
		{ID: 10, Time: day(25), UserID: user.ID + 100, APIKeyID: b + 100, Cost: 4096},
		{ID: 11, Time: day(25), UserID: user.ID, APIKeyID: b, ErrorCode: "octopus_client_canceled", ErrorStrategy: statsNotCountedMarker, Cost: 8192},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	relayLogCacheLock.Lock()
	original := relayLogCache
	relayLogCache = relayRingForTest([]model.RelayLog{
		rows[0], // Already persisted. Count it exactly once.
		{ID: 12, Time: day(0), UserID: user.ID, APIKeyID: a, BillingModel: "alpha", InputTokens: 7, OutputTokens: 1, Cost: 0.75},
		{ID: 13, Time: day(0), UserID: user.ID, APIKeyID: b, ErrorStrategy: statsNotCountedMarker, Cost: 1024},
	})
	relayLogCacheLock.Unlock()
	t.Cleanup(func() {
		relayLogCacheLock.Lock()
		relayLogCache = original
		relayLogCacheLock.Unlock()
	})

	capture := func() map[string]model.UserUsageResponse {
		t.Helper()
		got := map[string]model.UserUsageResponse{}
		for _, loc := range []*time.Location{time.UTC, time.FixedZone("CST", 8*3600)} {
			local := now.In(loc)
			for _, span := range []string{"today", "7d", "30d", "all"} {
				u, err := userUsageAt(user.ID, span, local, ctx)
				if err != nil {
					t.Fatalf("user %v %s: %v", loc, span, err)
				}
				got[loc.String()+"/user/"+span] = u
				for _, key := range []struct {
					id   int
					name string
				}{{a, "a"}, {b, "b"}} {
					k, err := apiKeyUsageAt(key.id, span, user, local, ctx)
					if err != nil {
						t.Fatalf("key %s %v %s: %v", key.name, loc, span, err)
					}
					got[loc.String()+"/"+key.name+"/"+span] = k
				}
			}
		}
		return got
	}
	before := capture()
	all := before["UTC/user/all"]
	if all.RequestSuccess != 6 || all.RequestFailed != 2 || all.InputTokens != 222 || all.OutputTokens != 44 || all.TotalCost != 18 {
		t.Fatalf("wrong fixture totals: %+v", all)
	}
	if before["UTC/user/today"].TotalCost != 2.25 || before["CST/user/today"].TotalCost != 2.5 ||
		before["UTC/user/7d"].TotalCost != 3.5 || before["UTC/user/30d"].TotalCost != 10 ||
		before["UTC/a/all"].TotalCost != 13.75 || before["UTC/b/all"].TotalCost != 4.25 {
		t.Fatalf("wrong range or scope: %+v", before)
	}
	if len(all.Daily) != 30 || all.Daily[19].Requests != 2 || all.Daily[19].Cost != 2.5 || len(all.TopModels) != 3 {
		t.Fatalf("wrong aggregation: %+v", all)
	}
	cutoff := now.AddDate(0, 0, -7).Unix()
	if err := relayLogDeleteExpiredBefore(ctx, cutoff); err != nil {
		t.Fatal(err)
	}
	var remaining, groups int64
	if err := db.GetReadDB().Model(&model.RelayLog{}).Where("time < ?", cutoff).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("unfolded old rows: %d, err %v", remaining, err)
	}
	if err := db.GetReadDB().Model(&model.StatsUsageRollup{}).Where("user_id = ?", user.ID).Count(&groups).Error; err != nil || groups != 4 {
		t.Fatalf("unexpected folded groups: %d, err %v", groups, err)
	}
	after := capture()
	for key, want := range before {
		if got := after[key]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s changed after folding:\n got %+v\nwant %+v", key, got, want)
		}
	}
	// Exhaust all retry attempts while the sequence is odd. A successful
	// partial report here would silently omit the one not-yet-persisted row.
	if err := statsRollupWrite(func() error {
		_, err := userUsageAt(user.ID, "all", now, ctx)
		if err == nil {
			t.Fatal("unstable snapshot returned a successful partial total")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
