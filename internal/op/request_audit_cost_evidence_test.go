package op

import (
	"slices"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

// 验的是同一关联号下已落库的合成行，不是一次真实请求会经历全部互斥分支。
func TestAuditCostsSharedRelayEvidence(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	const relayID int64 = 8101
	at := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	rows := []model.RequestAuditRecord{
		{Method: "local", Verdict: "pass", CostState: "platform_zero"},
		{Method: "openai", Called: true, Verdict: "pass", CostState: "platform_zero"},
		{Method: "decisions", Called: true, Verdict: "pass", InputTokens: 12, OutputTokens: 3, Cost: 0.25, CostState: "platform"},
		// 两种缓存命中后的存储形态；仅凭 Called=false 不能证明命中原因。
		{Method: "decisions", Verdict: "pass", CostState: "platform_zero"},
		{Method: "openai", Verdict: "pass", CostState: "platform_zero"},
		{PolicyEvent: model.PolicyEventReplayBlocked, Verdict: "block", CostState: "platform"},
		{Called: true, Verdict: "pass", InputTokens: 7, OutputTokens: 2, CostState: "platform_unpriced"},
		// 历史行可能没有定价状态，不能推断其当时是免费还是缺价。
		{Called: true, Verdict: "pass", InputTokens: 5, OutputTokens: 1},
		{Method: "decisions", Called: true, Verdict: "pass", InputTokens: 9, Cost: 0.125, CostState: "platform_estimated"},
		{Method: "decisions", Verdict: "unaudited", Reason: requestaudit.ReasonConfigIncomplete, CostState: "platform_zero"},
	}
	for i := range rows {
		rows[i].ID = uint(101 + i)
		rows[i].RelayLogID, rows[i].CreatedAt = relayID, at
	}
	if err := db.GetDB().WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	// 明细按关联号过滤；日报没有该过滤，另一日另一关联号仍要有自己的桶。
	otherDay := at.AddDate(0, 0, -1)
	other := model.RequestAuditRecord{
		RelayLogID: relayID + 1, CreatedAt: otherDay, Method: "decisions", Called: true,
		Verdict: "pass", CostState: "platform", InputTokens: 64, Cost: 0.5,
	}
	if err := RequestAuditRecordCreate(ctx, other); err != nil {
		t.Fatal(err)
	}
	checkIDs := func(method string, positions ...int) {
		t.Helper()
		records, total, err := RequestAuditRecordList(ctx, RequestAuditRecordListFilter{RelayLogID: relayID, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		want, got := make([]uint, len(positions)), make([]uint, len(records))
		for i, pos := range positions {
			want[i] = rows[pos].ID
		}
		for i, r := range records {
			got[i] = r.ID
			if r.RelayLogID != relayID {
				t.Fatalf("method=%q: unexpected relay ID %d", method, r.RelayLogID)
			}
		}
		if total != int64(len(want)) || !slices.Equal(got, want) {
			t.Fatalf("method=%q: total=%d IDs=%v, want %v", method, total, got, want)
		}
	}
	checkIDs("", 9, 8, 7, 6, 5, 4, 3, 2, 1, 0)
	checkIDs("policy", 5)
	checkIDs("decisions", 9, 8, 7, 6, 3, 2)

	report, err := RequestAuditCosts(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	want := []RequestAuditCostDay{
		{
			Date: at.Format(time.DateOnly), OpenAICalls: 1, DecisionsCalls: 4, LocalRuns: 1,
			Calls: 5, Blocked: 1, ConfigIncomplete: 1, InputTokens: 33, OutputTokens: 6,
			UnpricedCalls: 1, EstimatedCalls: 1, Cost: 0.375, DecisionsCost: 0.375,
		},
		{
			Date: otherDay.Format(time.DateOnly), DecisionsCalls: 1, Calls: 1,
			InputTokens: 64, Cost: 0.5, DecisionsCost: 0.5,
		},
	}
	if !slices.Equal(report.Rows, want) {
		t.Fatalf("daily rows=%+v, want %+v", report.Rows, want)
	}
	if report.BlocksByStage != (AuditBlocksByStage{Policy: 1}) {
		t.Fatalf("blocks=%+v, want only one policy block", report.BlocksByStage)
	}
}

// 故意污染非决策/未派发行的数值，避免全填零时错误的无条件 SUM 也能通过。
func TestAuditCostsRejectStraySpend(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	at := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	rows := []model.RequestAuditRecord{
		{Method: "local", Called: true, Verdict: "pass", InputTokens: 11, OutputTokens: 11, Cost: 1},
		{Method: "openai", Called: true, Verdict: "pass", InputTokens: 2, OutputTokens: 22, Cost: 2},
		{Method: "decisions", Verdict: "pass", InputTokens: 33, OutputTokens: 33, Cost: 4, CostState: "platform_estimated"},
		{Method: "openai", Verdict: "pass", InputTokens: 44, OutputTokens: 44, Cost: 8},
		{Method: "decisions", Called: true, Verdict: "unaudited", Reason: requestaudit.ReasonConfigIncomplete, InputTokens: 55, OutputTokens: 55, Cost: 16, CostState: "platform_unpriced"},
	}
	for i := range rows {
		rows[i].RelayLogID, rows[i].CreatedAt = 8103, at
	}
	if err := db.GetDB().WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	report, err := RequestAuditCosts(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	// 当前读取器认可已派发 openai 行的已存输入，不采信其输出或金额。
	want := []RequestAuditCostDay{{
		Date: at.Format(time.DateOnly), Calls: 1, OpenAICalls: 1,
		LocalRuns: 1, ConfigIncomplete: 1, InputTokens: 2,
	}}
	if !slices.Equal(report.Rows, want) {
		t.Fatalf("daily rows=%+v, want %+v", report.Rows, want)
	}
}
