package op

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm/logger"
)

// 本文件锁死凭据脱敏实证遥测（redact_events）的四条硬约束：
//  1. 绝不进备份（DBExportAll 的金丝雀断言）；
//  2. keep_days=0 只记统计、不存原文片段，且切到 0 时清空已存片段；
//  3. 过期清理 / 手动清空 / 统计口径 / 列表过滤按契约工作；
//  4. 原文只出现在本表里，测试断言用唯一金丝雀，避免与真实文本混淆。

const redactAuditCanaryPrefix = "sk-lane6-canary-"

func setupRedactAuditTest(t *testing.T) context.Context {
	t.Helper()
	if err := initTestDB(filepath.Join(t.TempDir(), "redact_audit.db")); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
	})
	ctx := context.Background()
	if err := settingRefreshCache(ctx); err != nil {
		t.Fatalf("refresh setting cache: %v", err)
	}
	return ctx
}

func redactAuditCanary(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("%s%d", redactAuditCanaryPrefix, time.Now().UnixNano())
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(encoded)
}

func readRedactEvent(t *testing.T, id int64) model.RedactEvent {
	t.Helper()
	var row model.RedactEvent
	if err := db.GetDB().First(&row, id).Error; err != nil {
		t.Fatalf("read redact event %d: %v", id, err)
	}
	return row
}

// 金丝雀：写入带唯一原文的行，备份导出结果里既不能有金丝雀字节，也不能出现表名。
func TestRedactEventsNeverEnterBackup(t *testing.T) {
	ctx := setupRedactAuditTest(t)
	canary := redactAuditCanary(t)
	snippets := []model.RedactSnippet{{
		Detector: "S",
		Before:   canary,
		After:    "{{Redact:" + strings.Repeat("a", 64) + "}}",
		Context:  "authorization: Bearer " + canary + " and more context",
	}}
	err := RedactEventRecord(ctx, model.RedactEvent{
		ChannelID:     96,
		ChannelName:   "upstream-example",
		UserID:        1,
		APIKeyID:      22,
		RequestModel:  "request-model",
		Outcome:       model.RedactOutcomeRestored,
		HitCount:      1,
		RestoredCount: 1,
		DetectorsJSON: mustJSON(t, []string{"S"}),
		SnippetsJSON:  mustJSON(t, snippets),
	})
	if err != nil {
		t.Fatalf("record event: %v", err)
	}
	var stored model.RedactEvent
	if err := db.GetDB().Order("id DESC").Limit(1).Find(&stored).Error; err != nil {
		t.Fatalf("read stored event: %v", err)
	}
	if !strings.Contains(stored.SnippetsJSON, canary) {
		t.Fatal("fixture: the canary must really be stored in redact_events")
	}

	dump, err := DBExportAll(ctx, true, true)
	if err != nil {
		t.Fatalf("export backup: %v", err)
	}
	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}
	if bytes.Contains(raw, []byte(canary)) {
		t.Fatal("backup export contains the redact canary")
	}
	if bytes.Contains(raw, []byte("redact_events")) {
		t.Fatal("backup export names redact_events")
	}
}

func TestRedactAuditWritesStaySilent(t *testing.T) {
	ctx := setupRedactAuditTest(t)
	conn := db.GetDB()
	var sql bytes.Buffer
	original := conn.Logger
	conn.Logger = logger.New(log.New(&sql, "", 0), logger.Config{LogLevel: logger.Info})
	defer func() { conn.Logger = original }()
	marker := redactAuditCanary(t)
	event := model.RedactEvent{
		Outcome: model.RedactOutcomeRedacted, HitCount: 1,
		SnippetsJSON: mustJSON(t, []model.RedactSnippet{{Detector: "M", Before: marker, After: "masked"}}),
	}
	if err := RedactEventRecord(ctx, event); err != nil {
		t.Fatal(err)
	}
	redactAuditWriteBatch([]model.RedactEvent{event})
	var rows []model.RedactEvent
	if err := conn.Find(&rows).Error; err != nil || len(rows) != 2 {
		t.Fatalf("sync and batch insert: %v, rows=%d", err, len(rows))
	}
	if !strings.Contains(rows[0].SnippetsJSON, marker) || !strings.Contains(rows[1].SnippetsJSON, marker) ||
		sql.Len() == 0 || strings.Contains(sql.String(), marker) {
		t.Fatal("retained snippets must be present in the database but absent from debug SQL")
	}
}

