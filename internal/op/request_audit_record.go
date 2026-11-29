package op

import (
	"context"
	"time"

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

// RequestAuditCostDay 按天的审查调用聚合（next-1130 第 3 笔）。
// OpenAI 行费用精确 0（moderations 不计费），Cost 恒 0——decisions 的真实
// 费用估算未实现（页面占位口径不变），这里只数调用数，绝不拿空数据冒充零成本。
type RequestAuditCostDay struct {
	Date           string `json:"date"`
	OpenAICalls    int64  `json:"openai_calls"`
	DecisionsCalls int64  `json:"decisions_calls"`
	LocalRuns      int64  `json:"local_runs"`
	Blocked        int64  `json:"blocked"`
	Cost           int64  `json:"cost"` // 恒 0：OpenAI 精确 0、decisions 费用估算未实现（占位）
}

// RequestAuditCostByDay 返回最近 days 天按天的调用聚合。method 空串的旧行
// 按 decisions 计（「旧行仍是 decisions」）。只读聚合，不改写原值。
func RequestAuditCostByDay(ctx context.Context, days int) ([]RequestAuditCostDay, error) {
	if days < 1 {
		days = 7
	}
	if days > 90 {
		days = 90
	}
	type row struct {
		Date           string
		Method         string
		Calls          int64
		CalledCount    int64
		BlockedCount   int64
	}
	// 按 date(created_at) + method 分组；called 只算实际派发，block 不受未覆盖原因影响。
	var rows []struct {
		Date   string `gorm:"column:day"`
		Method string `gorm:"column:method"`
		Total  int64  `gorm:"column:total"`
		Called int64  `gorm:"column:called"`
		Blocks int64  `gorm:"column:blocks"`
	}
	since := time.Now().AddDate(0, 0, -days)
	err := db.GetDB().WithContext(ctx).Model(&model.RequestAuditRecord{}).
		Select("date(created_at) as day, method, count(*) as total, sum(case when called then 1 else 0 end) as called, sum(case when verdict = 'block' then 1 else 0 end) as blocks").
		Where("created_at >= ?", since).
		Group("date(created_at), method").
		Order("day DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	byDay := map[string]*RequestAuditCostDay{}
	order := make([]string, 0, len(rows))
	for _, r := range rows {
		day, ok := byDay[r.Date]
		if !ok {
			day = &RequestAuditCostDay{Date: r.Date}
			byDay[r.Date] = day
			order = append(order, r.Date)
		}
		method := r.Method
		if method == "" {
			method = "decisions" // 旧行仍是 decisions
		}
		switch method {
		case "openai":
			day.OpenAICalls += r.Called
		case "local":
			day.LocalRuns += r.Total
		default:
			day.DecisionsCalls += r.Called
		}
		day.Blocked += r.Blocks
	}
	out := make([]RequestAuditCostDay, 0, len(order))
	for _, date := range order {
		out = append(out, *byDay[date])
	}
	return out, nil
}
