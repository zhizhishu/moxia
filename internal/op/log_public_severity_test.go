package op

import (
	"sort"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/db/migrate"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// B08：普通用户的日志筛选/计数必须发生在**公开投影**上——公开口径没有 warn 桶。
// 否则「筛选 success vs warn」本身就是探测「这条到底重试过几次」的侧信道，
// 而重试/换渠道属于调度诊断（attempts 已经不下发了）。
func TestRelayLogUserSeverityHasNoWarnBucket(t *testing.T) {
	ctx := setupRelayLogTest(t)
	if err := SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatalf("enable relay log keep: %v", err)
	}
	// 列表的两阶段查询依赖搜索索引迁移回执，与 log_user_projection_test 同口径。
	if err := db.GetDB().AutoMigrate(&migrate.MigrationRecord{}, &migrate.RelayLogSearchBackfillState{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.GetDB().Save(&migrate.MigrationRecord{
		Version: relayLogSearchIndexMigrationVersion,
		Status:  migrate.MigrationRecordStatusSuccess,
	}).Error; err != nil {
		t.Fatalf("save migration record: %v", err)
	}

	rows := []model.RelayLog{
		{ID: 9101, Time: 9101, UserID: 1, RequestEndpoint: "chat", RequestModelName: "A", ActualModelName: "A", TotalAttempts: 1},
		{ID: 9102, Time: 9102, UserID: 1, RequestEndpoint: "chat", RequestModelName: "A", ActualModelName: "A", TotalAttempts: 3, RouteStickyHit: true},
		{ID: 9103, Time: 9103, UserID: 1, RequestEndpoint: "chat", RequestModelName: "A", ActualModelName: "A", Error: "upstream exploded", ErrorStatus: 500, ErrorCode: "upstream_error"},
	}
	if err := db.GetDB().WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatalf("create rows: %v", err)
	}

	// 1) 内存/SSE 路径：重试后成功在公开口径里就是 success，永远不会落进 warn。
	retriedSuccess := rows[1]
	if !RelayLogMatchesScope(retriedSuccess, &model.RelayLogScope{UserID: 1, UserProjection: true, Severity: "success"}) {
		t.Fatal("user projection: retried success must match severity=success")
	}
	if RelayLogMatchesScope(retriedSuccess, &model.RelayLogScope{UserID: 1, UserProjection: true, Severity: "warn"}) {
		t.Fatal("user projection: severity=warn must match nothing (retry count side channel)")
	}

	// 2) SQL 路径：同一口径；warn 是恒假谓词，success 含“重试后成功”那一档。
	var sample []model.RelayLog
	warnSQL := db.GetDB().ToSQL(func(tx *gorm.DB) *gorm.DB {
		q := relayLogApplyScopeRaw(tx.Model(&model.RelayLog{}), &model.RelayLogScope{UserID: 1, UserProjection: true, Severity: "warn"}, relayLogSeveritySQLFast)
		return q.Limit(1).Find(&sample)
	})
	if !strings.Contains(warnSQL, "1 = 0") {
		t.Fatalf("user projection warn SQL must be a constant false predicate:\n%s", warnSQL)
	}
	successSQL := db.GetDB().ToSQL(func(tx *gorm.DB) *gorm.DB {
		q := relayLogApplyScopeRaw(tx.Model(&model.RelayLog{}), &model.RelayLogScope{UserID: 1, UserProjection: true, Severity: "success"}, relayLogSeveritySQLFast)
		return q.Limit(1).Find(&sample)
	})
	if !strings.Contains(successSQL, "severity = 2") {
		t.Fatalf("user projection success SQL must include the warn bucket (retried success):\n%s", successSQL)
	}

	// 3) 列表 + 计数：warn 恒 0，total = success + error（每行恰好一个公开桶）。
	for _, tc := range []struct {
		severity string
		wantIDs  []int64
	}{
		{severity: "success", wantIDs: []int64{9101, 9102}},
		{severity: "warn", wantIDs: nil},
		{severity: "error", wantIDs: []int64{9103}},
	} {
		scope := model.RelayLogScope{UserID: 1, Redact: true, UserProjection: true, Severity: tc.severity}
		logs, err := RelayLogList(ctx, nil, nil, 1, 20, &scope)
		if err != nil {
			t.Fatalf("list severity=%s: %v", tc.severity, err)
		}
		if got := publicSeverityIDs(logs); !equalIDSet(got, tc.wantIDs) {
			t.Fatalf("list severity=%s ids = %v, want %v", tc.severity, got, tc.wantIDs)
		}
		counts, err := RelayLogSeverityCounts(ctx, nil, nil, &scope)
		if err != nil {
			t.Fatalf("counts severity=%s: %v", tc.severity, err)
		}
		if counts.Total != int64(len(tc.wantIDs)) {
			t.Fatalf("counts severity=%s total = %d, want %d", tc.severity, counts.Total, len(tc.wantIDs))
		}
		if counts.Warn != 0 {
			t.Fatalf("counts severity=%s warn = %d, want 0 (no warn bucket in public projection)", tc.severity, counts.Warn)
		}
	}

	unscoped, err := RelayLogSeverityCounts(ctx, nil, nil, &model.RelayLogScope{UserID: 1, Redact: true, UserProjection: true})
	if err != nil {
		t.Fatalf("unscoped counts: %v", err)
	}
	if unscoped.Total != 3 || unscoped.Success != 2 || unscoped.Warn != 0 || unscoped.Error != 1 {
		t.Fatalf("public counts = %+v, want total=3 success=2 warn=0 error=1", unscoped)
	}

	// 4) 摘要面：粘性命中同样是调度事实，普通用户摘要不下发；管理员轻量导出保留。
	if summary := RelayLogUserSummary(retriedSuccess); summary.RouteStickyHit {
		t.Fatal("user summary leaked route_sticky_hit")
	}
	if adminSummary := RelayLogExportSummary(retriedSuccess, false); !adminSummary.RouteStickyHit {
		t.Fatal("admin light export lost route_sticky_hit")
	}
}

func publicSeverityIDs(logs []model.RelayLog) []int64 {
	ids := make([]int64, 0, len(logs))
	for _, row := range logs {
		ids = append(ids, row.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func equalIDSet(got, want []int64) bool {
	sortedWant := append([]int64(nil), want...)
	sort.Slice(sortedWant, func(i, j int) bool { return sortedWant[i] < sortedWant[j] })
	if len(got) != len(sortedWant) {
		return false
	}
	for i := range got {
		if got[i] != sortedWant[i] {
			return false
		}
	}
	return true
}
