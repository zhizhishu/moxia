package op

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestAssistantFailureRangeCalendarAndRolling(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		month      time.Month
		day, hours int
	}{{time.March, 9, 23}, {time.November, 2, 25}} {
		now := time.Date(2026, tc.month, tc.day, 0, 17, 12, 0, loc)
		midnight := time.Date(2026, tc.month, tc.day, 0, 0, 0, 0, loc)
		yesterday, err := assistantFailureRange(AssistantFailureQuery{Period: "yesterday"}, now)
		if err != nil || yesterday.End != midnight.Unix() || yesterday.End-yesterday.Start != int64(tc.hours*3600) {
			t.Fatalf("calendar day %+v, err=%v", yesterday, err)
		}
		today, err := assistantFailureRange(AssistantFailureQuery{Period: "today"}, now)
		if err != nil || today.Start != yesterday.End || today.End != midnight.AddDate(0, 0, 1).Unix() {
			t.Fatalf("today %+v, err=%v", today, err)
		}
		both, err := assistantFailureRange(AssistantFailureQuery{From: yesterday.FromDate, To: today.ToDate}, now)
		if err != nil || both.Start != yesterday.Start || both.End != today.End {
			t.Fatalf("inclusive dates %+v, err=%v", both, err)
		}
		rolling, err := assistantFailureRange(AssistantFailureQuery{Period: "last_24h"}, now)
		if err != nil || rolling.End != now.Unix()+1 || rolling.End-rolling.Start != 86400 || rolling.loc != loc {
			t.Fatalf("rolling interval %+v, err=%v", rolling, err)
		}
	}
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, loc)
	for _, q := range []AssistantFailureQuery{{}, {Period: "all"}, {Period: "today", UserID: -1}, {Period: "yesterday", From: "2026-11-01"},
		{From: "2026-10-30"}, {From: "2026-10-02", To: "2026-10-01"}, {From: "2026-11-01", To: "2026-11-03"},
		{From: "2026-01-01", To: "2026-10-01"}, {From: "20260201", To: "20260201"}} {
		if _, err := assistantFailureRange(q, now); err == nil {
			t.Fatalf("accepted %+v", q)
		}
	}
}

