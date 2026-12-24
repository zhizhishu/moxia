package op

import (
	"context"
	"sort"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func RelayLogCount(ctx context.Context, startTime, endTime *int, scope *model.RelayLogScope) (int64, error) {
	enabled, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
	if err != nil {
		return 0, err
	}

	hasTimeFilter := startTime != nil && endTime != nil

	if enabled {
		query := db.GetDB().WithContext(ctx).Model(&model.RelayLog{})
		if hasTimeFilter {
			query = query.Where("time >= ? AND time <= ?", *startTime, *endTime)
		}
		query = relayLogApplyScope(query, scope)

		var total int64
		if err := query.Count(&total).Error; err != nil {
			return 0, err
		}
		return total, nil
	}

	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()

	var total int64
	for _, log := range relayLogCache.rows {
		if !relayLogMatchScope(log, scope) {
			continue
		}
		if hasTimeFilter && (log.Time < int64(*startTime) || log.Time > int64(*endTime)) {
			continue
		}
		total++
	}

	return total, nil
}

// RelayLogSeverityCounts returns the total plus per-severity counts for the given
// filters, so the client can render accurate global badges (成功 / Warn / Error)
// independent of the current page.
//
// DB 路径一条查询算齐三桶，谓词与列表过滤共用 relayLogSeverityBucketSQL：
//   - 行都已回填：只碰 severity。SQLite 会选 idx_relay_logs_time_severity 做覆盖
//     扫描，不读正文溢出页；
//   - 还有 severity=0：已回填的行用列，没回填的行用旧的 TRIM 条件，回填中途
//     数字与改列之前一致；
//
// 内存路径仍按 relayLogSeverityValue 归桶。
//
// 每条日志恰好归入一个桶，因此 total 恒等于 success+warn+error（两条路径都成立）。
func RelayLogSeverityCounts(ctx context.Context, startTime, endTime *int, scope *model.RelayLogScope) (model.RelayLogSeverityCounts, error) {
	enabled, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
	if err != nil {
		return model.RelayLogSeverityCounts{}, err
	}

	hasTimeFilter := startTime != nil && endTime != nil

	if enabled {
		query := db.GetDB().WithContext(ctx).Model(&model.RelayLog{})
		// 一次探测同时喂给 WHERE（scope 带了 severity 时）和 SUM(CASE)。
		// 不能让 ApplyScope 再探一次：回填刚好跑完时两边会一个走列、一个走 TRIM。
		// scope 没带 severity 也要探——SELECT 的三桶表达式用得着，列表路径则不用。
		mode := relayLogSeveritySQLModeOf(query)
		if hasTimeFilter {
			query = query.Where("time >= ? AND time <= ?", *startTime, *endTime)
		}
		query = relayLogApplyScopeMode(query, scope, mode)

		// 三桶与列表的 severity 过滤共用同一个谓词，不会各写一套。
		// 不写 INDEXED BY：fast 路径只引用 time/severity 时，SQLite 自己会选
		// idx_relay_logs_time_severity 做覆盖扫描（见 EXPLAIN 测试）。钉死这条
		// 索引会让「搜索 id IN (...)」的计数也被迫按时间扫一遍。
		// fast / hybrid 下每个 CASE 的 WHEN 互斥且并集为全集，SUM 即 total。
		sel, args := relayLogSeverityCountSelectForScope(mode, scope)
		var row struct {
			Total        int64
			SuccessError int64
			Warn         int64
			SuccessOK    int64
		}
		err := query.Select(sel, args...).Scan(&row).Error
		if err != nil {
			return model.RelayLogSeverityCounts{}, err
		}
		return model.RelayLogSeverityCounts{
			Total:   row.Total,
			Success: row.SuccessOK,
			Warn:    row.Warn,
			Error:   row.SuccessError,
		}, nil
	}

	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()

	counts := model.RelayLogSeverityCounts{}
	userProjection := scope != nil && scope.UserProjection
	for _, relayLog := range relayLogCache.rows {
		if !relayLogMatchScope(relayLog, scope) {
			continue
		}
		if hasTimeFilter && (relayLog.Time < int64(*startTime) || relayLog.Time > int64(*endTime)) {
			continue
		}
		counts.Total++
		// 普通用户的公开口径没有 warn（见 model.ClassifyRelayLogPublicSeverity）：
		// 重试后成功算 success，否则“筛到 warn”就成了重试次数的侧信道。
		bucket := relayLogSeverityValue(relayLog)
		if userProjection {
			bucket = relayLogPublicSeverityValue(relayLog)
		}
		switch bucket {
		case "success":
			counts.Success++
		case "warn":
			counts.Warn++
		default:
			counts.Error++
		}
	}
	return counts, nil
}

func relayLogDedupe(logs []model.RelayLog) []model.RelayLog {
	if len(logs) < 2 {
		return logs
	}
	seen := make(map[int64]bool, len(logs))
	result := logs[:0]
	for _, relayLog := range logs {
		if relayLog.ID != 0 {
			if seen[relayLog.ID] {
				continue
			}
			seen[relayLog.ID] = true
		}
		result = append(result, relayLog)
	}
	return result
}

func RelayLogListSince(ctx context.Context, sinceID int64, limit int, scope *model.RelayLogScope) ([]model.RelayLog, error) {
	return RelayLogListSinceRange(ctx, sinceID, limit, scope, nil, nil)
}

func RelayLogListSinceRange(ctx context.Context, sinceID int64, limit int, scope *model.RelayLogScope, startTime, endTime *int) ([]model.RelayLog, error) {
	if sinceID <= 0 {
		return nil, nil
	}
	if limit < 1 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	hasTimeFilter := startTime != nil && endTime != nil
	matchTime := func(relayLog model.RelayLog) bool {
		if !hasTimeFilter {
			return true
		}
		return relayLog.Time >= int64(*startTime) && relayLog.Time <= int64(*endTime)
	}

	result := make([]model.RelayLog, 0, limit)
	relayLogCacheLock.Lock()
	for _, relayLog := range relayLogCache.rows {
		if relayLog.ID <= sinceID || !relayLogMatchScope(relayLog, scope) || !matchTime(relayLog) {
			continue
		}
		result = append(result, relayLog)
	}
	relayLogCacheLock.Unlock()

	enabled, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
	if err != nil {
		return nil, err
	}
	if enabled {
		query := db.GetDB().WithContext(ctx).Where("id > ?", sinceID)
		if hasTimeFilter {
			query = query.Where("time >= ? AND time <= ?", *startTime, *endTime)
		}
		query = relayLogApplyScope(query, scope)

		var dbLogs []model.RelayLog
		if err := query.Order("id ASC").Limit(limit+len(result)).Omit("request_content", "response_content", "model_audit_report", "debug_info").Find(&dbLogs).Error; err != nil {
			return nil, err
		}
		result = append(result, dbLogs...)
	}

	result = relayLogDedupe(result)
	sort.SliceStable(result, func(i, j int) bool {
		return result[i].ID < result[j].ID
	})
	if len(result) > limit {
		result = result[:limit]
	}
	for i := range result {
		result[i] = RelayLogOmitContent(result[i])
	}
	if scope != nil && scope.Redact {
		for i := range result {
			result[i] = RelayLogRedact(result[i])
		}
	}
	return result, nil
}
