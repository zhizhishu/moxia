package relay

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

// request_audit_usage_test.go — 计量落库（next-1130 第 8 件计量补全）：多图逐批
// 计价、缓存零派发、无价不免费、未派发/失败、显式零与真实计量。

const (
	usageTestPricedModel   = "usage-test-priced-model"
	usageTestUnpricedModel = "usage-test-unpriced-model"
)

func setUsageTestPrice(t *testing.T) {
	t.Helper()
	price.SetLLMPrice(usageTestPricedModel, dbmodel.LLMPrice{Input: 2, Output: 8, CacheRead: 1, CacheWrite: 3})
	price.SetLLMPrice(usageTestUnpricedModel, dbmodel.LLMPrice{})
	t.Cleanup(func() {
		price.SetLLMPrice(usageTestPricedModel, dbmodel.LLMPrice{})
		price.SetLLMPrice(usageTestUnpricedModel, dbmodel.LLMPrice{})
	})
}

func auditUsageRecord(t *testing.T, method requestaudit.MethodOutcome, model string) dbmodel.RequestAuditRecord {
	t.Helper()
	recorder := captureAuditRecords(t)
	recordAuditRecord(9, 10, 11, 12, model, requestaudit.RequestInput{},
		requestaudit.Outcome{Audited: true, Methods: []requestaudit.MethodOutcome{method}}, 0)
	if len(recorder.rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(recorder.rows))
	}
	return recorder.rows[0]
}

