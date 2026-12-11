package op

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 本文件固定“删日志前后统计不变”的契约：删除流程把用量折叠进 stats_usage_rollups，
// 读侧把 relay_logs 与汇总表合起来算，一条请求只能在一边。

func rollupRows(t *testing.T) []model.StatsUsageRollup {
	t.Helper()
	var rows []model.StatsUsageRollup
	if err := db.GetDB().Order("bucket_hour, user_id, api_key_id, channel_id, plan_id, model_name").Find(&rows).Error; err != nil {
		t.Fatalf("read stats_usage_rollups: %v", err)
	}
	return rows
}

// statsViews 是同一套统计口径在某一刻的完整快照；OldestLogTime 单独处理（删日志后它会变早）。
type statsViews struct {
	breakdown map[string]model.StatsBreakdown
	hour      model.StatsBreakdown
	trend     model.StatsUserTrend
	reports   map[string]model.UsageReport
	oldest    int64
}

func captureStatsViews(t *testing.T, ctx context.Context, week, day StatsRange, actor, admin model.User) statsViews {
	t.Helper()
	out := statsViews{
		breakdown: make(map[string]model.StatsBreakdown),
		reports:   make(map[string]model.UsageReport),
	}
	for _, by := range []string{StatsByModel, StatsByChannel, StatsByPlan, StatsByUser, StatsByAPIKey} {
		got, err := StatsBreakdownGet(ctx, week, by, 0)
		if err != nil {
			t.Fatalf("breakdown %s: %v", by, err)
		}
		got.OldestLogTime = 0
		out.breakdown[by] = got
	}
	hour, err := StatsBreakdownGet(ctx, day, StatsByHour, 0)
	if err != nil {
		t.Fatalf("breakdown hour: %v", err)
	}
	hour.OldestLogTime = 0
	out.hour = hour
	trend, err := StatsUserTrendGet(ctx, week, 10)
	if err != nil {
		t.Fatalf("user trend: %v", err)
	}
	trend.OldestLogTime = 0
	out.trend = trend
	for _, c := range []struct {
		name   string
		actor  model.User
		filter UsageReportFilter
	}{
		{"day", admin, UsageReportFilter{Group: "day"}},
		{"user", admin, UsageReportFilter{Group: "user"}},
		{"apikey", admin, UsageReportFilter{Group: "apikey"}},
		{"model", admin, UsageReportFilter{Group: "model"}},
		{"model-filter", admin, UsageReportFilter{Group: "model", Model: "m1", UserID: 10}},
		{"key-filter", admin, UsageReportFilter{Group: "apikey", APIKeyID: 101}},
		{"user-filter", admin, UsageReportFilter{Group: "user", UserID: 20}},
		{"self", actor, UsageReportFilter{Group: "user"}},
	} {
		report, err := UsageReportGet(ctx, c.actor, week, c.filter)
		if err != nil {
			t.Fatalf("usage report %s: %v", c.name, err)
		}
		report.OldestLogTime = 0
		report.OldestLogDate = ""
		out.reports[c.name] = report
	}
	if out.oldest, err = statsOldestLogTime(ctx); err != nil {
		t.Fatalf("oldest log time: %v", err)
	}
	return out
}

func (v statsViews) assertEqual(t *testing.T, other statsViews) {
	t.Helper()
	if !reflect.DeepEqual(v.breakdown, other.breakdown) {
		t.Fatalf("breakdown changed after log deletion:\nbefore=%+v\nafter=%+v", v.breakdown, other.breakdown)
	}
	if !reflect.DeepEqual(v.hour, other.hour) {
		t.Fatalf("hour breakdown changed after log deletion:\nbefore=%+v\nafter=%+v", v.hour, other.hour)
	}
	if !reflect.DeepEqual(v.trend, other.trend) {
		t.Fatalf("user trend changed after log deletion:\nbefore=%+v\nafter=%+v", v.trend, other.trend)
	}
	if !reflect.DeepEqual(v.reports, other.reports) {
		t.Fatalf("usage report changed after log deletion:\nbefore=%+v\nafter=%+v", v.reports, other.reports)
	}
}

