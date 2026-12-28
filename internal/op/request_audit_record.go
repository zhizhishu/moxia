package op

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"gorm.io/gorm"
)

// 拦截/审查记录的列表分页默认值与上限，与日志列表（/api/v1/log/list）、
// 视频任务列表（/api/v1/video-task/list）保持同一套口径：同一屏上的列表翻页
// 不该因为换了张表就换一套数字。导出给 handler 复用，口径不写两份。
const (
	RequestAuditRecordDefaultPageSize = 20
	RequestAuditRecordMaxPageSize     = 100
)

// RequestAuditRecordListFilter 是拦截记录列表的查询条件。
// APIKeyID 为 0 = 不按 Key 过滤（风控审查页默认看全部）。
type RequestAuditRecordListFilter struct {
	RelayLogID int64
	APIKeyID   int
	Method     string
	Verdict    string
	Page       int
	PageSize   int
}

func (f RequestAuditRecordListFilter) Valid() bool {
	if f.RelayLogID < 0 {
		return false
	}
	switch f.Method {
	case "", requestaudit.MethodDecisions, requestaudit.MethodOpenAI, requestaudit.MethodLocal, requestaudit.MethodReplyLocal, "policy":
	default:
		return false
	}
	switch f.Verdict {
	case "", "block", "warn", "unaudited", "pass", "released", "observe", "abnormal":
		return true
	}
	return false
}

// RequestAuditRecordList 按创建时间倒序返回一页审查记录，同时给出总数。
//
// 只读、不做聚合：命中规则与分数是记账时写死的原值（rules_hit / max_score），
// 这里不改写、不按当前规则表重算——历史记录记的是当时的结论。
func RequestAuditRecordList(ctx context.Context, f RequestAuditRecordListFilter) ([]model.RequestAuditRecord, int64, error) {
	page := f.Page
	if page < 1 {
		page = 1
	}
	pageSize := f.PageSize
	if pageSize < 1 {
		pageSize = RequestAuditRecordDefaultPageSize
	}
	if pageSize > RequestAuditRecordMaxPageSize {
		pageSize = RequestAuditRecordMaxPageSize
	}

	// 每次都从零拼一条新查询：GORM 的 Count 会改写同一条 statement，
	// 拿 Count 之后的对象继续 Find 会把 count(*) 的 select 带过去。
	scoped := func() *gorm.DB {
		q := db.GetDB().WithContext(ctx).Model(&model.RequestAuditRecord{})
		if f.RelayLogID > 0 {
			q = q.Where("relay_log_id = ?", f.RelayLogID)
		}
		if f.APIKeyID > 0 {
			q = q.Where("api_key_id = ?", f.APIKeyID)
		}
		// 政策事件的 method 也可能为空，不能混入旧的决策记录。
		if f.Method == "policy" {
			q = q.Where("policy_event <> ''")
		} else if f.Method != "" {
			q = q.Where("(policy_event = '' OR policy_event IS NULL)")
			if f.Method == requestaudit.MethodDecisions {
				q = q.Where("(method = ? OR method = '' OR method IS NULL)", f.Method)
			} else {
				q = q.Where("method = ?", f.Method)
			}
		}
		const warning = "(verdict = 'warn' OR (verdict = 'pass' AND rules_hit <> ''))"
		switch f.Verdict {
		case "warn":
			q = q.Where(warning)
		case "abnormal":
			// 部分覆盖仍记 pass；兼容早期只标出缺失类别的写法。
			q = q.Where("(verdict IN ('block', 'unaudited', 'observe') OR "+warning+
				" OR (verdict = 'pass' AND (reason LIKE ? OR reason LIKE ?)))",
				"partially uncovered:%", "uncovered categories:%")
		case "block", "unaudited", "pass", "released", "observe":
			q = q.Where("verdict = ?", f.Verdict)
		}
		return q
	}

	var total int64
	if err := scoped().Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var records []model.RequestAuditRecord
	// created_at 可能同秒（批量并发审查），再按 id 倒序兜底，分页才不会漏行/重行。
	if err := scoped().
		Order("created_at DESC, id DESC").
		Limit(pageSize).
		Offset((page - 1) * pageSize).
		Find(&records).Error; err != nil {
		return nil, 0, err
	}
	// This endpoint is admin-only. Preserve stored evidence across channel changes.
	return records, total, nil
}