// keep_days=0：新行不落原文片段；切到 0 时把已存片段一并清空（行本身保留作统计）。
func TestRedactAuditKeepDaysZeroDropsSnippets(t *testing.T) {
	ctx := setupRedactAuditTest(t)
	if got := RedactAuditKeepDays(); got != model.RedactAuditKeepDaysDefault {
		t.Fatalf("default keep days = %d, want %d", got, model.RedactAuditKeepDaysDefault)
	}
	canary := redactAuditCanary(t)
	insert := func() int64 {
		t.Helper()
		ev := model.RedactEvent{
			ChannelID:     7,
			ChannelName:   "upstream-example",
			Outcome:       model.RedactOutcomeRedacted,
			HitCount:      1,
			DetectorsJSON: mustJSON(t, []string{"S"}),
			SnippetsJSON: mustJSON(t, []model.RedactSnippet{{
				Detector: "S",
				Before:   canary,
				After:    "{{Redact:" + strings.Repeat("b", 64) + "}}",
				Context:  canary,
			}}),
		}
		if err := RedactEventRecord(ctx, ev); err != nil {
			t.Fatalf("record event: %v", err)
		}
		var row model.RedactEvent
		if err := db.GetDB().Order("id DESC").Limit(1).Find(&row).Error; err != nil {
			t.Fatalf("read recorded event: %v", err)
		}
		return row.ID
	}

	keptID := insert()
	if row := readRedactEvent(t, keptID); !strings.Contains(row.SnippetsJSON, canary) {
		t.Fatalf("keep_days=7 must store snippets, got %q", row.SnippetsJSON)
	}

	if err := RedactAuditSetKeepDays(ctx, 0); err != nil {
		t.Fatalf("set keep days 0: %v", err)
	}
	if got := RedactAuditKeepDays(); got != 0 {
		t.Fatalf("keep days after set = %d, want 0", got)
	}
	if row := readRedactEvent(t, keptID); row.SnippetsJSON != "[]" {
		t.Fatalf("switching to keep_days=0 must wipe stored snippets, got %q", row.SnippetsJSON)
	}
	zeroID := insert()
	row := readRedactEvent(t, zeroID)
	if row.SnippetsJSON != "[]" {
		t.Fatalf("keep_days=0 must not store snippets, got %q", row.SnippetsJSON)
	}
	if row.HitCount != 1 || row.Outcome != model.RedactOutcomeRedacted {
		t.Fatalf("keep_days=0 must still store statistics: %+v", row)
	}
	if err := RedactAuditSetKeepDays(ctx, model.RedactAuditKeepDaysMax+1); err == nil {
		t.Fatal("keep days above the cap must be rejected")
	}
	if err := RedactAuditSetKeepDays(ctx, -1); err == nil {
		t.Fatal("negative keep days must be rejected")
	}
}

// 汇总契约：scans/hits/restored/failed/clean 口径、检测器字母补零、渠道排序。
func TestRedactStatsQueryContract(t *testing.T) {
	ctx := setupRedactAuditTest(t)
	now := time.Now().Unix()
	rows := []model.RedactEvent{
		{CreatedAt: now - 10, ChannelID: 1, ChannelName: "ch-one", Outcome: model.RedactOutcomeClean, DetectorsJSON: "[]", SnippetsJSON: "[]"},
		{CreatedAt: now - 20, ChannelID: 1, ChannelName: "ch-one", Outcome: model.RedactOutcomeRedacted, HitCount: 2, DetectorsJSON: `["S","E"]`, SnippetsJSON: "[]"},
		{CreatedAt: now - 30, ChannelID: 2, ChannelName: "ch-two", Outcome: model.RedactOutcomeRestored, HitCount: 1, RestoredCount: 1, DetectorsJSON: `["E"]`, SnippetsJSON: "[]"},
		{CreatedAt: now - 40, ChannelID: 2, ChannelName: "ch-two", Outcome: model.RedactOutcomeFailed, DetectorsJSON: "[]", SnippetsJSON: "[]"},
	}
	for _, ev := range rows {
		if err := RedactEventRecord(ctx, ev); err != nil {
			t.Fatalf("record event: %v", err)
		}
	}
	stats, err := RedactStatsQuery(ctx, RedactStatsRange24h)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Scans != 4 || stats.Hits != 2 || stats.Restored != 1 || stats.Failed != 1 || stats.Clean != 1 {
		t.Fatalf("unexpected counters: %+v", stats)
	}
	if stats.HitValues != 3 || stats.RestoredValues != 1 {
		t.Fatalf("unexpected value sums: %+v", stats)
	}
	if stats.HitRate != 0.5 {
		t.Fatalf("hit_rate = %v, want 0.5", stats.HitRate)
	}
	if len(stats.Detectors) != len(model.RedactFlagLetters) {
		t.Fatalf("detectors must always carry %d entries, got %d", len(model.RedactFlagLetters), len(stats.Detectors))
	}
	byLetter := map[string]int64{}
	for _, d := range stats.Detectors {
		byLetter[d.Detector] = d.Hits
	}
	if byLetter["E"] != 2 || byLetter["S"] != 1 || byLetter["H"] != 0 {
		t.Fatalf("unexpected detector distribution: %+v", stats.Detectors)
	}
	if len(stats.Channels) != 2 {
		t.Fatalf("channels = %+v", stats.Channels)
	}
	// Ties on hits and scans break by channel_id ascending.
	if stats.Channels[0].ChannelID != 1 || stats.Channels[1].ChannelID != 2 {
		t.Fatalf("channel order = %+v", stats.Channels)
	}
	if stats.Channels[0].Scans != 2 || stats.Channels[1].Scans != 2 {
		t.Fatalf("channel scans = %+v", stats.Channels)
	}
	if stats.Channels[1].LastHitAt != now-30 {
		t.Fatalf("last_hit_at = %d, want %d", stats.Channels[1].LastHitAt, now-30)
	}
	if _, err := RedactStatsQuery(ctx, "12h"); !errors.Is(err, ErrRedactQueryInvalid) {
		t.Fatalf("invalid range must be a caller error, got %v", err)
	}
	if _, err := RedactStatsQuery(ctx, ""); !errors.Is(err, ErrRedactQueryInvalid) {
		t.Fatalf("empty range must be a caller error, got %v", err)
	}
}

