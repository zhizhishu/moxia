package op

import (
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

// 拦截记录分层保留（next-1129b 第 4 件，方案 A）的行为面：
//   - 原文过 30 天只清原文、行还在；没到 30 天的原文一字不动；
//   - 过 180 天整行删除；没到 180 天的行不动；
//   - 本来就没有原文的行（放行/未审查/上一轮已清过）再跑一遍影响 0 行——幂等；
//   - 设置里没写天数（0/缺省/负值）走默认 30/180，显式值照用。
// 数据库姿势照 model_audit_creative_test.go：setupAuditQueueTest 建临时 sqlite + 真迁移，
// 用例只验收行为，结构归初始化流程管。

// seedAuditRecord 造一行审查记录：created 决定的建行时间，sample 就是 sample_text
// （空串 = 这行没有原文：放行/未审查的行本来就不存，拦截行则是被清过了）。
func seedAuditRecord(t *testing.T, verdict, sample string, created time.Time) int64 {
	t.Helper()
	row := model.RequestAuditRecord{
		APIKeyID:   1,
		ChannelID:  68,
		AuditModel: "gpt-6-luna",
		DurationMs: 120,
		Called:     true,
		Verdict:    verdict,
		RulesHit:   "r1",
		MaxScore:   0.91,
		CostState:  "platform",
		SampleText: sample,
		CreatedAt:  created,
	}
	if err := db.GetDB().Create(&row).Error; err != nil {
		t.Fatalf("seed audit record: %v", err)
	}
	return int64(row.ID)
}

// auditRecordSample 取一行的 sample_text；行已经不在返回 ok=false。
func auditRecordSample(t *testing.T, id int64) (sample string, ok bool) {
	t.Helper()
	var rows []model.RequestAuditRecord
	if err := db.GetDB().Where("id = ?", id).Find(&rows).Error; err != nil {
		t.Fatalf("load audit record %d: %v", id, err)
	}
	if len(rows) == 0 {
		return "", false
	}
	return rows[0].SampleText, true
}

func TestRequestAuditCostByDay(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now().UTC()
	rows := []model.RequestAuditRecord{
		{CreatedAt: now, Method: "decisions", Called: true, OutputTokens: 6, Cost: 0.0524, CostState: "platform"},
		{CreatedAt: now, Method: "decisions", Called: true, OutputTokens: 3, CostState: "platform_unpriced"},
		{CreatedAt: now, Method: "decisions", Called: false, CostState: "platform_unpriced"},
		{CreatedAt: now, Method: "openai", Called: true, CostState: "platform_zero"},
		{CreatedAt: now.AddDate(0, 0, -1), Method: "decisions", Called: true, Cost: 0.01, CostState: "platform_estimated"},
		{CreatedAt: now, Method: "local", Verdict: "pass", RulesHit: "warning"},
		{CreatedAt: now, Method: "decisions", Verdict: "pass", RulesHit: "a,b"},
		{CreatedAt: now, Method: "local", Verdict: "block", RulesHit: "blocked"},
		{CreatedAt: now, Method: "local", Verdict: "pass"},
		{CreatedAt: now.Truncate(24*time.Hour).AddDate(0, 0, -6).Add(-time.Second), Method: "local"},
		{CreatedAt: now.Truncate(24*time.Hour).AddDate(0, 0, 1), Method: "local"},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	days, err := RequestAuditCostByDay(ctx, 7)
	if err != nil || len(days) != 2 || days[0].Cost != 0.0524 || days[0].OutputTokens != 9 || days[0].UnpricedCalls != 1 || days[1].Cost != 0.01 ||
		days[0].Warned != 2 || days[0].EstimatedCalls != 0 || days[1].EstimatedCalls != 1 {
		t.Fatalf("daily costs: %+v, err = %v", days, err)
	}
}

// 31 天前的原文清掉、29 天前的留着，两行都还在（清原文不删行）。
func TestRequestAuditRecordTextPurgeClearsOnlyExpiredSamples(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now()
	oldID := seedAuditRecord(t, "block", "31 天前被拦下的那段话", now.Add(-31*24*time.Hour))
	freshID := seedAuditRecord(t, "block", "29 天前被拦下的那段话", now.Add(-29*24*time.Hour))

	n, err := RequestAuditRecordTextPurge(ctx, now, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("text purge: %v", err)
	}
	if n != 1 {
		t.Fatalf("text purge affected %d row(s), want 1", n)
	}

	oldSample, oldOK := auditRecordSample(t, oldID)
	if !oldOK {
		t.Fatalf("31 天前的行不该被删：清原文不等于删行")
	}
	if oldSample != "" {
		t.Fatalf("31 天前的原文该被清空，实际还剩 %q", oldSample)
	}
	freshSample, freshOK := auditRecordSample(t, freshID)
	if !freshOK {
		t.Fatalf("29 天前的行不该动")
	}
	if freshSample != "29 天前被拦下的那段话" {
		t.Fatalf("29 天前的原文该原样保留，实际 %q", freshSample)
	}
}

// 181 天前的整行删除、179 天前的留着。
func TestRequestAuditRecordPurgeRemovesOnlyExpiredRows(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now()
	oldID := seedAuditRecord(t, "block", "181 天前的账", now.Add(-181*24*time.Hour))
	keepID := seedAuditRecord(t, "block", "179 天前的账", now.Add(-179*24*time.Hour))

	n, err := RequestAuditRecordPurge(ctx, now, 180*24*time.Hour)
	if err != nil {
		t.Fatalf("record purge: %v", err)
	}
	if n != 1 {
		t.Fatalf("record purge removed %d row(s), want 1", n)
	}
	if _, ok := auditRecordSample(t, oldID); ok {
		t.Fatalf("181 天前的行该被删掉")
	}
	if _, ok := auditRecordSample(t, keepID); !ok {
		t.Fatalf("179 天前的行不该被删")
	}
}

// 空原文幂等：本来没原文的行（放行/未审查）与上一轮已清过的拦截行都不再算「清了一次」，
// 第二遍影响 0 行，三行一条不少。
func TestRequestAuditRecordTextPurgeIsIdempotentOnEmptySample(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now()
	passID := seedAuditRecord(t, "pass", "", now.Add(-90*24*time.Hour))
	purgedID := seedAuditRecord(t, "block", "", now.Add(-90*24*time.Hour))
	sampleID := seedAuditRecord(t, "block", "上个月被拦下的那段话", now.Add(-90*24*time.Hour))

	n, err := RequestAuditRecordTextPurge(ctx, now, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("first text purge: %v", err)
	}
	if n != 1 {
		t.Fatalf("first purge affected %d row(s), want 1（只有还留着原文的那一行）", n)
	}
	again, err := RequestAuditRecordTextPurge(ctx, now, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("second text purge: %v", err)
	}
	if again != 0 {
		t.Fatalf("second purge affected %d row(s), want 0（幂等）", again)
	}
	for name, id := range map[string]int64{"放行行": passID, "已清过的拦截行": purgedID, "刚清完原文的拦截行": sampleID} {
		sample, ok := auditRecordSample(t, id)
		if !ok {
			t.Fatalf("%s 不该被删", name)
		}
		if sample != "" {
			t.Fatalf("%s 的原文该是空串，实际 %q", name, sample)
		}
	}
}

// 设置里没写天数（字段缺省）= 默认 30/180 天；负值也按缺省；写了显式值就照用。
// 默认值落到库里就是：100 天前的「原文」清掉但行还在，200 天前的整行没了。
func TestRequestAuditRecordPurgeUsesDefaultRetentionWhenUnset(t *testing.T) {
	ctx := setupAuditQueueTest(t)

	cfg, err := requestaudit.ParseConfig(`{"enabled":true,"channel_id":68,"model":"test-audit-model","rules":[]}`)
	if err != nil {
		t.Fatalf("parse config without retention fields: %v", err)
	}
	if got := cfg.SampleTextRetentionDays(); got != 30 {
		t.Fatalf("缺省原文保留 = %d 天, want 30", got)
	}
	if got := cfg.RecordRowRetentionDays(); got != 180 {
		t.Fatalf("缺省整行保留 = %d 天, want 180", got)
	}
	negative, err := requestaudit.ParseConfig(`{"text_retention_days":-5,"row_retention_days":-7}`)
	if err != nil {
		t.Fatalf("negative retention should still parse: %v", err)
	}
	if negative.SampleTextRetentionDays() != 30 || negative.RecordRowRetentionDays() != 180 {
		t.Fatalf("负值该按缺省 30/180，实际 %d/%d",
			negative.SampleTextRetentionDays(), negative.RecordRowRetentionDays())
	}
	explicit, err := requestaudit.ParseConfig(`{"text_retention_days":7,"row_retention_days":400}`)
	if err != nil {
		t.Fatalf("explicit retention should parse: %v", err)
	}
	if explicit.SampleTextRetentionDays() != 7 || explicit.RecordRowRetentionDays() != 400 {
		t.Fatalf("显式值该照用 7/400，实际 %d/%d",
			explicit.SampleTextRetentionDays(), explicit.RecordRowRetentionDays())
	}

	now := time.Now()
	textOnlyID := seedAuditRecord(t, "block", "100 天前的原文", now.Add(-100*24*time.Hour))
	rowGoneID := seedAuditRecord(t, "block", "200 天前的原文", now.Add(-200*24*time.Hour))

	textDays := cfg.SampleTextRetentionDays()
	rowDays := cfg.RecordRowRetentionDays()
	if n, err := RequestAuditRecordTextPurge(ctx, now, time.Duration(textDays)*24*time.Hour); err != nil {
		t.Fatalf("text purge with defaults: %v", err)
	} else if n != 2 {
		t.Fatalf("默认 30 天该清掉 2 行原文, got %d", n)
	}
	if n, err := RequestAuditRecordPurge(ctx, now, time.Duration(rowDays)*24*time.Hour); err != nil {
		t.Fatalf("record purge with defaults: %v", err)
	} else if n != 1 {
		t.Fatalf("默认 180 天该删掉 1 行, got %d", n)
	}

	sample, ok := auditRecordSample(t, textOnlyID)
	if !ok {
		t.Fatalf("100 天前的行不该删（180 天内）")
	}
	if sample != "" {
		t.Fatalf("100 天前的原文该按默认 30 天清空，实际 %q", sample)
	}
	if _, ok := auditRecordSample(t, rowGoneID); ok {
		t.Fatalf("200 天前的行该按默认 180 天删掉")
	}
}

// 报告低-1：保留期换算不能溢出。天数是调用方乘 24h 传进来的（现已在
// relay/requestaudit 卡到可表示范围），本层再兜一次：超过 time.Duration 上限按上限算，
// 乘爆成负数仍按「一行不动」处理 —— 绝不算出一个偏早的 cutoff 把没到期的数据清掉。
func TestRequestAuditRetentionCutoffStaysInRange(t *testing.T) {
	now := time.Now()
	cutoff, ok := requestAuditRetentionCutoff(now, 30*24*time.Hour)
	if !ok || !cutoff.Equal(now.Add(-30*24*time.Hour)) {
		t.Fatalf("正常保留期该原样算 cutoff，ok=%v cutoff=%v", ok, cutoff)
	}
	// 可表示的最大保留期：按上限算，不溢出、不 panic、也不会落到 now 之后。
	cutoff, ok = requestAuditRetentionCutoff(now, requestAuditMaxRetention)
	if !ok || cutoff.After(now) {
		t.Fatalf("最大保留期该得到一个过去的 cutoff，ok=%v cutoff=%v", ok, cutoff)
	}
	// 天数 × 24h 乘爆成负数：任何负数都必须按「不动」处理。
	if _, ok := requestAuditRetentionCutoff(now, -time.Hour); ok {
		t.Fatal("负数保留期必须按不动处理（否则会把刚写的记录清掉）")
	}
}

func TestAuditMaintenanceBatchLimit(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now()
	old := now.Add(-200 * 24 * time.Hour)
	for i := 0; i < 201; i++ {
		seedAuditRecord(t, "block", "sample", old)
		seedCreative(t, model.CreativeDone, false, old)
	}
	for _, want := range []int64{200, 1, 0} {
		if n, err := RequestAuditRecordTextPurge(ctx, now, 24*time.Hour); err != nil || n != want {
			t.Fatalf("clear got %d, want %d: %v", n, want, err)
		}
		if n, err := ModelAuditCreativePurge(ctx, now); err != nil || n != want {
			t.Fatalf("creative got %d, want %d: %v", n, want, err)
		}
	}
	for _, want := range []int64{200, 1, 0} {
		if n, err := RequestAuditRecordPurge(ctx, now, 24*time.Hour); err != nil || n != want {
			t.Fatalf("delete got %d, want %d: %v", n, want, err)
		}
	}
}
