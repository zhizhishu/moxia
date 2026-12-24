package op

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// statsRollupReadAttempts 是「复制待落库队列」与「折叠写入汇总表」赛跑时的最多重读次数。
const statsRollupReadAttempts = 3

// In SQLite the absence of legacy rows, the watermark, the aggregate, and pending
// ID deduplication must all describe the same snapshot. Never check severity in a
// different connection and then assume a concurrent legacy insert cannot exist.
func statsReadSnapshot(ctx context.Context, base *gorm.DB, scope statsScope, spec statsAggSpec, rng StatsRange) (statsSnapshot, []model.RelayLog, error) {
	// Admit before opening a transaction or copying pending entries. Queued callers
	// hold neither database connections nor references to relay request bodies.
	select {
	case statsBreakdownSem <- struct{}{}:
		defer func() { <-statsBreakdownSem }()
	case <-ctx.Done():
		return statsSnapshot{}, nil, ctx.Err()
	}
	for attempt := 1; ; attempt++ {
		result, pending, stable, err := statsReadSnapshotOnce(ctx, base, scope, spec, rng)
		if err != nil || stable {
			return result, pending, err
		}
		if attempt >= statsRollupReadAttempts {
			// 折叠一直在和这次读赛跑：宁可这次少算还没落库的几条，也不把一条请求算两次。
			return result, nil, nil
		}
	}
}

func statsReadSnapshotOnce(ctx context.Context, base *gorm.DB, scope statsScope, spec statsAggSpec, rng StatsRange) (statsSnapshot, []model.RelayLog, bool, error) {
	// 快照待落库队列之前先记下折叠序号：事务里再读一次，序号变了就说明这中间有
	// 折叠提交，复制到的候选可能已经进了汇总表，重读一次免得双计。
	seq := statsRollupSeq.Load()
	var candidates []model.RelayLog
	if scope.kind != "usage" {
		candidates = statsPendingCandidates(rng, spec.pendingAllow)
	}
	var result statsSnapshot
	var pending []model.RelayLog
	stable := false
	opts := &sql.TxOptions{}
	if base.Dialector.Name() != "sqlite" {
		opts.Isolation = sql.LevelRepeatableRead
	}
	err := base.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		key := statsCacheKey{statsScope: scope, db: base, start: rng.Start, end: rng.End, zone: rng.loc.String()}
		var err error
		key.epoch, err = relayLogStorageEpoch()
		cacheable := err == nil // during maintenance read normally, but do not publish/reuse
		if err = tx.Raw("SELECT COALESCE(MAX(id),0) FROM relay_logs").Scan(&key.maxID).Error; err != nil {
			return err
		}
		// 这条 MAX(id) 定下事务快照；此时序号与复制候选前相同且为偶数，才说明两者之间
		// 没有折叠提交（折叠在事务前后各 +1，奇数 = 正在写）。
		key.rollupSeq = statsRollupSeq.Load()
		stable = key.rollupSeq == seq && seq%2 == 0
		cacheable = cacheable && stable
		if pending, err = statsDedupePending(tx, candidates); err != nil {
			return err
		}
		load := func() (statsSnapshot, error) { return statsLoadSnapshot(tx, scope, spec, rng) }
		if cacheable {
			result, err = persistedStats.get(ctx, key, load)
		} else {
			result, err = load()
		}
		return err
	}, opts)
	return result, pending, stable || len(candidates) == 0, err
}

func statsQueryPlan(tx *gorm.DB, scope statsScope) (hint, failed string, err error) {
	failed = statsFailedSQL
	if tx.Dialector.Name() != "sqlite" {
		return
	}
	eligible := scope.kind != StatsByChannel && scope.kind != StatsByPlan
	hint = statsIndexHint(tx, eligible)
	if hint != " INDEXED BY "+statsUsageIndexName {
		return
	}
	var legacy bool
	// Standalone severity index makes this a point lookup even for an empty result.
	err = tx.Raw("SELECT EXISTS(SELECT 1 FROM relay_logs WHERE severity = ?)", model.RelayLogSeverityUnset).Scan(&legacy).Error
	if err != nil {
		return
	}
	if legacy {
		hint = statsIndexHint(tx, false) // the legacy predicate also needs error text
	} else {
		failed = fmt.Sprintf("severity = %d", model.RelayLogSeverityError)
	}
	return
}