// 列表契约：倒序、翻页、outcome/detector/channel_id 过滤、非法过滤词。
func TestRedactEventsListFiltersAndPaging(t *testing.T) {
	ctx := setupRedactAuditTest(t)
	now := time.Now().Unix()
	seed := []model.RedactEvent{
		{CreatedAt: now - 10, ChannelID: 1, Outcome: model.RedactOutcomeRedacted, HitCount: 1, DetectorsJSON: `["S"]`, SnippetsJSON: "[]"},
		{CreatedAt: now - 20, ChannelID: 1, Outcome: model.RedactOutcomeRestored, HitCount: 1, RestoredCount: 1, DetectorsJSON: `["E"]`, SnippetsJSON: "[]"},
		{CreatedAt: now - 30, ChannelID: 2, Outcome: model.RedactOutcomeClean, DetectorsJSON: "[]", SnippetsJSON: "[]"},
	}
	for _, ev := range seed {
		if err := RedactEventRecord(ctx, ev); err != nil {
			t.Fatalf("record event: %v", err)
		}
	}
	page, err := RedactEventsList(ctx, RedactEventFilter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page.Items) != 3 || page.HasMore {
		t.Fatalf("default list = %+v", page)
	}
	if page.Items[0].CreatedAt != now-10 || page.Items[2].CreatedAt != now-30 {
		t.Fatalf("list must be newest first: %+v", page.Items)
	}
	if page.KeepDays != model.RedactAuditKeepDaysDefault {
		t.Fatalf("page keep_days = %d", page.KeepDays)
	}

	first, err := RedactEventsList(ctx, RedactEventFilter{Limit: 2})
	if err != nil {
		t.Fatalf("paged list: %v", err)
	}
	if len(first.Items) != 2 || !first.HasMore {
		t.Fatalf("first page = %+v", first)
	}
	second, err := RedactEventsList(ctx, RedactEventFilter{Limit: 2, BeforeID: first.Items[1].ID})
	if err != nil {
		t.Fatalf("second page: %v", err)
	}
	if len(second.Items) != 1 || second.HasMore || second.Items[0].CreatedAt != now-30 {
		t.Fatalf("second page = %+v", second)
	}

	hits, err := RedactEventsList(ctx, RedactEventFilter{Outcome: "hit"})
	if err != nil || len(hits.Items) != 2 {
		t.Fatalf("outcome=hit = %+v err=%v", hits, err)
	}
	byDetector, err := RedactEventsList(ctx, RedactEventFilter{Detector: "e"})
	if err != nil || len(byDetector.Items) != 1 || byDetector.Items[0].Outcome != model.RedactOutcomeRestored {
		t.Fatalf("detector=e = %+v err=%v", byDetector, err)
	}
	byChannel, err := RedactEventsList(ctx, RedactEventFilter{ChannelID: 1})
	if err != nil || len(byChannel.Items) != 2 {
		t.Fatalf("channel_id=1 = %+v err=%v", byChannel, err)
	}

	for _, filter := range []RedactEventFilter{
		{Outcome: "bogus"},
		{Detector: "Z"},
		{ChannelID: -1},
		{BeforeID: -1},
	} {
		if _, err := RedactEventsList(ctx, filter); !errors.Is(err, ErrRedactQueryInvalid) {
			t.Fatalf("filter %+v must be a caller error, got %v", filter, err)
		}
	}
}