func TestAssistantFailuresRankAllUsersAndDedupe(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyStatsTimezone, "UTC"); err != nil {
		t.Fatal(err)
	}
	q := AssistantFailureQuery{From: "2023-05-01", To: "2023-05-01"}
	rng, err := ParseStatsRange(q.From, q.To)
	if err != nil {
		t.Fatal(err)
	}
	const highSpend = statsBreakdownMaxLimit + 1
	const winningID = 700
	const sample int64 = 9007199254741123
	var logs []model.RelayLog
	for i := 1; i <= highSpend; i++ {
		logs = append(logs, model.RelayLog{ID: int64(i), Time: rng.Start, UserID: i, Cost: 1000, ErrorStatus: 503})
	}
	if err := db.GetDB().CreateInBatches(&logs, 10).Error; err != nil {
		t.Fatal(err)
	}
	rows := []model.RelayLog{
		{ID: 1001, Time: rng.Start, UserID: winningID, ErrorCode: model.RelayLogErrorCodeClientCanceled, Error: "raw-fixture", RequestContent: "body-fixture"},
		{ID: 1002, Time: rng.Start + 1, UserID: winningID, ErrorCode: "https://raw-fixture.invalid", ErrorStatus: 429, TotalAttempts: 3},
		{ID: 1003, Time: rng.Start + 2, UserID: winningID, TotalAttempts: 3},
		{ID: 1004, Time: rng.Start + 3, UserID: winningID, TotalAttempts: 1},
		{ID: 1005, Time: rng.Start + 4, UserID: winningID, ErrorCode: "denied", ErrorStrategy: model.RelayLogErrorStrategyLocalValidation},
		{ID: 1006, Time: rng.Start - 1, UserID: winningID, ErrorStatus: 500},
		{ID: 1007, Time: rng.End, UserID: winningID, ErrorStatus: 500},
	}
	for i := int64(0); i < 4; i++ {
		rows = append(rows, model.RelayLog{ID: 2000 + i, Time: rng.Start + 5, ErrorStatus: 500})
	}
	if err := db.GetDB().CreateInBatches(&rows, 5).Error; err != nil {
		t.Fatal(err)
	}
	// Legacy status-only failure and retry success both predate backfill.
	if err := db.GetDB().Model(&model.RelayLog{}).Where("id IN ?", []int64{1002, 1003}).UpdateColumn("severity", 0).Error; err != nil {
		t.Fatal(err)
	}
	pending := model.RelayLog{ID: sample, Time: rng.End - 1, UserID: winningID, ErrorCode: model.RelayLogErrorCodeClientCanceledLegacy,
		TotalAttempts: 2, ErrorStatus: 499, ResponseContent: "body-fixture", RequestPath: "https://raw-fixture.invalid"}
	relayLogCacheLock.Lock()
	relayLogCache.add(rows[0], pending, rows[4], rows[6])
	relayLogCacheLock.Unlock()
	t.Cleanup(func() {
		relayLogCacheLock.Lock()
		relayLogCache = relayPendingRing{}
		relayLogCacheLock.Unlock()
	})
	spend, err := StatsBreakdownGet(ctx, rng, StatsByUser, statsBreakdownMaxLimit)
	if err != nil || spend.Others == nil {
		t.Fatalf("spend fixture: %v", err)
	}
	for _, row := range spend.Items {
		if row.ID == winningID {
			t.Fatal("bad fixture: winner must fall outside the spend leaderboard")
		}
	}
	got, err := AssistantFailures(ctx, q)
	if err != nil || got.Requests != highSpend+9 || got.Failed != highSpend+7 || got.Recovered != 1 ||
		got.Requests != spend.Total.Requests() || got.Failed != spend.Total.RequestFailed || got.UsersWithFailures != highSpend+1 ||
		got.TiedForFirst != 1 || len(got.Users) != 5 || got.Unassigned == nil || got.Unassigned.Failed != 4 {
		t.Fatalf("wrong totals/rank %+v, err=%v", got, err)
	}
	u := got.Users[0]
	if u.UserID != winningID || u.Requests != 5 || u.Failed != 3 || u.Recovered != 1 || got.Users[1].UserID != 1 ||
		len(u.Reasons) != 2 || u.Reasons[0].Category != "客户端取消" || u.Reasons[0].Count != 2 || !strings.Contains(u.Reasons[1].Category, "429") ||
		u.Sample == nil || u.Sample.LogID != "9007199254741123" || u.Sample.Time != "2023-05-01T23:59:59Z" || u.Sample.Attempts != 2 {
		t.Fatalf("wrong representative or merged buckets: %+v", u)
	}
	body, err := json.Marshal(got)
	if err != nil || strings.Contains(string(body), "fixture") || !strings.Contains(string(body), `"log_id":"9007199254741123"`) {
		t.Fatal("sensitive metadata or unsafe ID in result")
	}
	for _, uid := range []int{highSpend, winningID, 9999} {
		q.UserID = uid
		filtered, err := AssistantFailures(ctx, q)
		if err != nil || filtered.Unassigned != nil || filtered.FilterUserID != uid || len(filtered.Users) > 1 {
			t.Fatalf("filtered result %+v, err=%v", filtered, err)
		}
		want := map[int]int64{highSpend: 1, winningID: 3}[uid]
		if filtered.Failed != want || want == 0 && len(filtered.Users) != 0 || want > 0 && (len(filtered.Users) != 1 || filtered.Users[0].UserID != uid) {
			t.Fatalf("scope/cache mixup for %d: %+v", uid, filtered)
		}
	}
}

func TestAssistantFailureQueryUsesTimeIndex(t *testing.T) {
	ctx := setupRelayLogTest(t)
	rng := mustStatsRange(t, "2023-05-01", "2023-05-02", time.Date(2023, 5, 3, 0, 0, 0, 0, time.UTC))
	spec, err := assistantFailureSpec(rng, 90321)
	if err != nil {
		t.Fatal(err)
	}
	query, args := statsAggSQL(spec, rng, statsTimeIndexHint())
	for _, bad := range []string{"request_content", "response_content", "upstream_request_body", "request_path", "request_api_key_name", "user_name", "90321"} {
		if strings.Contains(query, bad) {
			t.Fatalf("unsafe or unbound failure query: %s", bad)
		}
	}
	var plan []struct{ Detail string }
	if err := db.GetDB().WithContext(ctx).Raw("EXPLAIN QUERY PLAN "+query, args...).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	bounded := false
	for _, step := range plan {
		if strings.Contains(step.Detail, "SCAN relay_logs") {
			t.Fatalf("unbounded query: %+v", plan)
		}
		if strings.Contains(step.Detail, statsTimeIndexName+" (time>? AND time<?)") {
			bounded = true
		}
	}
	if !bounded {
		t.Fatalf("no bounded time index: %+v", plan)
	}
}