func deleteRelayLogBatch(t *testing.T, ids []int64) {
	t.Helper()
	if err := statsRollupWrite(func() error {
		return db.GetDB().Transaction(func(tx *gorm.DB) error { return relayLogDeleteBatchTx(tx, ids) })
	}); err != nil {
		t.Fatalf("delete relay log batch %v: %v", ids, err)
	}
}

// 按保留天数删光全部日志：仪表盘各维度、前 N 名趋势、用量报表的合计与每一行都不变；
// cost=0 但 final_* 非 0 的那条两种费用口径各自保持；stats_counted=false 的从不计入。
func TestStatsUsageRollupSurvivesFullRetentionDelete(t *testing.T) {
	ctx := setupRelayLogTest(t)
	loc := time.UTC
	now := time.Date(2026, 6, 14, 12, 0, 0, 0, loc)
	week := mustStatsRange(t, "2026-06-13", "2026-06-14", now)
	day := mustStatsRange(t, "2026-06-14", "2026-06-14", now)
	at := func(dayOffset, hour, minute int) int64 {
		return time.Date(2026, 6, 13+dayOffset, hour, minute, 0, 0, loc).Unix()
	}
	logs := []model.RelayLog{
		// 同小时同维度两条：折叠后必须合成一行。
		{ID: 1, Time: at(1, 10, 5), UserID: 10, UserName: "alice", APIKeyID: 101, RequestAPIKeyName: "alice-main",
			ChannelId: 5, ChannelName: "chan-a", AccessPlanID: 3, AccessPlanName: "Team", AccessPlanSlug: "team",
			RequestModelName: "m1", InputTokens: 10, OutputTokens: 2, CacheHitTokens: 3, CacheWriteTokens: 1, CacheInputTokens: 4,
			Cost: 1.5, UseTime: 100, Severity: model.RelayLogSeveritySuccess},
		{ID: 2, Time: at(1, 10, 40), UserID: 10, UserName: "alice", APIKeyID: 101, RequestAPIKeyName: "alice-main",
			ChannelId: 5, ChannelName: "chan-a", AccessPlanID: 3, AccessPlanName: "Team", AccessPlanSlug: "team",
			RequestModelName: "m1", InputTokens: 20, OutputTokens: 3, CacheHitTokens: 4, CacheWriteTokens: 2, CacheInputTokens: 5,
			Cost: 2.5, UseTime: 200, Severity: model.RelayLogSeveritySuccess},
		// 失败请求。
		{ID: 3, Time: at(1, 11, 0), UserID: 20, UserName: "bob", APIKeyID: 201, RequestAPIKeyName: "bob-main",
			ChannelId: 6, ChannelName: "chan-b", AccessPlanID: 4, AccessPlanName: "Pro", AccessPlanSlug: "pro",
			RequestModelName: "m2", Cost: 0.75, UseTime: 300, Error: "upstream 502", ErrorStatus: 502,
			Severity: model.RelayLogSeverityError},
		// cost=0 但 final_* 非 0：仪表盘口径 11.5，用量报表口径 0。
		{ID: 4, Time: at(0, 9, 0), UserID: 10, UserName: "alice", APIKeyID: 102, RequestAPIKeyName: "alice-ci",
			ChannelId: 5, ChannelName: "chan-a", AccessPlanID: 3, AccessPlanName: "Team", AccessPlanSlug: "team",
			ActualModelName: "m3", Cost: 0, FinalInputCost: 7, FinalOutputCost: 3, FinalCacheReadCost: 1, FinalCacheWriteCost: 0.5,
			UseTime: 400, Severity: model.RelayLogSeveritySuccess},
		// 不计入：删后也不许出现。
		{ID: 5, Time: at(1, 12, 0), UserID: 10, UserName: "alice", RequestModelName: "m1",
			Cost: 1000, ErrorStrategy: statsNotCountedMarker, Severity: model.RelayLogSeveritySuccess},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("seed logs: %v", err)
	}
	admin := model.User{ID: 1, Role: model.UserRoleAdmin}
	actor := model.User{ID: 10, Role: model.UserRoleUser}
	before := captureStatsViews(t, ctx, week, day, actor, admin)
	if before.oldest != logs[3].Time {
		t.Fatalf("fixture oldest = %d, want %d", before.oldest, logs[3].Time)
	}

	if err := relayLogDeleteExpiredBefore(ctx, week.End); err != nil {
		t.Fatalf("delete expired logs: %v", err)
	}
	var remaining int64
	if err := db.GetDB().Model(&model.RelayLog{}).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("relay_logs still holds %d row(s), err=%v", remaining, err)
	}

	rows := rollupRows(t)
	if len(rows) != 3 {
		t.Fatalf("rollup rows = %+v, want 3 (two m1 requests folded into one row)", rows)
	}
	var requests, failed, counted int64
	var total, charged float64
	for _, row := range rows {
		requests += row.Requests
		failed += row.Failed
		total += row.TotalCost
		charged += row.ChargedCost
		if row.ModelName == "m1" && row.UserID == 10 {
			counted++
			if row.Requests != 2 || row.TotalCost != 4 || row.ChargedCost != 4 {
				t.Fatalf("same-hour rows must fold into one: %+v", row)
			}
		}
		if row.ModelName == "m3" && (row.TotalCost != 11.5 || row.ChargedCost != 0) {
			t.Fatalf("m3 must keep both cost conventions: %+v", row)
		}
	}
	if requests != 4 || failed != 1 || counted != 1 || total != 16.25 || charged != 4.75 {
		t.Fatalf("rollup totals requests=%d failed=%d countedM1=%d total=%v charged=%v", requests, failed, counted, total, charged)
	}

	after := captureStatsViews(t, ctx, week, day, actor, admin)
	before.assertEqual(t, after)
	if after.oldest == 0 || after.oldest != logs[3].Time {
		t.Fatalf("oldest after deleting logs = %d, want the folded bucket %d", after.oldest, logs[3].Time)
	}
}

