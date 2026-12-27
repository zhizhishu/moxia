package op

import (
	"slices"
	"testing"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
)

func TestRequestAuditRecordPreservesStoredText(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	const id = -72144
	snapshot.Channels.Set(id, model.Channel{CustomHeader: []model.CustomHeader{{HeaderKey: "X-Region", HeaderValue: "east"}}})
	t.Cleanup(func() { snapshot.Channels.Del(id) })
	rec := model.RequestAuditRecord{RelayLogID: 71244, Verdict: "block", SampleText: "east & west", Reason: "east"}
	if err := RequestAuditRecordCreate(ctx, &rec); err != nil {
		t.Fatal(err)
	}
	got, _, err := RequestAuditRecordList(ctx, RequestAuditRecordListFilter{RelayLogID: rec.RelayLogID})
	if err != nil || len(got) != 1 || got[0].SampleText != rec.SampleText || got[0].Reason != rec.Reason {
		t.Fatalf("admin audit evidence changed, rows=%d err=%v", len(got), err)
	}
}

func TestRequestAuditRecordFilters(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	rows := []model.RequestAuditRecord{
		{ID: 1, Verdict: "pass"},
		{ID: 2, Method: "decisions", Verdict: "pass", RulesHit: "r1"},
		{ID: 3, Method: "openai", Verdict: "pass", Reason: "partially uncovered: image"},
		{ID: 4, Method: "openai", Verdict: "pass", Reason: "uncovered categories: hate"},
		{ID: 5, Method: "local", Verdict: "warn"},
		{ID: 6, Method: "reply_local", Verdict: "block"},
		{ID: 7, Verdict: "block", PolicyEvent: model.PolicyEventReplayBlocked},
		{ID: 8, Verdict: "released", PolicyEvent: model.PolicyEventAdminRelease},
		{ID: 9, Method: "decisions", Verdict: "unaudited"},
		{ID: 10, Method: "openai", Verdict: "pass", RulesHit: "openai:hate"},
		{ID: 11, Method: "openai", Verdict: "pass", Reason: "ok"},
	}
	now := time.Now()
	for i := range rows {
		rows[i].CreatedAt = now
		rows[i].APIKeyID = 29
	}
	rows[9].APIKeyID = 30
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}

	// 同一批数据按两个维度分别标出预期 ID，再取交集，覆盖所有组合和空结果。
	all := []uint{11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}
	methods := map[string][]uint{
		"": all, "decisions": {9, 2, 1}, "openai": {11, 10, 4, 3},
		"local": {5}, "reply_local": {6}, "policy": {8, 7},
	}
	verdicts := map[string][]uint{
		"": all, "block": {7, 6}, "warn": {10, 5, 2}, "unaudited": {9},
		"pass": {11, 10, 4, 3, 2, 1}, "released": {8}, "abnormal": {10, 9, 7, 6, 5, 4, 3, 2},
	}
	for method, ids := range methods {
		for verdict, matches := range verdicts {
			f := RequestAuditRecordListFilter{Method: method, Verdict: verdict}
			if !f.Valid() {
				t.Fatalf("rejected %+v", f)
			}
			records, total, err := RequestAuditRecordList(ctx, f)
			var got, want []uint
			for _, row := range records {
				got = append(got, row.ID)
			}
			for _, id := range ids {
				if slices.Contains(matches, id) {
					want = append(want, id)
				}
			}
			if err != nil || total != int64(len(want)) || !slices.Equal(got, want) {
				t.Fatalf("%+v: got %v total=%d err=%v, want %v", f, got, total, err, want)
			}
		}
	}
	f := RequestAuditRecordListFilter{Method: "openai", Verdict: "abnormal", APIKeyID: 29, Page: 2, PageSize: 1}
	page, total, err := RequestAuditRecordList(ctx, f)
	if err != nil || total != 2 || len(page) != 1 || page[0].ID != 3 {
		t.Fatalf("filtered page: %+v total=%d err=%v", page, total, err)
	}
}

func TestRequestAuditReplyGuardCost(t *testing.T) {
	ctx := setupAuditQueueTest(t)
	now := time.Now().UTC()
	rows := []model.RequestAuditRecord{
		{CreatedAt: now, Method: "reply_local", Verdict: "block"},
		// 即使误带了上游字段，中途本地拦截也不能进入调用、用量或费用。
		{CreatedAt: now, Method: "reply_local", Verdict: "block", Called: true, InputTokens: 99, OutputTokens: 8, Cost: 1},
		{CreatedAt: now, Method: "local", Verdict: "pass"},
		{CreatedAt: now, Method: "openai", Verdict: "pass", RulesHit: "openai:hate", Called: true},
		{CreatedAt: now, Method: "decisions", Verdict: "pass", Called: true, InputTokens: 12, OutputTokens: 3, Cost: 0.25},
		{CreatedAt: now, Verdict: "pass", Called: true, Cost: 0.125},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	days, err := RequestAuditCostByDay(ctx, 7)
	want := RequestAuditCostDay{
		Date: now.Format(time.DateOnly), Calls: 3, DecisionsCalls: 2, OpenAICalls: 1,
		LocalRuns: 1, ReplyGuardBlocks: 2, Blocked: 2, Warned: 1,
		InputTokens: 12, OutputTokens: 3, DecisionsCost: 0.375, Cost: 0.375,
	}
	if err != nil || len(days) != 1 || days[0] != want {
		t.Fatalf("got %+v err=%v, want %+v", days, err, want)
	}
}