func statsLoadSnapshot(tx *gorm.DB, scope statsScope, spec statsAggSpec, rng StatsRange) (statsSnapshot, error) {
	var out statsSnapshot
	hint, failed, err := statsQueryPlan(tx, scope)
	if err != nil {
		return out, err
	}
	report := scope.kind == "usage"
	query, args := statsAggQuery(spec, rng, hint, failed, report)
	if err := tx.Raw(query, args...).Scan(&out.rows).Error; err != nil {
		return out, err
	}
	ready := statsRollupReady(tx)
	if ready {
		// 已删日志的用量在这里：relay_logs 与 stats_usage_rollups 同一事务快照，
		// 一条请求只可能出现在一边，合并不会双计。
		if rollupQuery, rollupArgs := statsRollupAggQuery(spec, rng, report); rollupQuery != "" {
			var rolled []statsAggRow
			if err := tx.Raw(rollupQuery, rollupArgs...).Scan(&rolled).Error; err != nil {
				return out, err
			}
			out.rows = append(out.rows, rolled...)
		}
	}
	if report {
		oldest := "SELECT COALESCE(MIN(time),0) FROM relay_logs"
		var params []any
		if scope.role != model.UserRoleAdmin {
			// Prefer the time/user covering index over fetching potentially large
			// table rows for each log belonging to this account.
			if tx.Dialector.Name() == "sqlite" && tx.Migrator().HasIndex(&model.RelayLog{}, statsUsageIndexName) {
				oldest += " INDEXED BY " + statsUsageIndexName
			}
			oldest += " WHERE user_id = ?"
			params = append(params, scope.actor)
		}
		if err := tx.Raw(oldest, params...).Scan(&out.oldest).Error; err != nil {
			return out, err
		}
		if ready {
			rolledOldest := "SELECT COALESCE(MIN(bucket_hour),0) FROM stats_usage_rollups"
			if scope.role != model.UserRoleAdmin {
				rolledOldest += " WHERE user_id = ?"
			}
			var rolled int64
			if err := tx.Raw(rolledOldest, params...).Scan(&rolled).Error; err != nil {
				return out, err
			}
			out.oldest = statsEarliest(out.oldest, rolled)
		}
	}
	return out, nil
}

func statsAggregate(ctx context.Context, by string, spec statsAggSpec, rng StatsRange) (map[string]*statsAggGroup, error) {
	stored, pending, err := statsReadSnapshot(ctx, db.GetReadDB(), statsScope{kind: by, role: model.UserRoleAdmin}, spec, rng)
	if err != nil {
		return nil, err
	}

	groups := make(map[string]*statsAggGroup)
	get := func(k1, k2 string) *statsAggGroup {
		key := k1 + "\x00" + k2
		g := groups[key]
		if g == nil {
			g = &statsAggGroup{k1: k1, k2: k2}
			groups[key] = g
		}
		return g
	}

	for _, row := range stored.rows {
		g := get(row.K1, row.K2)
		if g.name == "" {
			g.name = row.Name
		}
		if g.owner == 0 {
			g.owner = int(row.Owner)
		}
		g.usage.Add(model.StatsUsage{
			RequestSuccess:  row.Requests - row.Failed,
			RequestFailed:   row.Failed,
			InputToken:      row.InputToken,
			OutputToken:     row.OutputToken,
			CacheHitToken:   row.CacheHitToken,
			CacheWriteToken: row.CacheWriteToken,
			CacheInputToken: row.CacheInputToken,
			TotalCost:       row.Cost,
			WaitTime:        row.WaitTime,
		})
	}

	for _, l := range pending {
		k1, k2, name, owner := spec.goKey(l)
		g := get(k1, k2)
		if g.name == "" {
			g.name = name
		}
		if g.owner == 0 {
			g.owner = owner
		}
		g.usage.Add(statsUsageOfLog(l))
	}
	return groups, nil
}

// Snapshot pending before opening the DB snapshot; a flush cannot make a row
// disappear between the aggregate and the deduplication read.
func statsPendingCandidates(rng StatsRange, allow func(model.RelayLog) bool) []model.RelayLog {
	relayLogCacheLock.Lock()
	candidates := make([]model.RelayLog, 0, relayLogCache.n)
	for _, l := range relayLogCache.rows {
		if l.Time < rng.Start || l.Time >= rng.End || !statsLogCounted(l) {
			continue
		}
		if allow != nil && !allow(l) {
			continue
		}
		candidates = append(candidates, l)
	}
	relayLogCacheLock.Unlock()
	return candidates
}

func statsDedupePending(tx *gorm.DB, candidates []model.RelayLog) ([]model.RelayLog, error) {
	if len(candidates) == 0 {
		return nil, nil
	}

	inDB := make(map[int64]struct{}, len(candidates))
	for start := 0; start < len(candidates); start += statsPendingIDChunk {
		end := start + statsPendingIDChunk
		if end > len(candidates) {
			end = len(candidates)
		}
		ids := make([]int64, 0, end-start)
		for _, l := range candidates[start:end] {
			ids = append(ids, l.ID)
		}
		var found []int64
		if err := tx.Model(&model.RelayLog{}).Where("id IN ?", ids).Pluck("id", &found).Error; err != nil {
			return nil, err
		}
		for _, id := range found {
			inDB[id] = struct{}{}
		}
	}
	out := candidates[:0]
	for _, l := range candidates {
		if _, ok := inDB[l.ID]; !ok {
			out = append(out, l)
		}
	}
	return out, nil
}
