package op

import (
	"context"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// RelayLogList 查询日志列表，支持可选的时间范围过滤
// startTime 和 endTime 为 nil 时表示不限制时间范围
func RelayLogList(ctx context.Context, startTime, endTime *int, page, pageSize int, scope *model.RelayLogScope) ([]model.RelayLog, error) {
	// 导出「完整正文」时才取那两列；列表页照旧 omitting，避免把几十 KB/行的正文
	// 拉进内存又立刻清掉。见 model.RelayLogScope.IncludeContent 的说明。
	keepContent := scope != nil && scope.IncludeContent && !scope.Redact && !scope.UserProjection
	contentOmit := []string{"request_content", "response_content", "upstream_request_body", "model_audit_report", "debug_info"}
	if keepContent {
		// Explicit admin NDJSON exports must match cache-hit rows after flush.
		contentOmit = []string{"model_audit_report"}
	}
	enabled, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
	if err != nil {
		return nil, err
	}
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	hasTimeFilter := startTime != nil && endTime != nil

	// 获取缓存中符合条件的日志
	relayLogCacheLock.Lock()
	var cachedLogs []model.RelayLog
	for _, log := range relayLogCache.rows {
		if !relayLogMatchScope(log, scope) {
			continue
		}
		if hasTimeFilter {
			if log.Time >= int64(*startTime) && log.Time <= int64(*endTime) {
				cachedLogs = append(cachedLogs, log)
			}
		} else {
			cachedLogs = append(cachedLogs, log)
		}
	}
	relayLogCacheLock.Unlock()

	// 反转缓存日志顺序（原本新的在末尾，反转后新的在前面，方便分页）
	for i, j := 0, len(cachedLogs)-1; i < j; i, j = i+1, j-1 {
		cachedLogs[i], cachedLogs[j] = cachedLogs[j], cachedLogs[i]
	}

	offset := (page - 1) * pageSize

	result := make([]model.RelayLog, 0, len(cachedLogs)+pageSize)
	result = append(result, cachedLogs...)

	// windowed: 大 limit 分支已经直接算出了这一页(见 relayLogFetchWindow), 下面不再合并/排序/切片。
	windowed := false

	// 如果启用了日志保存，读取足够覆盖当前页的 DB 日志，再与内存缓存合并去重后统一分页。
	// 不能先按 cacheCount 偏移 DB；刷新/flush 后 cacheCount 会变，页面上的旧日志就会“消失”。
	if enabled {
		dbLimit := offset + pageSize + len(cachedLogs)
		if dbLimit < pageSize {
			dbLimit = pageSize
		}
		if dbLimit > 0 {
			search := ""
			if scope != nil {
				search = strings.TrimSpace(scope.Search)
			}
			// Resolve global metadata before reserving a read connection for the page.
			ready, complete, cursor := relayLogPageSearchState(ctx, search)
			if !keepContent && dbLimit <= relayLogTwoPhaseMaxIDs {
				// Two-phase read for interactive pages: first pluck ONLY the ids that match the
				// filter (ORDER+LIMIT), then fetch the full rows for just those ids. A
				// severity-filtered list used to WHERE on TRIM(error)/total_attempts, which sits
				// after the big TEXT bodies, so the walk pulled overflow pages for every row it
				// skipped — the ~64s severity=success page. The persisted severity column (and
				// idx_relay_logs_severity) lets that filter stay on the index; plucking id only
				// still skips body reads for whatever the planner does have to visit. The
				// full-row fetch touches just the matching rows. Order is reapplied by the
				// caller's stable sort below, so the id-IN fetch need not preserve it. Guarded
				// by relayLogTwoPhaseMaxIDs so the IN(...) list never approaches SQLite's
				// bound-parameter cap.
				// Phase 1 (pluck ids) + phase 2 (fetch rows) run in ONE read transaction so they
				// see a single consistent snapshot; without it a concurrent delete between them
				// could underfill the page (and make an export loop mistake the short page for EOF).
				txErr := db.GetReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
					idQuery := tx.Model(&model.RelayLog{})
					if hasTimeFilter {
						idQuery = idQuery.Where("time >= ? AND time <= ?", *startTime, *endTime)
					}
					idQuery = relayLogApplyScopeBase(idQuery, scope)
					// 搜索时: 先让投影表按关键词取一批 id, 再回主表按 id 取行。
					//
					// 三条实测事实决定了这个写法(2 万行, 命中 1/10):
					//   主表 LIKE + LIMIT 20            命中 1.5ms / 无命中 261ms
					//   窄表 LIKE + LIMIT 20            命中 1.4ms / 无命中  98ms
					//   主表 id IN (窄表子查询) + LIMIT   85ms(两种场景都慢)
					//
					// 结论: 慢的不是"主表"而是"扫多少行"。带 LIMIT 的 LIKE 命中就停,
					// 所以命中场景两者一样快; 真正省的是**搜不到时**少扫 2.7 倍。
					// 而 id IN (子查询) 会被 SQLite 对每个候选行重跑子查询, 必须避开。
					//
					// 因此: 把 LIKE 放进带 ORDER+LIMIT 的投影表查询(能早停),
					// 再把它给出的 id 作为普通 IN 列表交给主表。
					var ids []int64
					// 按 id 排序而不是 time: id 由 snowflake.GenerateID 发号, 本身就是严格单调
					// 递增的毫秒时间戳, 而 time 只有秒级精度。同一秒内 time 相等会让排序退化,
					// 快速失败的请求(几百毫秒就结束)拿到连续大 id 后会整批压在慢成功请求上方。
					if ready {
						newIDQuery := func() *gorm.DB {
							q := tx.Model(&model.RelayLog{})
							if hasTimeFilter {
								q = q.Where("time >= ? AND time <= ?", *startTime, *endTime)
							}
							return relayLogApplyScopeBase(q, scope)
						}
						found, err := relayLogSearchTopIDs(tx, newIDQuery, search, dbLimit, relayLogUserProjection(scope), complete, cursor)
						if err != nil {
							return err
						}
						ids = found
					} else {
						// 没有搜索词, 或投影表不可用(迁移未完成/被删): 搜索条件在
						// 这两种情况下都必须仍然生效 —— 早先这里漏了 else 里的搜索,
						// 导致"投影表一缺, 搜索就被静默忽略、返回全部日志"。
						if search != "" {
							idQuery = relayLogApplySearchOnMainTable(idQuery, search, relayLogUserProjection(scope))
						}
						if err := idQuery.Order("id DESC").Limit(dbLimit).Pluck("id", &ids).Error; err != nil {
							return err
						}
					}
					if len(ids) > 0 {
						var dbLogs []model.RelayLog
						if err := tx.Where("id IN ?", ids).Omit(contentOmit...).Find(&dbLogs).Error; err != nil {
							return err
						}
						result = append(result, dbLogs...)
					}
					return nil
				})
				if txErr != nil {
					return nil, txErr
				}
			} else {
				// 大 limit（导出 / 深翻页）不能用 id IN(...) 两段式：id 列表会超过
				// SQLite 的参数上限，所以走单查询。
				//
				// 🔴 但**搜索条件必须照样生效**。这里曾经直接 `query.Order(...).Find()`，
				// 而 relayLogApplyScopeBase 只管时间和用户范围、不管搜索词 —— 于是
				// "搜索结果页点导出"导出的是**全库日志**：用户以为拿到的是自己筛出来的
				// 那几十条，实际拿到全部记录（含别人的、含他没筛的时间段）。这既是数据
				// 泄露，也让导出功能本身失去意义。
				//
				// 判据与交互页保持同一套：能用投影窄表就先算命中 id，再拿 id 集合过滤主表；
				// 投影表不可用（迁移未完成/被删）时退回主表 LIKE。
				//
				// 这里不能像以前那样先把投影表的全部命中 id Pluck 出来再 `id IN (列表)`:
				// 宽泛的搜索词(比如 "gpt")在大库上命中几十万行, 列表一长就超过 SQLite
				// 的绑定参数上限(32766), 导出直接报 "too many SQL variables"。
				// 与计数共用 relayLogApplySearch: 投影表走子查询, 回填未完成时游标之后
				// 那段补主表 LIKE, 投影表不可用时整段主表 LIKE。
				build := func(base *gorm.DB) *gorm.DB {
					q := base.Model(&model.RelayLog{})
					if hasTimeFilter {
						q = q.Where("time >= ? AND time <= ?", *startTime, *endTime)
					}
					q = relayLogApplyScopeBase(q, scope)
					if search != "" {
						q = relayLogApplyKnownSearch(q, search, relayLogUserProjection(scope), ready, complete, cursor)
					}
					return q
				}
				windowRows, err := relayLogFetchWindow(ctx, build, result, dbLimit, offset, pageSize, contentOmit)
				if err != nil {
					return nil, err
				}
				result = windowRows
				windowed = true
			}
		}
	}

	if !windowed {
		result = relayLogDedupe(result)
		sort.SliceStable(result, relayLogPageLess(result))
		if offset >= len(result) {
			result = nil
		} else {
			end := offset + pageSize
			if end > len(result) {
				end = len(result)
			}
			result = result[offset:end]
		}
	}
	if !keepContent {
		for i := range result {
			result[i] = RelayLogOmitContent(result[i])
		}
	}
	if scope != nil && scope.Redact {
		for i := range result {
			result[i] = RelayLogRedact(result[i])
		}
	} else if keepContent {
		if err := RelayLogHydrateBodies(ctx, result); err != nil {
			return nil, err
		}
	}

	return result, nil
}