// 删一半：留下的还在 relay_logs，删掉的在汇总表；合并结果与删前完全一致（零双计）。
func TestStatsUsageRollupMergesHalfDeletedLogs(t *testing.T) {
	ctx := setupRelayLogTest(t)
	now := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	rng := mustStatsRange(t, "2026-06-14", "2026-06-14", now)
	base := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC).Unix()
	logs := []model.RelayLog{
		{ID: 101, Time: base + 5*60, UserID: 7, UserName: "u7", APIKeyID: 70, RequestAPIKeyName: "k70",
			ChannelId: 5, ChannelName: "chan", AccessPlanID: 3, AccessPlanName: "Team", RequestModelName: "m1",
			Cost: 1, InputTokens: 10, Severity: model.RelayLogSeveritySuccess},
		{ID: 102, Time: base + 35*60, UserID: 7, UserName: "u7", APIKeyID: 70, RequestAPIKeyName: "k70",
			ChannelId: 5, ChannelName: "chan", AccessPlanID: 3, AccessPlanName: "Team", RequestModelName: "m1",
			Cost: 2, InputTokens: 20, Severity: model.RelayLogSeveritySuccess},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("seed logs: %v", err)
	}
	admin := model.User{ID: 1, Role: model.UserRoleAdmin}
	before := captureStatsViews(t, ctx, rng, rng, admin, admin)

	if err := relayLogDeleteExpiredBefore(ctx, base+30*60); err != nil {
		t.Fatalf("delete expired logs: %v", err)
	}
	var ids []int64
	if err := db.GetDB().Model(&model.RelayLog{}).Order("id").Pluck("id", &ids).Error; err != nil {
		t.Fatalf("read remaining logs: %v", err)
	}
	if len(ids) != 1 || ids[0] != 102 {
		t.Fatalf("remaining logs = %v, want [102]", ids)
	}
	rows := rollupRows(t)
	if len(rows) != 1 || rows[0].Requests != 1 || rows[0].InputToken != 10 || rows[0].TotalCost != 1 {
		t.Fatalf("half-deleted rollup = %+v", rows)
	}
	after := captureStatsViews(t, ctx, rng, rng, admin, admin)
	before.assertEqual(t, after)
	if after.oldest != base {
		t.Fatalf("oldest after half delete = %d, want the folded bucket %d", after.oldest, base)
	}
}