// RequestAuditRecordCreate 插入一条审查/拦截记录。
//
// next-1130 第 2 件把「上游政策拒绝 / 重发拦截 / 管理员解除」三类事件也落在这一张表上
// （字段见 model.RequestAuditRecord 的 Policy* 系列），relay 记账与管理员解除留痕共用
// 这一个写入口，免得两边各拼一份 insert。
func RequestAuditRecordCreate(ctx context.Context, rec model.RequestAuditRecord) error {
	store := db.GetDB()
	if store == nil {
		return gorm.ErrInvalidDB
	}
	return store.WithContext(ctx).Create(&rec).Error
}

// RequestAuditCostDay 按天的审查调用聚合（next-1130 第 3 笔 + legacy 合成，Fusion 18:01 口径）。
// OpenAI 统计有派发的审查轮次（一轮可含多个图审请求）；decisions 计调用，local 计运行。config_incomplete
// 只数 verdict=unaudited 且 reason 精确匹配的行（零调用零 tokens）；calls = openai+decisions。
// 向后兼容：cost 只含决策；平台云端两种来源的分账见 report.Cloud。
type RequestAuditCostDay struct {
	Date             string  `json:"date"`
	OpenAICalls      int64   `json:"openai_calls"`
	DecisionsCalls   int64   `json:"decisions_calls"`
	LocalRuns        int64   `json:"local_runs"`
	ReplyGuardBlocks int64   `json:"reply_guard_blocks"`
	ConfigIncomplete int64   `json:"config_incomplete"`
	Blocked          int64   `json:"blocked"`
	Warned           int64   `json:"warned"`
	Calls            int64   `json:"calls"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	UnpricedCalls    int64   `json:"unpriced_calls"`
	EstimatedCalls   int64   `json:"estimated_calls"`
	Cost             float64 `json:"cost"`
	DecisionsCost    float64 `json:"decisions_cost"`
}

// RequestAuditCostByDay 返回最近 days 天按天的调用聚合。method 空串的旧行
// 按 decisions 计（「旧行仍是 decisions」）。只读聚合，不改写原值。
// 跨库写法（Fusion 18:01）：时间下界和按天分桶都在 Go 侧算——date() 是 SQLite 专用，
// MySQL/PostgreSQL 部署不能用。只扫需要的列，按 UTC 日期聚合（与 created_at 展示口径一致）。
func RequestAuditCostByDay(ctx context.Context, days int) ([]RequestAuditCostDay, error) {
	report, err := RequestAuditCosts(ctx, days)
	return report.Rows, err
}

type AuditBlocksByStage struct {
	Local     int64 `json:"local"`
	OpenAI    int64 `json:"openai"`
	Decisions int64 `json:"decisions"`
	Reply     int64 `json:"reply"`
	Policy    int64 `json:"policy"`
}

func (b *AuditBlocksByStage) add(method, policy string) {
	if policy != "" {
		b.Policy++
		return
	}
	switch method {
	case requestaudit.MethodLocal:
		b.Local++
	case requestaudit.MethodOpenAI:
		b.OpenAI++
	case requestaudit.MethodReplyLocal:
		b.Reply++
	case "", requestaudit.MethodDecisions:
		b.Decisions++
	}
}

type AuditRuleHit struct {
	RuleID string    `json:"rule_id"`
	Hits   int64     `json:"hits"`
	Blocks int64     `json:"blocks"`
	LastAt time.Time `json:"last_at"`
}

type RequestAuditCostReport struct {
	Cloud         []AuditCloudUsage     `json:"cloud"`
	Rows          []RequestAuditCostDay `json:"rows"`
	BlocksByStage AuditBlocksByStage    `json:"blocks_by_stage"`
	RuleHits      []AuditRuleHit        `json:"rule_hits"`
}

// 按 UTC 自然日拆账，规则统计固定看近 7 日。一次扫描，不加载任何原文。
func RequestAuditCosts(ctx context.Context, days int) (RequestAuditCostReport, error) {
	var report RequestAuditCostReport
	if days < 1 {
		days = 7
	}
	if days > 90 {
		days = 90
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	rows, err := db.GetDB().WithContext(ctx).Model(&model.RequestAuditRecord{}).
		Select("created_at, COALESCE(policy_event,''), COALESCE(method,''), COALESCE(audit_model,''),"+
			" COALESCE(called,false), COALESCE(cache_hit,false), COALESCE(verdict,''), COALESCE(reason,''),"+
			" COALESCE(rules_hit,''), COALESCE(input_tokens,0), COALESCE(output_tokens,0), COALESCE(cost,0),"+
			" COALESCE(cost_state,''), COALESCE(usage_state,''), dispatch_count, COALESCE(missing_usage_calls,0)").
		Where("created_at >= ? AND created_at < ?", today.AddDate(0, 0, 1-max(days, 7)), today.AddDate(0, 0, 1)).
		Rows()
	if err != nil {
		return report, err
	}
	defer rows.Close()
	cloud := auditExpenseIndex{}
	byDay := map[string]*RequestAuditCostDay{}
	order := make([]string, 0, 32)
	hits := map[string]*AuditRuleHit{}
	firstDay, week := today.AddDate(0, 0, 1-days), today.AddDate(0, 0, -6)
	for rows.Next() {
		var r auditExpenseRow
		if err := rows.Scan(&r.CreatedAt, &r.PolicyEvent, &r.Method, &r.AuditModel,
			&r.Called, &r.CacheHit, &r.Verdict, &r.Reason, &r.RulesHit, &r.InputTokens, &r.OutputTokens,
			&r.Cost, &r.CostState, &r.UsageState, &r.DispatchCount, &r.MissingUsageCalls); err != nil {
			return report, err
		}
		if !r.CreatedAt.Before(week) && r.RulesHit != "" {
			for _, id := range strings.Split(r.RulesHit, ",") {
				if id == "" {
					continue
				}
				hit := hits[id]
				if hit == nil {
					hit = &AuditRuleHit{RuleID: id}
					hits[id] = hit
				}
				hit.Hits++
				if r.Verdict == "block" {
					hit.Blocks++
				}
				if r.CreatedAt.After(hit.LastAt) {
					hit.LastAt = r.CreatedAt
				}
			}
		}
		if r.CreatedAt.Before(firstDay) {
			continue
		}
		date := r.CreatedAt.UTC().Format("2006-01-02")
		day, ok := byDay[date]
		if !ok {
			day = &RequestAuditCostDay{Date: date}
			byDay[date] = day
			order = append(order, date)
		}
		// config_incomplete 优先于方法分桶（Fusion 18:01）：这类行零调用零 tokens，单列。
		if r.Verdict == "unaudited" && r.Reason == requestaudit.ReasonConfigIncomplete {
			day.ConfigIncomplete++
		} else if r.PolicyEvent == "" {
			cloud.add(date, r)
			switch r.Method {
			case requestaudit.MethodOpenAI:
				if r.Called {
					day.OpenAICalls++
					day.InputTokens += r.InputTokens
				}
			case requestaudit.MethodLocal:
				day.LocalRuns++
			case requestaudit.MethodReplyLocal:
				day.ReplyGuardBlocks++
			case "", requestaudit.MethodDecisions:
				if r.Called {
					day.DecisionsCalls++
					day.InputTokens += r.InputTokens
					day.OutputTokens += r.OutputTokens
					day.Cost += r.Cost
					if r.CostState == "platform_unpriced" {
						day.UnpricedCalls++
					} else if r.CostState == "platform_estimated" {
						day.EstimatedCalls++
					}
				}
			}
		}
		if r.Verdict == "block" {
			day.Blocked++
			report.BlocksByStage.add(r.Method, r.PolicyEvent)
		}
		if r.Verdict == "observe" || r.Verdict == "warn" || (r.Verdict == "pass" && r.RulesHit != "") {
			day.Warned++
		}
	}
	if err := rows.Err(); err != nil {
		return report, err
	}
	report.Cloud = cloud.sorted()
	// 日期倒序（新→旧），与前端按天表一致。
	sort.Sort(sort.Reverse(sort.StringSlice(order)))
	out := make([]RequestAuditCostDay, 0, len(order))
	for _, date := range order {
		day := byDay[date]
		day.Calls = day.OpenAICalls + day.DecisionsCalls
		day.DecisionsCost = day.Cost // 现有 cost 仅含决策费用，保留给旧客户端。
		out = append(out, *day)
	}
	report.Rows = out
	report.RuleHits = make([]AuditRuleHit, 0, len(hits))
	for _, hit := range hits {
		report.RuleHits = append(report.RuleHits, *hit)
	}
	sort.Slice(report.RuleHits, func(i, j int) bool { return report.RuleHits[i].RuleID < report.RuleHits[j].RuleID })
	return report, nil
}