func TestAuditRecordUsageAccounting(t *testing.T) {
	setUsageTestPrice(t)
	t.Run("real reported decisions", func(t *testing.T) {
		row := auditUsageRecord(t, requestaudit.MethodOutcome{
			Method: requestaudit.MethodDecisions, Called: true, Audited: true,
			DispatchCount: 1, UsageState: requestaudit.UsageStateReported,
			InputTokens: 100, OutputTokens: 7, CacheReadTokens: 30, CacheWriteTokens: 20,
			UsageSamples: []requestaudit.TokenUsage{{
				InputTokens: 100, OutputTokens: 7, CacheReadTokens: 30, CacheWriteTokens: 20,
			}},
			UpstreamModel: usageTestPricedModel, Model: usageTestPricedModel,
		}, usageTestPricedModel)
		if row.DispatchCount == nil || *row.DispatchCount != 1 || row.CacheHit ||
			row.UsageState != requestaudit.UsageStateReported || row.MissingUsageCalls != 0 ||
			row.CostState != "platform" || math.Abs(row.Cost-246e-6) > 1e-12 {
			t.Fatalf("row = %+v, want reported platform 246e-6", row)
		}
	})
	t.Run("real reported openai", func(t *testing.T) {
		row := auditUsageRecord(t, requestaudit.MethodOutcome{
			Method: requestaudit.MethodOpenAI, Called: true, Audited: true,
			DispatchCount: 1, UsageState: requestaudit.UsageStateReported,
			InputTokens: 12, OutputTokens: 3,
			UsageSamples:  []requestaudit.TokenUsage{{InputTokens: 12, OutputTokens: 3}},
			UpstreamModel: usageTestPricedModel, Model: usageTestPricedModel,
		}, usageTestPricedModel)
		want := (12*2 + 3*8) * 1e-6
		if row.DispatchCount == nil || *row.DispatchCount != 1 || row.CostState != "platform" ||
			row.UsageState != requestaudit.UsageStateReported || math.Abs(row.Cost-want) > 1e-12 {
			t.Fatalf("row = %+v, want reported openai platform %g", row, want)
		}
	})
	t.Run("explicit zero is reported not missing", func(t *testing.T) {
		row := auditUsageRecord(t, requestaudit.MethodOutcome{
			Method: requestaudit.MethodDecisions, Called: true, Audited: true,
			DispatchCount: 1, UsageState: requestaudit.UsageStateReported,
			UsageSamples:  []requestaudit.TokenUsage{{}},
			UpstreamModel: usageTestPricedModel, Model: usageTestPricedModel,
		}, usageTestPricedModel)
		if row.UsageState != requestaudit.UsageStateReported || row.MissingUsageCalls != 0 ||
			row.CostState != "platform" || row.Cost != 0 || row.InputTokens != 0 || row.OutputTokens != 0 {
			t.Fatalf("row = %+v, want explicit zero reported platform", row)
		}
	})
	t.Run("missing usage is unknown not free", func(t *testing.T) {
		for _, method := range []string{requestaudit.MethodDecisions, requestaudit.MethodOpenAI} {
			row := auditUsageRecord(t, requestaudit.MethodOutcome{
				Method: method, Called: true, Audited: false,
				DispatchCount: 1, UsageState: requestaudit.UsageStateMissing, MissingUsageCalls: 1,
				UpstreamModel: usageTestPricedModel, Model: usageTestPricedModel,
			}, usageTestPricedModel)
			if row.DispatchCount == nil || *row.DispatchCount != 1 ||
				row.UsageState != requestaudit.UsageStateMissing || row.MissingUsageCalls != 1 ||
				row.CostState != "platform_unknown" || row.Cost != 0 {
				t.Fatalf("%s row = %+v, want missing usage platform_unknown", method, row)
			}
		}
	})
	t.Run("unpriced is not free", func(t *testing.T) {
		row := auditUsageRecord(t, requestaudit.MethodOutcome{
			Method: requestaudit.MethodOpenAI, Called: true, Audited: true,
			DispatchCount: 1, UsageState: requestaudit.UsageStateReported,
			InputTokens: 10, OutputTokens: 1,
			UsageSamples:  []requestaudit.TokenUsage{{InputTokens: 10, OutputTokens: 1}},
			UpstreamModel: usageTestUnpricedModel, Model: usageTestUnpricedModel,
		}, usageTestUnpricedModel)
		if row.CostState != "platform_unpriced" || row.Cost != 0 ||
			row.UsageState != requestaudit.UsageStateReported || row.MissingUsageCalls != 0 {
			t.Fatalf("row = %+v, want platform_unpriced", row)
		}
	})
	t.Run("cache hit has zero dispatch and zero cost", func(t *testing.T) {
		for _, method := range []string{requestaudit.MethodDecisions, requestaudit.MethodOpenAI} {
			row := auditUsageRecord(t, requestaudit.MethodOutcome{
				Method: method, Called: false, Audited: true, CacheHit: true,
				UsageState:    requestaudit.UsageStateNone,
				UpstreamModel: usageTestPricedModel, Model: usageTestPricedModel,
			}, usageTestPricedModel)
			if row.DispatchCount == nil || *row.DispatchCount != 0 || !row.CacheHit ||
				row.UsageState != requestaudit.UsageStateNone || row.MissingUsageCalls != 0 ||
				row.CostState != "platform_zero" || row.Cost != 0 {
				t.Fatalf("%s row = %+v, want cache hit zero dispatch", method, row)
			}
		}
	})
	t.Run("not dispatched failure is zero", func(t *testing.T) {
		row := auditUsageRecord(t, requestaudit.MethodOutcome{
			Method: requestaudit.MethodOpenAI, Called: false, Audited: false,
			UsageState:    requestaudit.UsageStateNone,
			UpstreamModel: usageTestPricedModel, Model: usageTestPricedModel,
		}, usageTestPricedModel)
		if row.DispatchCount == nil || *row.DispatchCount != 0 || row.CacheHit ||
			row.UsageState != requestaudit.UsageStateNone || row.MissingUsageCalls != 0 ||
			row.CostState != "platform_zero" || row.Cost != 0 {
			t.Fatalf("row = %+v, want zero dispatch failure", row)
		}
	})
	t.Run("partial usage is unknown with known share cost", func(t *testing.T) {
		row := auditUsageRecord(t, requestaudit.MethodOutcome{
			Method: requestaudit.MethodOpenAI, Called: true, Audited: true,
			DispatchCount: 2, MissingUsageCalls: 1, UsageState: requestaudit.UsageStatePartial,
			InputTokens: 10, OutputTokens: 1,
			UsageSamples:  []requestaudit.TokenUsage{{InputTokens: 10, OutputTokens: 1}},
			UpstreamModel: usageTestPricedModel, Model: usageTestPricedModel,
		}, usageTestPricedModel)
		want := (10*2 + 1*8) * 1e-6
		if row.DispatchCount == nil || *row.DispatchCount != 2 || row.MissingUsageCalls != 1 ||
			row.UsageState != requestaudit.UsageStatePartial || row.CostState != "platform_unknown" ||
			math.Abs(row.Cost-want) > 1e-12 {
			t.Fatalf("row = %+v, want partial platform_unknown with known share %g", row, want)
		}
	})
	t.Run("estimated decisions keeps estimated state", func(t *testing.T) {
		row := auditUsageRecord(t, requestaudit.MethodOutcome{
			Method: requestaudit.MethodDecisions, Called: true, Audited: true,
			DispatchCount: 1, Estimated: true, MissingUsageCalls: 1,
			UsageState: requestaudit.UsageStateEstimated, InputTokens: 50,
			UpstreamModel: usageTestPricedModel, Model: usageTestPricedModel,
		}, usageTestPricedModel)
		if row.CostState != "platform_estimated" || math.Abs(row.Cost-100e-6) > 1e-12 ||
			row.UsageState != requestaudit.UsageStateEstimated || row.MissingUsageCalls != 1 {
			t.Fatalf("row = %+v, want platform_estimated 100e-6", row)
		}
	})
	t.Run("local method is zero", func(t *testing.T) {
		row := auditUsageRecord(t, requestaudit.MethodOutcome{
			Method: requestaudit.MethodLocal, Audited: true, UsageState: requestaudit.UsageStateNone,
		}, "")
		if row.DispatchCount == nil || *row.DispatchCount != 0 || row.CacheHit ||
			row.UsageState != requestaudit.UsageStateNone || row.CostState != "platform_zero" || row.Cost != 0 {
			t.Fatalf("row = %+v, want local platform_zero", row)
		}
	})
	t.Run("zero methods config incomplete", func(t *testing.T) {
		recorder := captureAuditRecords(t)
		recordAuditRecord(1, 2, 3, 4, "usage-test-config", requestaudit.RequestInput{},
			requestaudit.Outcome{Audited: false, Reason: requestaudit.ReasonConfigIncomplete}, 0)
		if len(recorder.rows) != 1 {
			t.Fatalf("rows = %d, want 1", len(recorder.rows))
		}
		row := recorder.rows[0]
		if row.Method != requestaudit.MethodDecisions || row.Called || row.DispatchCount == nil || *row.DispatchCount != 0 ||
			row.UsageState != requestaudit.UsageStateNone || row.CostState != "platform_zero" ||
			row.Reason != requestaudit.ReasonConfigIncomplete {
			t.Fatalf("row = %+v, want config incomplete zero dispatch", row)
		}
	})
}