// 同一（小时, 维度）分两批折叠：汇总表只有一行，数值相加，名字取后来的非空值。
func TestStatsUsageRollupUpsertAddsBatchesAndKeepsLaterName(t *testing.T) {
	setupRelayLogTest(t)
	base := time.Date(2026, 6, 14, 8, 0, 0, 0, time.UTC).Unix()
	logs := []model.RelayLog{
		{ID: 201, Time: base + 10*60, UserID: 9, RequestModelName: "m", Cost: 1, InputTokens: 10,
			Severity: model.RelayLogSeveritySuccess},
		{ID: 202, Time: base + 50*60, UserID: 9, UserName: "later-user", RequestAPIKeyName: "later-key",
			ChannelName: "later-chan", AccessPlanName: "LaterPlan", RequestModelName: "m",
			Cost: 2, InputTokens: 5, OutputTokens: 1, Severity: model.RelayLogSeveritySuccess},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("seed logs: %v", err)
	}
	deleteRelayLogBatch(t, []int64{201})
	deleteRelayLogBatch(t, []int64{202})

	rows := rollupRows(t)
	if len(rows) != 1 {
		t.Fatalf("two batches must upsert into one row, got %+v", rows)
	}
	row := rows[0]
	if row.BucketHour != base || row.Requests != 2 || row.InputToken != 15 || row.OutputToken != 1 || row.TotalCost != 3 {
		t.Fatalf("upserted totals = %+v", row)
	}
	if row.UserName != "later-user" || row.APIKeyName != "later-key" || row.ChannelName != "later-chan" || row.PlanName != "LaterPlan" {
		t.Fatalf("later non-empty names must override the empty ones: %+v", row)
	}
}

// 手动清空：库里计入的行要折叠，统计不丢；不计入的照样不算。
func TestStatsUsageRollupFoldsOnManualClear(t *testing.T) {
	ctx := setupRelayLogTest(t)
	resetRelayLogQueueForTest(t)
	hour := time.Date(2026, 6, 14, 15, 0, 0, 0, time.UTC).Unix()
	logs := []model.RelayLog{
		{ID: 301, Time: hour, UserID: 1, UserName: "one", RequestModelName: "m1", Cost: 2, Severity: model.RelayLogSeveritySuccess},
		{ID: 302, Time: hour, UserID: 1, UserName: "one", RequestModelName: "m1", Cost: 100,
			ErrorStrategy: statsNotCountedMarker, Severity: model.RelayLogSeveritySuccess},
		{ID: 303, Time: hour, UserID: 2, UserName: "two", RequestModelName: "m1", Cost: 3, Severity: model.RelayLogSeveritySuccess},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("seed logs: %v", err)
	}
	admin := model.User{ID: 1, Role: model.UserRoleAdmin}
	rng := mustStatsRange(t, "2026-06-14", "2026-06-14", time.Date(2026, 6, 14, 20, 0, 0, 0, time.UTC))
	before := captureStatsViews(t, ctx, rng, rng, admin, admin)

	if err := RelayLogClear(ctx, nil); err != nil {
		t.Fatalf("clear logs: %v", err)
	}
	var remaining int64
	if err := db.GetDB().Model(&model.RelayLog{}).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("relay_logs still holds %d row(s), err=%v", remaining, err)
	}
	rows := rollupRows(t)
	if len(rows) != 2 {
		t.Fatalf("rollup rows = %+v, want one row per counted request group", rows)
	}
	for _, row := range rows {
		if row.Requests != 1 {
			t.Fatalf("not-counted rows leaked into the rollup: %+v", rows)
		}
		if row.UserID == 1 && row.TotalCost != 2 || row.UserID == 2 && row.TotalCost != 3 {
			t.Fatalf("rolled-up cost = %+v", rows)
		}
	}
	after := captureStatsViews(t, ctx, rng, rng, admin, admin)
	before.assertEqual(t, after)
}

