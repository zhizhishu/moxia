package op

import (
	"context"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 拦截记录的分层保留（next-1129b 第 4 件，方案 A，用户 11-29 拍板）。
//
// 一句话口径：原文（sample_text）只留 30 天，过了把原文清空、行和元数据（结论/命中规则/
// 分数/tokens/时间）继续留着；整行留 180 天，到点连元数据一起删。所以「三个月前被拦了
// 几次、哪条规则」查得到，「三个月前被拦的那段话」查不到。
//
// 保留时长由调用方按当前 request_audit 设置算好传进来（缺省 30/180 天见
// relay/requestaudit.Config.SampleTextRetentionDays / RecordRowRetentionDays），
// 本文件不猜默认值。两张 WHERE 都吃 created_at 的索引（model.RequestAuditRecord 建表即有），
// 不需要迁移。两个函数都幂等：记录写库后不再变，重复跑不会多清一行。

// requestAuditMaxRetention 是保留期的可表示上限（time.Duration 最大正值，约 292 年）。
//
// 为什么要有这一层：天数 × 24h 的换算在调用方做（报告低-1），填得很离谱时乘出来是负数/错误值
// ——负数会被当成「不动」而静默停清，正是最坏的那种失败（看起来一切正常，数据却一直不清）。
// 天数本身现在已在 relay/requestaudit 卡到可表示范围，这里再兜一次：超过上限就按上限算，
// cutoff 永远不会算到溢出（负数/非正时长仍按「不动」处理，与原来一致）。
const requestAuditMaxRetention = time.Duration(1<<63 - 1)

// requestAuditRetentionCutoff 把保留期换成 cutoff。ok=false 表示保留期不可用（<=0），
// 调用方应当一行都不动。
func requestAuditRetentionCutoff(now time.Time, retention time.Duration) (time.Time, bool) {
	if retention <= 0 {
		return time.Time{}, false
	}
	if retention > requestAuditMaxRetention {
		retention = requestAuditMaxRetention
	}
	return now.Add(-retention), true
}

// RequestAuditRecordTextPurge 清原文留行：created_at 早于 cutoff 的行把 sample_text 置空。
//
// 只打还留着原文的行（sample_text 非空），所以第一次清过的行第二次不会再算一次——
// 幂等，且放行/未审查那些本来就没存原文的行不会被这条 UPDATE 碰到。
func RequestAuditRecordTextPurge(ctx context.Context, now time.Time, textRetention time.Duration) (int64, error) {
	// 保留时长 <= 0 会把刚写进去的原文也一起清掉（cutoff 落到当下），宁可一行都不动。
	// 天数大到把 duration 乘爆也是落到这里（乘出来是负数），同样按不动处理。
	cutoff, ok := requestAuditRetentionCutoff(now, textRetention)
	if !ok {
		return 0, nil
	}
	return maintenancePurgeBatch(ctx, 200, func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&model.RequestAuditRecord{}).Where("created_at < ? AND sample_text <> ''", cutoff)
	}, func(q *gorm.DB) *gorm.DB { return q.Update("sample_text", "") })
}

// RequestAuditRecordPurge 删行：created_at 早于 cutoff 的整行删除（元数据也不留了）。
func RequestAuditRecordPurge(ctx context.Context, now time.Time, rowRetention time.Duration) (int64, error) {
	cutoff, ok := requestAuditRetentionCutoff(now, rowRetention)
	if !ok {
		return 0, nil
	}
	return maintenancePurgeBatch(ctx, 200, func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&model.RequestAuditRecord{}).Where("created_at < ?", cutoff)
	}, func(q *gorm.DB) *gorm.DB { return q.Delete(&model.RequestAuditRecord{}) }, func(tx *gorm.DB, ids []int64) error {
		// Clean only confirmed deletions, in the same transaction. No foreign
		// key is assumed, and a candidate may have become ineligible.
		remaining := tx.Model(&model.RequestAuditRecord{}).Select("id").Where("id IN ?", ids)
		return tx.Where("record_id IN ? AND record_id NOT IN (?)", ids, remaining).Delete(&model.AuditReview{}).Error
	})
}

// One bounded transaction per tick. Reapply the eligibility predicate on write;
// a changed row must not be purged merely because it appeared in the candidate set.
func maintenancePurgeBatch(ctx context.Context, limit int, scope func(*gorm.DB) *gorm.DB, apply func(*gorm.DB) *gorm.DB, after ...func(*gorm.DB, []int64) error) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	var affected int64
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		affected = 0
		var ids []int64
		if err := scope(tx).Order("id").Limit(min(limit, 200)).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
			return err
		}
		res := apply(scope(tx).Where("id IN ?", ids))
		affected = res.RowsAffected
		if res.Error != nil {
			return res.Error
		}
		for _, fn := range after {
			if err := fn(tx, ids); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return affected, nil
}
