package op

import (
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func TestAuditCostSeparatesCloudStagesWithoutRepricingHistory(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	zero, one, three := int64(0), int64(1), int64(3)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(-time.Hour)
	rows := []model.RequestAuditRecord{
		{Method: "openai", Called: true, DispatchCount: &three, UsageState: "partial", MissingUsageCalls: 1, InputTokens: 24, Cost: 0.125, CostState: "platform_unknown"},
		{Method: "openai", Called: true, CostState: "platform_zero"},
		{Method: "openai", Called: false, DispatchCount: &zero, CacheHit: true, InputTokens: 999, Cost: 9},
		{Method: "decisions", Called: true, DispatchCount: &one, InputTokens: 10, OutputTokens: 3, Cost: 0.25, CostState: "platform_estimated", UsageState: "estimated", MissingUsageCalls: 1},
		{Method: "decisions", Called: true, DispatchCount: &one, CostState: "platform_unpriced", InputTokens: 6, UsageState: "reported"},
		{Method: "decisions", Called: false, Verdict: "block", CacheHit: true, DispatchCount: &zero},
		{Method: "decisions", Called: false, Verdict: "unaudited", DispatchCount: &zero},
		{PolicyEvent: model.PolicyEventReplayBlocked, Called: true, Cost: 40, Verdict: "block"},
		{Method: "local", Called: true, Cost: 40, Verdict: "pass"},
		{Method: "decisions", Called: true, DispatchCount: &one, UsageState: "reported", CostState: "platform", AuditModel: "other"},
	}
	for i := range rows {
		rows[i].CreatedAt, rows[i].RelayLogID = now, 991
		if rows[i].AuditModel == "" {
			rows[i].AuditModel = "same-alias"
		}
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	r, err := RequestAuditCosts(ctx, 7)
	if err != nil || len(r.Rows) != 1 || len(r.Cloud) != 3 {
		t.Fatalf("report %+v: %v", r, err)
	}
	if r.Rows[0].Calls != 5 || r.Rows[0].Cost != 0.25 || r.BlocksByStage.Policy != 1 || r.Rows[0].Blocked != 2 {
		t.Fatalf("legacy total or event attribution changed: %+v", r)
	}
	known, decision, check := r.Cloud[0], r.Cloud[1], r.Cloud[2]
	if known.Model != "other" || known.Cost != 0 || known.UnknownRounds != 0 || known.Rounds != 1 {
		t.Fatalf("explicit zero lost: %+v", known)
	}
	if decision.Method != "decisions" || decision.Dispatches != 2 || decision.CacheHits != 1 || decision.InputTokens != 16 || decision.OutputTokens != 3 ||
		decision.Cost != 0.25 || decision.EstimatedCost != 0.25 || decision.EstimatedRounds != 1 || decision.UnpricedRounds != 1 || decision.Blocked != 1 {
		t.Fatalf("decision figures: %+v", decision)
	}
	if check.Method != "openai" || check.Dispatches != 3 || check.LegacyRounds != 1 || check.Rounds != 2 || check.InputTokens != 24 ||
		check.CacheHits != 1 || check.UnknownRounds != 2 || check.MissingUsageCalls != 1 || check.Cost != 0.125 {
		t.Fatalf("moderation figures: %+v", check)
	}
}
