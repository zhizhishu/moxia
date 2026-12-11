package op

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/db/migrate"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestUsageReportFixtures(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := migrate.EnsureRelayLogUsageCoverIndex(db.GetDB()); err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 6, 14, 12, 0, 0, 0, loc)
	rng := mustStatsRange(t, "2026-06-13", "2026-06-14", now)
	logs := []model.RelayLog{
		{ID: 1, Time: rng.Start, UserID: 10, UserName: "alice", APIKeyID: 101, RequestAPIKeyName: "alice-demo", RequestModelName: "m1", Cost: 1.25, InputTokens: 100, OutputTokens: 20, CacheHitTokens: 60, CacheWriteTokens: 10, CacheInputTokens: 100},
		{ID: 2, Time: rng.Start + 86400, UserID: 10, UserName: "alice", APIKeyID: 102, RequestAPIKeyName: "alice-ci", RequestModelName: "m2", Cost: 2.5, Error: "fixture failure", ErrorStatus: 502, Severity: model.RelayLogSeverityError, InputTokens: 40},
		{ID: 3, Time: rng.Start + 86400 - 1, UserID: 20, UserName: "bob", APIKeyID: 201, RequestAPIKeyName: "bob-demo", ActualModelName: "m1", Cost: 4},
		{ID: 4, Time: rng.End - 1, UserID: 10, UserName: "alice", APIKeyID: 101, RequestAPIKeyName: "alice-demo", RequestModelName: "m1", Cost: 0, FinalInputCost: 99},
		{ID: 5, Time: rng.Start + 10, UserID: 10, RequestModelName: "ignored", Cost: 1000, ErrorStrategy: "STATS_COUNTED=false"},
		{ID: 6, Time: rng.Start - 1, UserID: 10, Cost: 1000},
		{ID: 7, Time: rng.End, UserID: 10, Cost: 1000},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Create(&[]model.APIKey{{ID: 101, UserID: 10, Name: "alice-demo", APIKey: "fake-a"}, {ID: 201, UserID: 20, Name: "bob-demo", APIKey: "fake-b"}}).Error; err != nil {
		t.Fatal(err)
	}
	admin := model.User{ID: 1, Role: model.UserRoleAdmin}
	for _, group := range []string{"user", "apikey", "model", "day"} {
		t.Run(group, func(t *testing.T) {
			r, err := UsageReportGet(ctx, admin, rng, UsageReportFilter{Group: group})
			if err != nil {
				t.Fatal(err)
			}
			wantRows := 2
			if group == "apikey" {
				wantRows = 3
			}
			if len(r.Rows) != wantRows || r.Summary.TotalCost != 7.75 || r.Summary.RequestSuccess != 3 || r.Summary.RequestFailed != 1 || r.Summary.CacheHitToken != 60 || r.Summary.CacheWriteToken != 10 {
				t.Fatalf("report: %+v", r)
			}
			var total model.StatsUsage
			for _, row := range r.Rows {
				total.Add(row.Usage)
				var sub model.StatsUsage
				for _, m := range row.Models {
					sub.Add(m.Usage)
				}
				if sub != row.Usage {
					t.Fatalf("subrows: %+v", row)
				}
			}
			if total != r.Summary {
				t.Fatalf("summary: %+v vs %+v", total, r.Summary)
			}
			if r.Daily[0].Date != "2026-06-13" || r.Daily[0].Cost != 5.25 || r.Daily[1].Cost != 2.5 || r.Daily[0].Models["m1"] != 5.25 {
				t.Fatalf("timezone boundary: %+v", r.Daily)
			}
			var b bytes.Buffer
			if err := WriteUsageReportCSV(&b, r); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(b.String(), "\xef\xbb\xbf") {
				t.Fatal("missing BOM")
			}
			csvRows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(b.String(), "\xef\xbb\xbf"))).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			for _, level := range []string{"group", "model"} {
				cost := 0.0
				requests := int64(0)
				for _, row := range csvRows[1:] {
					if row[0] != level {
						continue
					}
					v, _ := strconv.ParseFloat(row[11], 64)
					cost += v
					s, _ := strconv.ParseInt(row[4], 10, 64)
					f, _ := strconv.ParseInt(row[5], 10, 64)
					requests += s + f
				}
				if math.Abs(cost-r.Summary.TotalCost) > 1e-9 || requests != r.Summary.Requests() {
					t.Fatalf("CSV %s cost=%v requests=%v", level, cost, requests)
				}
			}
		})
	}
	alice := model.User{ID: 10, Role: model.UserRoleUser}
	r, err := UsageReportGet(ctx, alice, rng, UsageReportFilter{Group: "user", UserID: 20})
	if err != nil || len(r.Rows) != 1 || r.Rows[0].Name != "alice" || r.Summary.TotalCost != 3.75 {
		t.Fatalf("scope: %+v %v", r, err)
	}
	_, err = UsageReportGet(ctx, alice, rng, UsageReportFilter{Group: "apikey", APIKeyID: 201})
	if !errors.Is(err, ErrUsageReportForbidden) {
		t.Fatalf("foreign key: %v", err)
	}
	r, err = UsageReportGet(ctx, alice, rng, UsageReportFilter{Group: "apikey", APIKeyID: 101})
	if err != nil || r.Summary.TotalCost != 1.25 {
		t.Fatalf("own key: %+v %v", r, err)
	}
	r, err = UsageReportGet(ctx, admin, rng, UsageReportFilter{Group: "model", Model: "m2", UserID: 10})
	if err != nil || r.Summary.TotalCost != 2.5 {
		t.Fatalf("filters: %+v %v", r, err)
	}
	r, err = UsageReportGet(ctx, admin, rng, UsageReportFilter{Group: "day", Model: "absent"})
	if err != nil || len(r.Rows) != 0 || r.Summary.Requests() != 0 || len(r.Daily) != 2 {
		t.Fatalf("empty: %+v %v", r, err)
	}
	_, err = UsageReportGet(ctx, admin, rng, UsageReportFilter{Group: "invalid"})
	if err == nil {
		t.Fatal("invalid group accepted")
	}
	if err := WriteUsageReportCSV(brokenUsageWriter{}, r); err == nil {
		t.Fatal("writer error ignored")
	}
	var b bytes.Buffer
	_ = WriteUsageReportCSV(&b, model.UsageReport{Rows: []model.UsageReportRow{{ID: "1", Name: "=FAKE()"}}})
	if !strings.Contains(b.String(), "'=FAKE()") {
		t.Fatal("CSV formula not escaped")
	}
}

