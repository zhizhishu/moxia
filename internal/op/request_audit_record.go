package op

import (
	"context"
	"strconv"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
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
	APIKeyID int
	Page     int
	PageSize int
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
		if f.APIKeyID > 0 {
			q = q.Where("api_key_id = ?", f.APIKeyID)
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
	return records, total, nil
}

// RequestAuditCostDay 是按天聚合的一行审查成本（fix/audit-legacy-config 新增）。
// decisions/openai/local 三种审查方法分列调用数；配置不完整未审单列 config_incomplete——
// 它是「没审」而不是「审了」，混进任何调用数都会误导（用户 11-29 裁定）。
type RequestAuditCostDay struct {
	Date             string `json:"date"`
	DecisionsCalls   int    `json:"decisions_calls"`
	OpenAICalls      int    `json:"openai_calls"`
	LocalRuns        int    `json:"local_runs"`
	ConfigIncomplete int    `json:"config_incomplete"`
	Blocked          int    `json:"blocked"`
	Warned           int    `json:"warned"`
	Calls            int    `json:"calls"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	Cost             float64 `json:"cost"`
}

// RequestAuditCostDaily 按天聚合最近 days 天的审查记录。日期用记录的 UTC 日期，
// 与 created_at 的存储口径一致（记录查询侧同样按 UTC 展示）。
func RequestAuditCostDaily(ctx context.Context, days int) ([]RequestAuditCostDay, error) {
	if days < 1 {
		days = 7
	}
	if days > 90 {
		days = 90
	}
	type row struct {
		Date             string
		DecisionsCalls   int
		ConfigIncomplete int
		Blocked          int
		Warned           int
		Calls            int
		InputTokens      int64
	}
	var rows []row
	err := db.GetDB().WithContext(ctx).Model(&model.RequestAuditRecord{}).
		Select(`date(created_at) AS date,
			SUM(CASE WHEN called THEN 1 ELSE 0 END) AS decisions_calls,
			SUM(CASE WHEN reason = 'config_incomplete' THEN 1 ELSE 0 END) AS config_incomplete,
			SUM(CASE WHEN verdict = 'block' THEN 1 ELSE 0 END) AS blocked,
			SUM(CASE WHEN verdict = 'warn' THEN 1 ELSE 0 END) AS warned,
			SUM(CASE WHEN called THEN 1 ELSE 0 END) AS calls,
			COALESCE(SUM(input_tokens), 0) AS input_tokens`).
		Where("created_at >= datetime('now', ?)", "-"+itoa(days)+" days").
		Group("date(created_at)").
		Order("date(created_at) DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]RequestAuditCostDay, 0, len(rows))
	for _, r := range rows {
		out = append(out, RequestAuditCostDay{
			Date:             r.Date,
			DecisionsCalls:   r.DecisionsCalls,
			ConfigIncomplete: r.ConfigIncomplete,
			Blocked:          r.Blocked,
			Warned:           r.Warned,
			Calls:            r.Calls,
			InputTokens:      r.InputTokens,
		})
	}
	return out, nil
}

func itoa(v int) string {
	return strconv.Itoa(v)
}
