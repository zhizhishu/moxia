package op

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"gorm.io/gorm"
)

// relayLogSearchIndexTable 是搜索投影表名(见 model.RelayLogSearchIndex)。
const relayLogSearchIndexTable = "relay_log_search"

// relayLogApplySearch 把搜索词落到 SQL 上。
//
// 为什么不直接用子查询(id IN (SELECT id FROM relay_log_search ...)): 实测那样会把
// "命中就早停"的优势弄丢。
//
//	写法                          命中 10%%    无结果
//	主表 LIKE + LIMIT 20          1.1ms        616ms
//	子查询 id IN (窄表)            206ms        227ms
//	仅查窄表 + LIMIT 20            0.4ms        206ms
//
// 原因: 加 LIMIT 的查询找到够一页就停, 命中率高时只扫几百行; 而子查询必须先把
// 所有匹配 id 算出来(可能上万条)才能给外层用, 于是每次都走满全表。
//
// 所以这里选了"只查窄表"这条路: 扫描便宜(不碰 request_content/response_content),
// 又能带着 LIMIT 早停。唯一的代价是搜索命中的行不保证都在窄表里(迁移没跑完、
// 或历史缺行), 因此调用方在"窄表给不满一页"时会再用主表 LIKE 补一次。
// 最多两次查询, 且第二次只在真的缺行时发生。
const relayLogSearchLikeCond = "LOWER(user_name) LIKE ? ESCAPE '\\' OR LOWER(request_api_key_name) LIKE ? ESCAPE '\\' OR LOWER(request_model_name) LIKE ? ESCAPE '\\' OR LOWER(actual_model_name) LIKE ? ESCAPE '\\' OR LOWER(upstream_response_model) LIKE ? ESCAPE '\\' OR LOWER(channel_name) LIKE ? ESCAPE '\\' OR LOWER(request_endpoint) LIKE ? ESCAPE '\\' OR LOWER(request_path) LIKE ? ESCAPE '\\' OR LOWER(session_key) LIKE ? ESCAPE '\\' OR LOWER(error) LIKE ? ESCAPE '\\' OR LOWER(error_code) LIKE ? ESCAPE '\\' OR LOWER(request_user_agent) LIKE ? ESCAPE '\\'"

// relayLogSearchCond 返回 12 列 LIKE(数字时再加 id / channel_id 精确匹配)的条件与参数。
// 投影表与主表列名相同, 两边共用这一份, 保证两条路径的匹配规则逐字一致。
func relayLogSearchCond(trimmed string, userProjection bool) (string, []any) {
	if userProjection {
		return relayLogUserSearchCond(trimmed)
	}
	pattern := "%" + escapeLogEndpointLike(strings.ToLower(trimmed)) + "%"
	args := make([]any, 0, 14)
	cond := relayLogSearchLikeCond
	if num, err := strconv.ParseInt(trimmed, 10, 64); err == nil && num > 0 {
		// 数字既可能是日志 id 也可能是渠道号, 两者在投影表里都有列。
		cond = "id = ? OR channel_id = ? OR (" + relayLogSearchLikeCond + ")"
		args = append(args, num, int(num))
	}
	for i := 0; i < 12; i++ {
		args = append(args, pattern)
	}
	return cond, args
}

// relayLogSearchIndexQuery 返回"在投影表里按关键词匹配"的查询, 由调用方决定
// 取多少条、怎么排序。
func relayLogSearchIndexQuery(base *gorm.DB, search string, userProjection bool) *gorm.DB {
	cond, args := relayLogSearchCond(strings.TrimSpace(search), userProjection)
	return base.Session(&gorm.Session{NewDB: true}).Table(relayLogSearchIndexTable).Where(cond, args...)
}

func relayLogSearchReady(ctx context.Context) bool {
	return db.GetReadDB().WithContext(ctx).Migrator().HasTable(relayLogSearchIndexTable)
}

func relayLogPageSearchState(ctx context.Context, search string) (bool, bool, int64) {
	if search == "" || !relayLogSearchReady(ctx) {
		return false, false, 0
	}
	complete, cursor := relayLogSearchIndexState(ctx)
	return true, complete, cursor
}

// relayLogApplySearchOnMainTable 是退路(投影表不可用): 与历史行为逐字一致。
func relayLogApplySearchOnMainTable(query *gorm.DB, trimmed string, userProjection bool) *gorm.DB {
	cond, args := relayLogSearchCond(trimmed, userProjection)
	return query.Where(cond, args...)
}

// relayLogSearchMaxIndexRounds 是列表搜索在投影表上最多翻几轮候选。
//
// 投影表没有 user_id / time / severity 等列, 候选 id 要回主表按范围再过滤一次。
// 范围很窄时(普通用户只看自己的日志、选了时间段), 最新那一批命中可能全被过滤掉。
// 翻到这么多轮还凑不满一页, 剩下的直接交给主表 LIKE(带范围、带 LIMIT 早停)。
const relayLogSearchMaxIndexRounds = 8