type brokenUsageWriter struct{}

func (brokenUsageWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestUsageReportRange(t *testing.T) {
	for preset, days := range map[string]int{"today": 1, "7d": 7, "30d": 30} {
		r, err := ParseUsageReportRange(preset, "", "")
		if err != nil || r.Days != days {
			t.Fatalf("%s: %+v %v", preset, r, err)
		}
	}
	for _, tc := range [][3]string{{"invalid", "", ""}, {"custom", "", ""}, {"custom", "2026-01-01", "2026-06-01"}} {
		if _, err := ParseUsageReportRange(tc[0], tc[1], tc[2]); err == nil {
			t.Fatalf("accepted %v", tc)
		}
	}
}

// Exercise the actual SQL builder and production migration rather than a hand-written
// approximation of the covering query. A bare INDEX search still opens table pages.
func TestUsageCoverPlansAndLegacy(t *testing.T) {
	ctx := setupRelayLogTest(t)
	conn := db.GetDB().WithContext(ctx)
	if conn.Dialector.Name() != "sqlite" {
		t.Skip("SQLite EXPLAIN QUERY PLAN")
	}
	// AfterAutoMigrate consumes its process-wide registry on the first InitDB.
	// Install the production index on this test's fresh database as well.
	if err := migrate.EnsureRelayLogUsageCoverIndex(conn); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	rng := mustStatsRange(t, "2026-06-14", "2026-06-14", now)
	if err := conn.Create(&model.RelayLog{ID: 1, Time: rng.Start, UserID: 11, Cost: 2, Severity: model.RelayLogSeveritySuccess}).Error; err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"usage", StatsByUser, StatsByAPIKey, StatsByModel, StatsByHour, "user-trend", StatsByChannel, StatsByPlan} {
		spec := statsUserDaySpec(rng)
		if kind != "user-trend" && kind != "usage" {
			var err error
			spec, err = statsAggSpecFor(kind, rng)
			if err != nil {
				t.Fatal(err)
			}
		}
		if kind == "usage" {
			spec.k2, spec.k2Args = statsModelKeySQL, nil
		}
		hint, failed, err := statsQueryPlan(conn, statsScope{kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		query, args := statsAggQuery(spec, rng, hint, failed, kind == "usage")
		var plan []struct{ Detail string }
		if err := conn.Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&plan).Error; err != nil {
			t.Fatal(err)
		}
		want := "USING COVERING INDEX " + statsUsageIndexName + " (time>? AND time<?)"
		if kind == StatsByChannel || kind == StatsByPlan {
			want = "USING INDEX " + statsTimeIndexName + " (time>? AND time<?)"
		}
		found := false
		for _, p := range plan {
			if strings.Contains(p.Detail, want) {
				found = true
			}
			if strings.Contains(p.Detail, "SCAN relay_logs") {
				t.Fatalf("%s: unexpected full scan: %+v", kind, plan)
			}
		}
		if !found {
			t.Fatalf("%s expected %s: %+v", kind, want, plan)
		}
	}
	if err := conn.Create(&model.RelayLog{ID: 2, Time: rng.Start, UserID: 11, ErrorCode: "fixture_error", Severity: model.RelayLogSeverityUnset}).Error; err != nil {
		t.Fatal(err)
	}
	// The create hook always classifies new writes. Recreate a pre-backfill row.
	if err := conn.Exec("UPDATE relay_logs SET severity = 0 WHERE id = ?", 2).Error; err != nil {
		t.Fatal(err)
	}
	scope := statsScope{kind: "usage"}
	hint, failed, err := statsQueryPlan(conn, scope)
	if err != nil || failed != statsFailedSQL || hint != " INDEXED BY "+statsTimeIndexName {
		t.Fatalf("legacy path: %q %q %v", hint, failed, err)
	}
	actor := model.User{ID: 11, Role: model.UserRoleUser}
	for _, index := range []string{"", statsUsageIndexName, statsTimeIndexName} {
		if index != "" {
			if err := conn.Exec("DROP INDEX " + index).Error; err != nil {
				t.Fatal(err)
			}
		}
		// Change group to avoid accidentally satisfying the fallback test from cache.
		group := map[string]string{"": "user", statsUsageIndexName: "model", statsTimeIndexName: "day"}[index]
		got, err := UsageReportGet(ctx, actor, rng, UsageReportFilter{Group: group})
		if err != nil || got.Summary.RequestFailed != 1 || got.Summary.RequestSuccess != 1 {
			t.Fatalf("after drop %q: %+v %v", index, got, err)
		}
	}
}

func TestUsageReportCacheScopeAndRetention(t *testing.T) {
	ctx := setupRelayLogTest(t)
	conn := db.GetDB()
	if err := migrate.EnsureRelayLogUsageCoverIndex(conn); err != nil {
		t.Fatal(err)
	}
	loc := time.FixedZone("report-zone", 8*3600)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, loc)
	rng := mustStatsRange(t, "2026-06-15", "2026-06-15", now)
	actor := model.User{ID: 71, Role: model.UserRoleUser}
	admin := model.User{ID: 71, Role: model.UserRoleAdmin} // same ID, different scope
	if err := conn.Create(&model.APIKey{ID: 401, UserID: 71, APIKey: "synthetic", Name: "fixture-key"}).Error; err != nil {
		t.Fatal(err)
	}
	logs := []model.RelayLog{
		{ID: 1, UserID: 72, Time: rng.Start - 86400*2, Severity: model.RelayLogSeveritySuccess},
		{ID: 2, UserID: 71, Time: rng.Start - 3600*22, Severity: model.RelayLogSeveritySuccess},
		{ID: 3, UserID: 71, APIKeyID: 401, Cost: 3, Time: rng.Start, Severity: model.RelayLogSeveritySuccess},
		{ID: 4, UserID: 72, Cost: 2, Time: rng.Start, Severity: model.RelayLogSeveritySuccess},
	}
	if err := conn.Create(&logs).Error; err != nil {
		t.Fatal(err)
	}
	f := UsageReportFilter{Group: "user", APIKeyID: 401}
	r, err := UsageReportGet(ctx, actor, rng, f)
	if err != nil || r.OldestLogTime != logs[1].Time || r.OldestLogDate != "2026-06-14" || r.Summary.TotalCost != 3 {
		t.Fatalf("actor retained history: %+v %v", r, err)
	}
	r, err = UsageReportGet(ctx, admin, rng, f)
	if err != nil || r.OldestLogTime != logs[0].Time || r.OldestLogDate != "2026-06-13" {
		t.Fatalf("admin retained history: %+v %v", r, err)
	}
	// Reports are rebuilt; mutating a returned map cannot affect the next caller.
	r.Daily[0].Models["unknown"] = 1000
	r, err = UsageReportGet(ctx, admin, rng, f)
	if err != nil || r.Daily[0].Models["unknown"] != 3 {
		t.Fatalf("mutable cache result: %+v %v", r, err)
	}
	if err := conn.Model(&model.APIKey{}).Where("id = ?", 401).Update("user_id", 72).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := UsageReportGet(ctx, actor, rng, f); !errors.Is(err, ErrUsageReportForbidden) {
		t.Fatalf("cache bypassed ownership check: %v", err)
	}
	all := UsageReportFilter{Group: "user"}
	r, err = UsageReportGet(ctx, admin, rng, all)
	if err != nil || r.Summary.TotalCost != 5 {
		t.Fatalf("initial aggregate: %+v %v", r, err)
	}
	if err := conn.Create(&model.RelayLog{ID: 5, UserID: 72, Time: rng.Start, Cost: 4, Severity: model.RelayLogSeveritySuccess}).Error; err != nil {
		t.Fatal(err)
	}
	r, err = UsageReportGet(ctx, admin, rng, all)
	if err != nil || r.Summary.TotalCost != 9 {
		t.Fatalf("stale watermark: %+v %v", r, err)
	}
	// Delete a user's older rows without changing MAX(id). 删除前折叠进 stats_usage_rollups，
	// 所以清空日志不再抹掉用量：admin 看到的还是 3 + 2 + 4 = 9（id2 本就在报表区间外）。
	if err := RelayLogClear(ctx, &model.RelayLogScope{UserID: 71}); err != nil {
		t.Fatal(err)
	}
	r, err = UsageReportGet(ctx, admin, rng, all)
	if err != nil || r.Summary.TotalCost != 9 {
		t.Fatalf("rollup after clear: %+v %v", r, err)
	}
	// actor 只剩折叠用量：本区间 3，最早时间来自区间外的那条折叠行。
	r, err = UsageReportGet(ctx, actor, rng, all)
	if err != nil || r.Summary.TotalCost != 3 || r.OldestLogTime != logs[1].Time || r.OldestLogDate != "2026-06-14" {
		t.Fatalf("actor rollup after clear: %+v %v", r, err)
	}
}

