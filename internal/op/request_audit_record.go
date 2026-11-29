package op

import (
	"context"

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