func TestAssistantFailuresRetentionAndCoverage(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyStatsTimezone, "UTC"); err != nil {
		t.Fatal(err)
	}
	q := AssistantFailureQuery{From: "2022-01-01", To: "2022-01-01"}
	got, err := AssistantFailures(ctx, q)
	if err != nil || got.Coverage != "none" || got.Requests != 0 || len(got.Notes) == 0 {
		t.Fatalf("no coverage misreported: %+v, %v", got, err)
	}
	at := time.Date(2022, 1, 1, 8, 0, 0, 0, time.UTC).Unix()
	row := model.RelayLog{ID: 23, UserID: 7, Time: at, TotalAttempts: 2}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	got, err = AssistantFailures(ctx, q)
	if err != nil || got.Coverage != "partial" || got.Requests != 1 || got.Failed != 0 || got.Recovered != 1 || len(got.Users) != 0 {
		t.Fatalf("retry success was a failure: %+v, %v", got, err)
	}
	q.UserID = 7
	got, err = AssistantFailures(ctx, q)
	if err != nil || len(got.Users) != 1 || got.Users[0].Requests != 1 || got.Users[0].Sample != nil || got.TiedForFirst != 0 {
		t.Fatalf("explicit zero-failure user: %+v, %v", got, err)
	}
	rows := []model.RelayLog{{ID: 24, Time: at + 1, UserID: 7, ErrorStatus: 502}, {ID: 25, Time: at + 2, UserID: 8, ErrorStatus: 502}}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	deleteRelayLogBatch(t, []int64{23, 24, 25})
	got, err = AssistantFailures(ctx, q)
	if err != nil || got.Requests != 2 || got.Failed != 1 || got.FoldedFailed != 1 || got.FoldedRequests != 2 || got.Recovered != 0 ||
		len(got.Users) != 1 || got.Users[0].Sample != nil || len(got.Users[0].Reasons) != 0 || !strings.Contains(strings.Join(got.Notes, ""), "折叠") {
		t.Fatalf("rollup invented evidence or lost counts: %+v, %v", got, err)
	}
	q.UserID = 0
	got, err = AssistantFailures(ctx, q)
	if err != nil || got.TiedForFirst != 2 || len(got.Users) != 2 || got.Users[0].UserID != 7 || got.Users[1].UserID != 8 {
		t.Fatalf("tie lost: %+v, %v", got, err)
	}
}

func TestAssistantFailuresPartialRollupHours(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyStatsTimezone, "Asia/Kathmandu"); err != nil {
		t.Fatal(err)
	}
	q := AssistantFailureQuery{From: "2021-01-01", To: "2021-01-01", UserID: 7}
	rng, err := ParseStatsRange(q.From, q.To)
	if err != nil || rng.Start%3600 == 0 {
		t.Fatalf("expected fractional-hour zone, %v", err)
	}
	rows := []model.RelayLog{{ID: 1, UserID: 7, Time: rng.Start + 1, ErrorStatus: 500}, {ID: 2, UserID: 7, Time: rng.Start + 3600, ErrorStatus: 500},
		{ID: 3, UserID: 7, Time: rng.End + 1, ErrorStatus: 500}, {ID: 4, UserID: 7, Time: rng.End - 1, ErrorStatus: 500}}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	deleteRelayLogBatch(t, []int64{1, 2, 3})
	got, err := AssistantFailures(ctx, q)
	if err != nil || got.Coverage != "partial" || got.FoldedFailed != 1 || got.Failed != 2 || !strings.Contains(strings.Join(got.Notes, ""), "边界小时") ||
		len(got.Users) != 1 || got.Users[0].Sample == nil || got.Users[0].Sample.LogID != "4" {
		t.Fatalf("irregular boundary reported as exact: %+v, %v", got, err)
	}
}