// 过期清理：keepDays>0 按天数删，keepDays=0 按统计行 30 天口径删；只删过期行。
func TestRedactEventsPruneAndClear(t *testing.T) {
	ctx := setupRedactAuditTest(t)
	now := time.Now().Unix()
	day := int64(24 * 60 * 60)
	insert := func(createdAt int64) int64 {
		t.Helper()
		ev := model.RedactEvent{
			CreatedAt:     createdAt,
			ChannelID:     3,
			Outcome:       model.RedactOutcomeClean,
			DetectorsJSON: "[]",
			SnippetsJSON:  "[]",
		}
		if err := RedactEventRecord(ctx, ev); err != nil {
			t.Fatalf("record event: %v", err)
		}
		var row model.RedactEvent
		if err := db.GetDB().Order("id DESC").Limit(1).Find(&row).Error; err != nil {
			t.Fatalf("read recorded event: %v", err)
		}
		return row.ID
	}

	old := insert(now - 40*day)
	fresh := insert(now - 1*day)
	removed, err := RedactEventsPrune(ctx, 7)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if removed != 1 {
		t.Fatalf("prune removed %d rows, want 1", removed)
	}
	var count int64
	if err := db.GetDB().Model(&model.RedactEvent{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("rows after prune = %d err=%v", count, err)
	}
	if err := db.GetDB().First(&model.RedactEvent{}, fresh).Error; err != nil {
		t.Fatalf("fresh row must survive prune %d: %v", fresh, err)
	}
	if err := db.GetDB().First(&model.RedactEvent{}, old).Error; err == nil {
		t.Fatalf("expired row %d must be pruned", old)
	}

	// keepDays=0 keeps statistics rows for 30 days: the 40-day row goes, 1-day stays.
	removed, err = RedactEventsPrune(ctx, 0)
	if err != nil || removed != 0 {
		t.Fatalf("keepDays=0 prune removed %d err=%v", removed, err)
	}
	insert(now - 40*day)
	if removed, err = RedactEventsPrune(ctx, 0); err != nil || removed != 1 {
		t.Fatalf("keepDays=0 prune removed %d err=%v, want 1", removed, err)
	}

	cleared, err := RedactEventsClear(ctx)
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if cleared != 1 {
		t.Fatalf("clear removed %d, want 1", cleared)
	}
	if err := db.GetDB().Model(&model.RedactEvent{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("rows after clear = %d err=%v", count, err)
	}
}

// 同一秒写入多行时，before_id 游标仍按 (created_at DESC, id DESC) 稳定翻页、不重复也不漏行。
func TestRedactEventsListSameTimestampPaging(t *testing.T) {
	ctx := setupRedactAuditTest(t)
	ts := time.Now().Unix() - 5
	for i := 0; i < 3; i++ {
		if err := RedactEventRecord(ctx, model.RedactEvent{
			CreatedAt:     ts,
			ChannelID:     1,
			Outcome:       model.RedactOutcomeClean,
			DetectorsJSON: "[]",
			SnippetsJSON:  "[]",
		}); err != nil {
			t.Fatalf("record tie event %d: %v", i, err)
		}
	}
	p1, err := RedactEventsList(ctx, RedactEventFilter{Limit: 2})
	if err != nil || len(p1.Items) != 2 || !p1.HasMore {
		t.Fatalf("same-ts page 1 = %+v err=%v", p1, err)
	}
	if p1.Items[0].ID <= p1.Items[1].ID {
		t.Fatalf("same-ts page 1 must be id DESC: %+v", p1.Items)
	}
	p2, err := RedactEventsList(ctx, RedactEventFilter{Limit: 2, BeforeID: p1.Items[1].ID})
	if err != nil || len(p2.Items) != 1 || p2.HasMore {
		t.Fatalf("same-ts page 2 = %+v err=%v", p2, err)
	}
	if p2.Items[0].ID >= p1.Items[1].ID {
		t.Fatalf("same-ts page 2 must advance strictly before %d, got %+v", p1.Items[1].ID, p2.Items)
	}
}