// 按 scope 清空：只折该 scope 的行，另一个用户的统计原样留在日志里。
func TestStatsUsageRollupScopedClearOnlyFoldsItsScope(t *testing.T) {
	ctx := setupRelayLogTest(t)
	resetRelayLogQueueForTest(t)
	hour := time.Date(2026, 6, 14, 16, 0, 0, 0, time.UTC).Unix()
	logs := []model.RelayLog{
		{ID: 501, Time: hour, UserID: 1, UserName: "one", RequestModelName: "m1", Cost: 2, Severity: model.RelayLogSeveritySuccess},
		{ID: 502, Time: hour, UserID: 2, UserName: "two", RequestModelName: "m1", Cost: 4, Severity: model.RelayLogSeveritySuccess},
	}
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("seed logs: %v", err)
	}
	rng := mustStatsRange(t, "2026-06-14", "2026-06-14", time.Date(2026, 6, 14, 20, 0, 0, 0, time.UTC))
	admin := model.User{ID: 1, Role: model.UserRoleAdmin}
	before := captureStatsViews(t, ctx, rng, rng, admin, admin)

	if err := RelayLogClear(ctx, &model.RelayLogScope{UserID: 1}); err != nil {
		t.Fatalf("scoped clear: %v", err)
	}
	var ids []int64
	if err := db.GetDB().Model(&model.RelayLog{}).Order("id").Pluck("id", &ids).Error; err != nil {
		t.Fatalf("read remaining logs: %v", err)
	}
	if len(ids) != 1 || ids[0] != 502 {
		t.Fatalf("remaining logs = %v, want [502]", ids)
	}
	rows := rollupRows(t)
	if len(rows) != 1 || rows[0].UserID != 1 || rows[0].Requests != 1 || rows[0].TotalCost != 2 {
		t.Fatalf("scoped clear rollup = %+v", rows)
	}
	after := captureStatsViews(t, ctx, rng, rng, admin, admin)
	before.assertEqual(t, after)
}

// stats_keep_period：0（默认）永久保留；1 时只删早于截止点的折叠行。
func TestStatsUsageRollupCleanupHonoursKeepPeriod(t *testing.T) {
	ctx := setupRelayLogTest(t)
	now := time.Now()
	old := now.Add(-48 * time.Hour).Unix()
	old -= old % statsRollupBucketSeconds
	fresh := now.Add(-time.Hour).Unix()
	fresh -= fresh % statsRollupBucketSeconds
	rows := []model.StatsUsageRollup{
		{BucketHour: old, UserID: 1, ModelName: "m1", Requests: 1},
		{BucketHour: fresh, UserID: 1, ModelName: "m1", Requests: 1},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatalf("seed rollups: %v", err)
	}
	if err := SettingSetString(model.SettingKeyStatsKeepPeriod, "0"); err != nil {
		t.Fatalf("set keep period 0: %v", err)
	}
	if err := StatsUsageRollupCleanup(ctx); err != nil {
		t.Fatalf("cleanup with 0: %v", err)
	}
	if got := rollupRows(t); len(got) != 2 {
		t.Fatalf("keep period 0 must keep every row, got %+v", got)
	}
	if err := SettingSetString(model.SettingKeyStatsKeepPeriod, "1"); err != nil {
		t.Fatalf("set keep period 1: %v", err)
	}
	if err := StatsUsageRollupCleanup(ctx); err != nil {
		t.Fatalf("cleanup with 1: %v", err)
	}
	got := rollupRows(t)
	if len(got) != 1 || got[0].BucketHour != fresh {
		t.Fatalf("keep period 1 must delete only the old row, got %+v", got)
	}
}