// 多图按每批自己的输入 token 套上下文档位，不把多批拼成一个长上下文。
func TestAuditMethodCostPricesEachBatchSeparately(t *testing.T) {
	p := dbmodel.LLMPrice{Input: 1, Output: 2}
	p.ContextRates = dbmodel.EncodeContextRates([]dbmodel.ContextRate{{
		Over: 100, FullRequest: true, LLMPrice: dbmodel.LLMPrice{Input: 10, Output: 20},
	}})
	method := requestaudit.MethodOutcome{
		InputTokens: 120, OutputTokens: 4,
		UsageSamples: []requestaudit.TokenUsage{
			{InputTokens: 60, OutputTokens: 2},
			{InputTokens: 60, OutputTokens: 2},
		},
	}
	want := (60*1 + 2*2 + 60*1 + 2*2) * 1e-6
	if got := auditMethodCost(method, p); math.Abs(got-want) > 1e-12 {
		t.Fatalf("per-batch cost = %g, want %g", got, want)
	}
	if aggregate := decisionAuditCost(method, p); math.Abs(aggregate-(120*10+4*20)*1e-6) > 1e-12 {
		t.Fatalf("fixture aggregate cost = %g, want the long-context quote", aggregate)
	}
}

// 多图走完整 blocksChannel 接线：两张图两批各报 60/2 token，按批计价并落库。
func TestBlocksChannelRecordsMultiImageUsage(t *testing.T) {
	setUsageTestPrice(t)
	recorder := captureAuditRecords(t)
	var calls atomic.Int32
	useAuditHookMocks(t, nil, func(context.Context, int, string, requestaudit.ModerationInput) (*requestaudit.ModerationResult, bool, error) {
		calls.Add(1)
		return &requestaudit.ModerationResult{
			Categories:     map[string]bool{"violence": false},
			CategoryScores: map[string]float64{"violence": 0.1},
			Usage:          &requestaudit.TokenUsage{InputTokens: 60, OutputTokens: 2},
		}, true, nil
	})
	cfg := &requestaudit.Config{
		Enabled: true, Scope: requestaudit.ScopeGlobal,
		OpenAI: &requestaudit.OpenAIConfig{
			ChannelID: 70, Model: usageTestPricedModel,
			CategoryThresholds: map[string]float64{"violence": 0.5},
		},
	}
	plan := newRequestAuditPlan(cfg, 42)
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"two images"},{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ=="}},{"type":"image_url","image_url":{"url":"data:image/png;base64,Yg=="}}]}]}`)
	if plan.blocksChannel(context.Background(), 7, auditSampleOf(body)) {
		t.Fatal("clean multi-image request blocked")
	}
	if calls.Load() != 2 || len(recorder.rows) != 1 {
		t.Fatalf("moderation calls = %d, rows = %d, want 2 and 1", calls.Load(), len(recorder.rows))
	}
	row := recorder.rows[0]
	want := (60*2 + 2*8 + 60*2 + 2*8) * 1e-6
	if row.Method != requestaudit.MethodOpenAI || row.DispatchCount == nil || *row.DispatchCount != 2 ||
		row.UsageState != requestaudit.UsageStateReported || row.MissingUsageCalls != 0 ||
		row.InputTokens != 120 || row.OutputTokens != 4 || row.CostState != "platform" ||
		math.Abs(row.Cost-want) > 1e-12 {
		t.Fatalf("row = %+v, want 2 dispatched batches at cost %g", row, want)
	}
}

func TestAuditRecordJSONOmitsHistoricalAccounting(t *testing.T) {
	raw, err := json.Marshal(dbmodel.RequestAuditRecord{})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"dispatch_count", "cache_hit", "usage_state", "missing_usage_calls"} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("historical zero record leaks %q: %s", field, raw)
		}
	}
	dispatch := int64(0)
	raw, err = json.Marshal(dbmodel.RequestAuditRecord{
		DispatchCount: &dispatch, UsageState: requestaudit.UsageStateNone,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"dispatch_count":0`) || !strings.Contains(string(raw), `"usage_state":"none"`) {
		t.Fatalf("new explicit zero record = %s, want dispatch_count 0 and usage_state none", raw)
	}
}