// relayLogSearchTopIDs 返回满足搜索词 + 范围的最新 limit 个 id(降序)。
//
// 结果与"主表上 LIKE + 范围 + ORDER BY id DESC LIMIT limit"逐行一致, 只是尽量
// 让扫描落在窄的投影表上:
//
//  1. 投影表按关键词取一批候选(id 降序, 带 LIMIT 能早停), 回主表按范围过滤;
//     凑不满就以上一批最小 id 为界继续翻, 最多 relayLogSearchMaxIndexRounds 轮,
//     之后余下的区间交给主表 LIKE。修复前只取一轮: 最新那批命中若都属于别的用户/
//     别的时间段, 页面直接显示"没有匹配"。
//  2. 投影表回填未完成时, 它只对 id <= cursor 负责; 大于游标的那段再在主表上 LIKE
//     一次并合并。修复前只要投影表给出了 >0 个命中就只用它们, 回填期间只在主表里的
//     老日志被静默漏掉(补表那段时间新日志也会命中, 所以这是常态而非边角)。
func relayLogSearchTopIDs(base *gorm.DB, newIDQuery func() *gorm.DB, search string, limit int, userProjection, complete bool, cursor int64) ([]int64, error) {
	if limit <= 0 {
		return nil, nil
	}

	seen := make(map[int64]struct{}, limit)
	out := make([]int64, 0, limit)
	add := func(ids []int64) {
		for _, id := range ids {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}

	if !complete {
		var tail []int64
		tq := relayLogApplySearchOnMainTable(newIDQuery(), search, userProjection)
		if cursor > 0 {
			tq = tq.Where("id > ?", cursor)
		}
		if err := tq.Order("id DESC").Limit(limit).Pluck("id", &tail).Error; err != nil {
			return nil, err
		}
		add(tail)
	}

	batch := limit
	if batch < 100 {
		batch = 100
	}
	if batch > relayLogTwoPhaseMaxIDs {
		batch = relayLogTwoPhaseMaxIDs
	}
	fromIndex := 0
	var before int64 // 0 = 不设上界
	for round := 0; fromIndex < limit; round++ {
		if round >= relayLogSearchMaxIndexRounds {
			// 投影表翻够了还凑不满: 余下的区间(id < before)整段交给主表 LIKE。
			var rest []int64
			if err := relayLogApplySearchOnMainTable(newIDQuery(), search, userProjection).
				Where("id < ?", before).
				Order("id DESC").Limit(limit-fromIndex).Pluck("id", &rest).Error; err != nil {
				return nil, err
			}
			add(rest)
			break
		}
		q := relayLogSearchIndexQuery(base, search, userProjection).Select("id")
		if before > 0 {
			q = q.Where("id < ?", before)
		}
		var cand []int64
		if err := q.Order("id DESC").Limit(batch).Pluck("id", &cand).Error; err != nil {
			return nil, err
		}
		if len(cand) == 0 {
			break
		}
		// 投影表给的是候选; time/severity/用户等条件只有主表有, 用 id 列表再过滤一次。
		var filtered []int64
		if err := newIDQuery().Where("id IN ?", cand).
			Order("id DESC").Limit(limit).Pluck("id", &filtered).Error; err != nil {
			return nil, err
		}
		fromIndex += len(filtered)
		add(filtered)
		before = cand[len(cand)-1]
		if len(cand) < batch {
			break // 投影表里已经没有更多命中
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i] > out[j] })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// relayLogApplySearch 用于 Count / SeverityCounts / 导出这类"要全量结果"的场景:
// 这些地方本来就没有 LIMIT, 早停无从谈起, 直接走窄表取子查询更省。
//
// 投影表回填未完成时只信它 id <= cursor 的那段, 游标之后的行在主表上 LIKE。
// 修复前这里无条件 id IN (投影表子查询): 补表期间徽章/总数少算老日志。
func relayLogApplySearch(query *gorm.DB, search string, userProjection bool) *gorm.DB {
	trimmed := strings.TrimSpace(search)
	if trimmed == "" {
		return query
	}
	ctx := context.Background()
	if query.Statement != nil && query.Statement.Context != nil {
		ctx = query.Statement.Context
	}
	ready, complete, cursor := relayLogPageSearchState(ctx, trimmed)
	return relayLogApplyKnownSearch(query, trimmed, userProjection, ready, complete, cursor)
}

func relayLogApplyKnownSearch(query *gorm.DB, trimmed string, userProjection, ready, complete bool, cursor int64) *gorm.DB {
	if !ready {
		return relayLogApplySearchOnMainTable(query, trimmed, userProjection)
	}
	sub := relayLogSearchIndexQuery(query, trimmed, userProjection).Select("id")
	if complete {
		return query.Where("id IN (?)", sub)
	}
	if cursor <= 0 {
		// 投影表对任何 id 都还不担保: 整段走主表 LIKE(与投影表缺失时同一条退路)。
		return relayLogApplySearchOnMainTable(query, trimmed, userProjection)
	}
	cond, args := relayLogSearchCond(trimmed, userProjection)
	return query.Where("id IN (?) OR (id > ? AND ("+cond+"))", append([]any{sub, cursor}, args...)...)
}