func TestStatsCacheCoalescesAndBounds(t *testing.T) {
	c := statsCache{entries: map[statsCacheKey]statsEntry{}, flights: map[statsCacheKey]*statsFlight{}}
	ctx := context.Background()
	var calls atomic.Int32
	start, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	key := statsCacheKey{}
	load := func() (statsSnapshot, error) {
		if calls.Add(1) == 1 {
			close(start)
		}
		<-release
		return statsSnapshot{oldest: 123}, nil
	}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := c.get(ctx, key, load)
			if err != nil || got.oldest != 123 {
				t.Errorf("flight: %+v %v", got, err)
			}
		}()
	}
	<-start
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	_, err := c.get(waitCtx, key, func() (statsSnapshot, error) {
		t.Error("waiting caller launched duplicate scan")
		return statsSnapshot{}, nil
	})
	close(release)
	wg.Wait()
	if !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 1 {
		t.Fatalf("coalescing: calls=%d err=%v", calls.Load(), err)
	}
	entry := c.entries[key]
	entry.expires = time.Now().Add(-time.Second)
	c.entries[key] = entry
	if _, err := c.get(ctx, key, load); err != nil || calls.Load() != 2 {
		t.Fatalf("expiry: calls=%d err=%v", calls.Load(), err)
	}
	for i := 0; i < statsCacheCapacity+4; i++ {
		key.actor = i
		if _, err := c.get(ctx, key, load); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.entries) != statsCacheCapacity || len(c.flights) != 0 {
		t.Fatalf("cache leaked: %d entries, %d flights", len(c.entries), len(c.flights))
	}
}