// 汇总表被保留期清理后，缓存必须按 rollupSeq 换键，不能把删掉的用量再报一次。
func TestStatsUsageRollupCleanupRefreshesCachedReport(t *testing.T) {
	ctx := setupRelayLogTest(t)
	now := time.Now().UTC()
	rng := mustStatsRange(t, now.AddDate(0, 0, -3).Format("2006-01-02"), now.Format("2006-01-02"), now)
	old := now.Add(-48 * time.Hour).Unix()
	old -= old % statsRollupBucketSeconds
	fresh := now.Add(-time.Hour).Unix()
	fresh -= fresh % statsRollupBucketSeconds
	rows := []model.StatsUsageRollup{
		{BucketHour: old, UserID: 1, ModelName: "m1", Requests: 1, ChargedCost: 1, TotalCost: 1},
		{BucketHour: fresh, UserID: 1, ModelName: "m1", Requests: 1, ChargedCost: 1, TotalCost: 1},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatalf("seed rollups: %v", err)
	}
	admin := model.User{ID: 1, Role: model.UserRoleAdmin}
	report, err := UsageReportGet(ctx, admin, rng, UsageReportFilter{Group: "user"})
	if err != nil {
		t.Fatalf("usage report before cleanup: %v", err)
	}
	if report.Summary.RequestSuccess != 2 {
		t.Fatalf("report before cleanup = %+v, want two counted requests", report.Summary)
	}
	if err := SettingSetString(model.SettingKeyStatsKeepPeriod, "1"); err != nil {
		t.Fatalf("set keep period 1: %v", err)
	}
	if err := StatsUsageRollupCleanup(ctx); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	report, err = UsageReportGet(ctx, admin, rng, UsageReportFilter{Group: "user"})
	if err != nil {
		t.Fatalf("usage report after cleanup: %v", err)
	}
	if report.Summary.RequestSuccess != 1 || report.Summary.TotalCost != 1 {
		t.Fatalf("cached report still counts the pruned row: %+v", report.Summary)
	}
}

func TestStatsRollupTextTruncatesByRune(t *testing.T) {
	long := strings.Repeat("模", model.StatsUsageRollupTextMax+9)
	got := statsRollupText(long)
	if utf8.RuneCountInString(got) != model.StatsUsageRollupTextMax {
		t.Fatalf("truncated to %d runes, want %d", utf8.RuneCountInString(got), model.StatsUsageRollupTextMax)
	}
	if statsRollupText("m1") != "m1" || statsRollupText("") != "" {
		t.Fatal("short text must be returned unchanged")
	}
}

func TestStatsEarliest(t *testing.T) {
	for _, tc := range []struct{ a, b, want int64 }{
		{0, 0, 0},
		{0, 7, 7},
		{7, 0, 7},
		{5, 9, 5},
		{9, 5, 5},
	} {
		if got := statsEarliest(tc.a, tc.b); got != tc.want {
			t.Fatalf("statsEarliest(%d, %d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// 汇总表的按天/按小时分桶必须落在 bucket_hour 列上，且不带 relay_logs 的“不计入”参数。
func TestStatsRollupAggQueryUsesBucketHour(t *testing.T) {
	bounds := []int64{100, 200, 300}
	expr, args := statsBucketSQLOn("bucket_hour", bounds)
	if !strings.Contains(expr, "WHEN bucket_hour < ?") || strings.Contains(expr, "WHEN time < ?") {
		t.Fatalf("bucket expression = %q", expr)
	}
	if len(args) != len(bounds)-2 {
		t.Fatalf("bucket args = %v", args)
	}
	rng := StatsRange{Start: 100, End: 300, Days: 2, first: time.Unix(100, 0).UTC()}
	spec := statsAggSpec{k1: "0", k1Args: args, rk1: expr, rk2: "model_name", rname: "''"}
	query, queryArgs := statsRollupAggQuery(spec, rng, false)
	if !strings.Contains(query, "FROM stats_usage_rollups") || !strings.Contains(query, "GROUP BY k1, k2") ||
		strings.Contains(query, "error_strategy") {
		t.Fatalf("rollup query = %q", query)
	}
	if len(queryArgs) != len(args)+2 || queryArgs[len(queryArgs)-2] != rng.Start || queryArgs[len(queryArgs)-1] != rng.End {
		t.Fatalf("rollup args = %v", queryArgs)
	}
	if query, args := statsRollupAggQuery(statsAggSpec{}, rng, false); query != "" || args != nil {
		t.Fatalf("empty rk1 must skip the rollup table, got %q %v", query, args)
	}
}
