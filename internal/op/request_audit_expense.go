package op

import (
	"sort"
	"time"

	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
)

// AuditCloudUsage is an administrator-only breakdown of platform expense. It
// never participates in the user's balance, quota, or business usage totals.
// One moderation round may issue multiple requests. Old records know only
// that at least one call was made; never backfill those counts from today's rules.
type AuditCloudUsage struct {
	Date              string  `json:"date"`
	Method            string  `json:"method"`
	Model             string  `json:"model"`
	Rounds            int64   `json:"rounds"`
	Dispatches        int64   `json:"dispatches"`
	LegacyRounds      int64   `json:"legacy_rounds"`
	CacheHits         int64   `json:"cache_hits"`
	InputTokens       int64   `json:"input_tokens"`
	OutputTokens      int64   `json:"output_tokens"`
	MissingUsageCalls int64   `json:"missing_usage_calls"`
	UnpricedRounds    int64   `json:"unpriced_rounds"`
	UnknownRounds     int64   `json:"unknown_rounds"`
	EstimatedRounds   int64   `json:"estimated_rounds"`
	Blocked           int64   `json:"blocked"`
	Cost              float64 `json:"cost"`
	EstimatedCost     float64 `json:"estimated_cost"`
}

type auditExpenseRow struct {
	CreatedAt                       time.Time
	PolicyEvent, Method, AuditModel string
	Called, CacheHit                bool
	Verdict, Reason, RulesHit       string
	InputTokens, OutputTokens       int64
	Cost                            float64
	CostState, UsageState           string
	DispatchCount                   *int64
	MissingUsageCalls               int64
}

type auditExpenseIndex map[[3]string]*AuditCloudUsage

func (a auditExpenseIndex) add(date string, row auditExpenseRow) {
	if row.PolicyEvent != "" || (!row.Called && !row.CacheHit) {
		return
	}
	method := row.Method
	if method == "" {
		method = requestaudit.MethodDecisions
	}
	if method != requestaudit.MethodDecisions && method != requestaudit.MethodOpenAI {
		return
	}
	key := [3]string{date, method, row.AuditModel}
	m := a[key]
	if m == nil {
		m = &AuditCloudUsage{Date: date, Method: method, Model: row.AuditModel}
		a[key] = m
	}
	if row.Verdict == "block" {
		m.Blocked++
	}
	if !row.Called {
		m.CacheHits++
		return
	}
	m.Rounds++
	if row.DispatchCount == nil || *row.DispatchCount < 1 {
		m.LegacyRounds++
	} else {
		m.Dispatches += *row.DispatchCount
	}
	m.InputTokens += row.InputTokens
	m.OutputTokens += row.OutputTokens
	m.MissingUsageCalls += row.MissingUsageCalls
	if row.CostState == "platform_estimated" || row.UsageState == requestaudit.UsageStateEstimated {
		m.EstimatedRounds++
		m.EstimatedCost += row.Cost
	}
	switch {
	case row.CostState == "platform_unpriced":
		m.UnpricedRounds++
	case row.CostState == "platform_unknown" || row.UsageState == requestaudit.UsageStatePartial ||
		row.UsageState == requestaudit.UsageStateMissing:
		m.UnknownRounds++
	case row.UsageState == "" && row.Cost == 0:
		// A historical zero (especially on a multi-image moderation) is not a receipt.
		m.UnknownRounds++
	}
	if row.CostState != "platform_unpriced" {
		m.Cost += row.Cost
	}
}

func (a auditExpenseIndex) sorted() []AuditCloudUsage {
	out := make([]AuditCloudUsage, 0, len(a))
	for _, item := range a {
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date > out[j].Date
		}
		if out[i].Method != out[j].Method {
			return out[i].Method < out[j].Method
		}
		return out[i].Model < out[j].Model
	})
	return out
}