// relayLogPageLess 是列表的最终排序: time 降序, 同秒内 id 降序。
func relayLogPageLess(logs []model.RelayLog) func(i, j int) bool {
	return func(i, j int) bool {
		if logs[i].Time != logs[j].Time {
			return logs[i].Time > logs[j].Time
		}
		return logs[i].ID > logs[j].ID
	}
}

// relayLogFetchWindow 是大 limit(深翻页 / 导出)分支: 结果与"把前 dbLimit 行整行读出来、
// 和缓存合并去重、排序、切出 [offset, offset+pageSize)"逐行一致, 但只为**这一页**读整行。
//
// 以前这里把前 dbLimit 行的全部列(除正文外还有 attempts / passive_* 等 JSON)读进内存再切片:
// 16 万行的库上翻到第 8000 页(每页 20)要 3.9s、分配 1.3GB, 而页面只要其中 20 行。
// 现在先只取 (id, time) 这两列定位窗口, 再按 id 取这一页的整行。排序键、去重规则
// (缓存在前、缓存副本优先、id 为 0 不去重)和稳定排序的初始顺序都与原来相同。
//
// 两步在同一个读事务里: 中间若有并发删除, 页面不会少行(导出循环会把短页当成结尾)。
func relayLogFetchWindow(ctx context.Context, build func(*gorm.DB) *gorm.DB, cached []model.RelayLog, dbLimit, offset, pageSize int, omit []string) ([]model.RelayLog, error) {
	type pageKey struct {
		ID   int64
		Time int64
	}
	type entry struct {
		id, time int64
		cacheIdx int // >= 0: 来自缓存; -1: 来自数据库
	}
	var out []model.RelayLog
	err := db.GetReadDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var keys []pageKey
		if err := build(tx).Select("id, time").Order("id DESC").Limit(dbLimit).Scan(&keys).Error; err != nil {
			return err
		}
		entries := make([]entry, 0, len(cached)+len(keys))
		seen := make(map[int64]bool, len(cached)+len(keys))
		keep := func(id int64) bool {
			if id == 0 {
				return true
			}
			if seen[id] {
				return false
			}
			seen[id] = true
			return true
		}
		for i := range cached {
			if keep(cached[i].ID) {
				entries = append(entries, entry{id: cached[i].ID, time: cached[i].Time, cacheIdx: i})
			}
		}
		for _, k := range keys {
			if keep(k.ID) {
				entries = append(entries, entry{id: k.ID, time: k.Time, cacheIdx: -1})
			}
		}
		sort.SliceStable(entries, func(i, j int) bool {
			if entries[i].time != entries[j].time {
				return entries[i].time > entries[j].time
			}
			return entries[i].id > entries[j].id
		})
		if offset >= len(entries) {
			return nil
		}
		end := offset + pageSize
		if end > len(entries) {
			end = len(entries)
		}
		window := entries[offset:end]

		ids := make([]int64, 0, len(window))
		for _, e := range window {
			if e.cacheIdx < 0 {
				ids = append(ids, e.id)
			}
		}
		rows := make(map[int64]model.RelayLog, len(ids))
		for start := 0; start < len(ids); start += relayLogTwoPhaseMaxIDs {
			stop := start + relayLogTwoPhaseMaxIDs
			if stop > len(ids) {
				stop = len(ids)
			}
			var chunk []model.RelayLog
			if err := tx.Where("id IN ?", ids[start:stop]).Omit(omit...).Find(&chunk).Error; err != nil {
				return err
			}
			for _, l := range chunk {
				rows[l.ID] = l
			}
		}
		out = make([]model.RelayLog, 0, len(window))
		for _, e := range window {
			if e.cacheIdx >= 0 {
				out = append(out, cached[e.cacheIdx])
				continue
			}
			if l, ok := rows[e.id]; ok {
				out = append(out, l)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
