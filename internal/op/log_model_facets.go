package op

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 日志页「模型名候选值」(facets) 查询层。
//
//  1. 过滤完全复用 relayLogApplyScope(SQL) / relayLogMatchScope(内存) 而不另写一套规则:
//     时间窗、provider、endpoint、severity、retried、hide_model_test、search 等原样继承。
//  2. 已选中的模型不能把自己筛掉(复制 scope 后清空 Model); 普通用户只看得见 request 模型名,
//     actual 只有管理员可见; 持久化模式只做「窄投影 + SQL 聚合」, 正文与 attempts 不进内存。
const (
	// RelayLogModelFacetsDefaultLimit 是调用方没给 limit(=0) 时的默认条数。
	RelayLogModelFacetsDefaultLimit = 50
	// RelayLogModelFacetsMaxLimit 是单次返回的硬上限。
	RelayLogModelFacetsMaxLimit = 200

	relayLogModelFacetSourcePersisted = "persisted"
	relayLogModelFacetSourceMemory    = "memory"
	relayLogModelFacetSourceRequest   = "request"
	relayLogModelFacetSourceActual    = "actual"

	// relayLogModelFacetCols 是窄投影列: 只有主键与两个模型名列。
	relayLogModelFacetCols = "id, request_model_name, actual_model_name"

	// MySQL 方言下唯一的一处文本替换, 理由见 relayLogModelFacetMySQLSubquery。
	relayLogModelFacetMySQLEscapeLiteral = `ESCAPE '\'`
	relayLogModelFacetMySQLEscapeExpr    = `ESCAPE CHAR(92)`
)

// 来源位: 同一条日志同一个模型名同时出现在 request 与 actual 时只计一次, 两个位都置。
const (
	relayLogModelFacetFromRequest uint8 = 1 << iota
	relayLogModelFacetFromActual
)

// RelayLogModelFacetItem 是一个候选值: Count 按日志 id 去重, Sources 顺序固定 request 在前。
type RelayLogModelFacetItem struct {
	Value   string   `json:"value"`
	Count   int64    `json:"count"`
	Sources []string `json:"sources,omitempty"`
}

// RelayLogModelFacetsResult 的 Source 为 persisted / memory: 数字按落库行还是按缓存算出。
type RelayLogModelFacetsResult struct {
	Items   []RelayLogModelFacetItem `json:"items"`
	HasMore bool                     `json:"has_more"`
	AsOf    int64                    `json:"as_of"`
	Source  string                   `json:"source"`
}

// relayLogModelFacetRow 是聚合 SQL 的一行; 列别名在 SQL 里固定, 三库回读一致。
type relayLogModelFacetRow struct {
	FacetValue string `gorm:"column:facet_value"`
	Count      int64  `gorm:"column:cnt"`
	FromReq    int64  `gorm:"column:from_req"`
	FromAct    int64  `gorm:"column:from_act"`
}

// RelayLogModelFacets 返回当前筛选条件下的模型名候选值(按命中条数降序)。
//
// startTime / endTime 都为 nil 表示不限时间范围(与 RelayLogList 同一约定)。q 只是候选值的大小写
// 不敏感子串过滤, 不会写进 scope.Search —— 否则下拉框和列表就是两套宇宙。limit=0 视为没给
// (默认 50; handler 传 0 会先夹成 1 再进来)。非管理员 / Redact / UserProjection 只统计 request。
func RelayLogModelFacets(ctx context.Context, startTime, endTime *int, scope *model.RelayLogScope,
	q string, limit int, isAdmin bool) (RelayLogModelFacetsResult, error) {
	result := RelayLogModelFacetsResult{Items: []RelayLogModelFacetItem{}, AsOf: time.Now().Unix()}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	limit = relayLogModelFacetLimit(limit)
	scoped := relayLogModelFacetScope(scope)
	useActual := relayLogModelFacetUsesActual(isAdmin, scope)
	if !useActual && scoped == nil {
		scoped = &model.RelayLogScope{}
	}
	if !useActual {
		scoped.UserProjection = true // 拿不到 actual 时按用户投影过滤: search/provider 只看 request 侧
	}
	persisted, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
	if err != nil {
		return result, err
	}
	var items []RelayLogModelFacetItem
	if persisted {
		result.Source = relayLogModelFacetSourcePersisted
		if items, err = relayLogModelFacetsPersisted(ctx, db.GetDB(), startTime, endTime, scoped, q, limit, useActual); err != nil {
			return result, err
		}
	} else {
		result.Source = relayLogModelFacetSourceMemory
		items = relayLogModelFacetsMemory(startTime, endTime, scoped, q, useActual)
	}
	if len(items) > limit {
		result.Items, result.HasMore = items[:limit], true
	} else {
		result.Items = items
	}
	return result, nil
}

// relayLogModelFacetLimit: 0 = 没给(默认 50), 其余夹紧到 [1,200]; 负数按 1, 不放大成默认值。
func relayLogModelFacetLimit(limit int) int {
	if limit < 0 {
		return 1
	}
	if limit == 0 {
		return RelayLogModelFacetsDefaultLimit
	}
	return min(limit, RelayLogModelFacetsMaxLimit)
}

// relayLogModelFacetScope 复制 scope 并清空 Model(已选模型不能把自己筛掉), 其余字段原样保留。
func relayLogModelFacetScope(scope *model.RelayLogScope) *model.RelayLogScope {
	if scope == nil {
		return nil
	}
	scoped := *scope
	scoped.Model = ""
	return &scoped
}

// relayLogModelFacetUsesActual: 非管理员、Redact、UserProjection 都拿不到 actual 模型名。
func relayLogModelFacetUsesActual(isAdmin bool, scope *model.RelayLogScope) bool {
	if !isAdmin {
		return false
	}
	return !(scope != nil && (scope.Redact || scope.UserProjection))
}

// relayLogModelFacetsPersisted 跑一条聚合 SQL; conn 显式传入以便对其它方言的 DryRun 句柄断言构造。
func relayLogModelFacetsPersisted(ctx context.Context, conn *gorm.DB, startTime, endTime *int,
	scoped *model.RelayLogScope, q string, limit int, useActual bool) ([]RelayLogModelFacetItem, error) {
	query, args, err := relayLogModelFacetQuery(ctx, conn, startTime, endTime, scoped, q, limit, useActual)
	if err != nil {
		return nil, err
	}
	var rows []relayLogModelFacetRow
	if err := conn.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(rows))
	sources := make(map[string]uint8, len(rows))
	for _, row := range rows {
		var bits uint8
		if row.FromReq != 0 {
			bits |= relayLogModelFacetFromRequest
		}
		if row.FromAct != 0 {
			bits |= relayLogModelFacetFromActual
		}
		counts[row.FacetValue] += row.Count
		sources[row.FacetValue] |= bits
	}
	return relayLogModelFacetItems(counts, sources), nil
}

// relayLogModelFacetQuery 拼出「UNION ALL 子查询 + 分组聚合」这一条 SQL。
// 两分支各是一次窄投影子查询: 同一日志两侧同名时 UNION 后 (id, value) 重复, COUNT(DISTINCT
// m.id) 只算一次, 不同名时各成一组。SQLite / PostgreSQL 直接把 *gorm.DB 子查询交给 GORM
// (Statement.AddVar 支持, 占位符由方言编号); MySQL 先取参数化 SQL + Vars 再替换 ESCAPE 字面量
// 后内联, 理由与边界见 relayLogModelFacetMySQLSubquery。
func relayLogModelFacetQuery(ctx context.Context, conn *gorm.DB, startTime, endTime *int,
	scoped *model.RelayLogScope, q string, limit int, useActual bool) (string, []any, error) {
	if conn == nil {
		return "", nil, errors.New("relay log model facets: database is not initialised")
	}
	needle := strings.ToLower(strings.TrimSpace(q))
	pattern := ""
	if needle != "" {
		pattern = mediaTaskModelLikePattern(needle)
	}
	build := func(actual bool) *gorm.DB {
		column := "request_model_name"
		if actual {
			column = "actual_model_name"
		}
		sub := relayLogModelFacetBase(ctx, conn, startTime, endTime, scoped)
		if !useActual {
			sub = sub.Where("COALESCE(" + userRequestModelSQL + ", '') <> ''")
		}
		if pattern == "" {
			return sub
		}
		return sub.Where(relayLogModelFacetQCond(column), pattern)
	}
	subs := []*gorm.DB{build(false)}
	if useActual {
		subs = append(subs, build(true))
	}
	mysql := conn.Dialector != nil && conn.Dialector.Name() == "mysql"
	sources := make([]string, 0, len(subs))
	args := make([]any, 0, len(subs)+1)
	for _, sub := range subs {
		if !mysql {
			sources = append(sources, "?")
			args = append(args, sub)
			continue
		}
		text, vars, err := relayLogModelFacetMySQLSubquery(sub)
		if err != nil {
			return "", nil, err
		}
		sources = append(sources, text)
		args = append(args, vars...)
	}
	return relayLogModelFacetUnionSQL(sources), append(args, limit+1), nil
}

// relayLogModelFacetBase 是窄投影子查询: 时间窗(两侧都给才过滤) + 全部 scope 条件(含 Search)。
func relayLogModelFacetBase(ctx context.Context, conn *gorm.DB, startTime, endTime *int,
	scoped *model.RelayLogScope) *gorm.DB {
	query := conn.WithContext(ctx).Model(&model.RelayLog{}).Select(relayLogModelFacetCols)
	if startTime != nil && endTime != nil {
		query = query.Where("time >= ? AND time <= ?", *startTime, *endTime)
	}
	return relayLogApplyScope(query, scoped)
}

// relayLogModelFacetQCond 是 q 的谓词: 只匹配模型名字面子串, 配 mediaTaskModelLikePattern + ESCAPE '!'(无反斜杠字面量)。
func relayLogModelFacetQCond(column string) string {
	return "LOWER(TRIM(" + column + ")) LIKE ? ESCAPE '!'"
}

// relayLogModelFacetUnionSQL 的排序严格按「条数降序, 模型名升序」, 不加 LOWER() 之类的折叠次序。
func relayLogModelFacetUnionSQL(sources []string) string {
	branches := make([]string, 0, len(sources))
	for i, source := range sources {
		branches = append(branches, relayLogModelFacetBranch(i == 0, source))
	}
	return "SELECT TRIM(m.facet_value) AS facet_value, COUNT(DISTINCT m.id) AS cnt," +
		" MAX(m.from_req) AS from_req, MAX(m.from_act) AS from_act" +
		" FROM (" + strings.Join(branches, " UNION ALL ") + ") AS m" +
		" WHERE TRIM(m.facet_value) <> ''" +
		" GROUP BY TRIM(m.facet_value)" +
		" ORDER BY cnt DESC, TRIM(m.facet_value) ASC" +
		" LIMIT ?"
}

// relayLogModelFacetBranch 是一条 UNION 分支: 从窄投影子查询取 id 和一侧模型名。
func relayLogModelFacetBranch(request bool, source string) string {
	column, alias, fromReq, fromAct := "request_model_name", "src_req", "1", "0"
	if !request {
		column, alias, fromReq, fromAct = "actual_model_name", "src_act", "0", "1"
	}
	return "SELECT id, " + column + " AS facet_value, " + fromReq + " AS from_req, " + fromAct +
		" AS from_act FROM (" + source + ") AS " + alias
}

// relayLogModelFacetMySQLSubquery 取子查询的参数化 SQL 与 Vars, 并做本文件唯一一处方言替换:
// 固定字面量 ESCAPE '\' → ESCAPE CHAR(92)。
//
// 为什么必须换: MySQL 默认 sql_mode(不含 NO_BACKSLASH_ESCAPES) 把 '\' 里的反斜杠当成
// 「转义引号」→ 字符串不闭合 → 语法错。CHAR(92) 就是单反斜杠, 不经字符串字面量解析, 与
// escapeLogEndpointLike 的反斜杠转义口径完全等价。边界: 只替换本文件构建的这条子查询文本,
// 不动 shared filter, 不改任何绑定 pattern; 取值用 Session(DryRun).Find(...).Statement 而非
// ToSQL(只要参数化 SQL + Vars), DryRun 下 Query 回调只构 SQL, 不向数据库发查询。
func relayLogModelFacetMySQLSubquery(sub *gorm.DB) (string, []any, error) {
	stmt := sub.Session(&gorm.Session{DryRun: true}).Find(&[]model.RelayLog{}).Statement
	if stmt == nil || stmt.SQL.Len() == 0 {
		return "", nil, errors.New("relay log model facets: empty mysql subquery")
	}
	text := strings.ReplaceAll(stmt.SQL.String(), relayLogModelFacetMySQLEscapeLiteral, relayLogModelFacetMySQLEscapeExpr)
	return text, append([]any(nil), stmt.Vars...), nil
}

// relayLogModelFacetsMemory 是未开持久化的部署: 只读进程内缓存。过滤复用 relayLogMatchScope
// (与 SSE 同一套规则), 时间窗同约定; 聚合在锁内完成, 排序放到解锁之后。
func relayLogModelFacetsMemory(startTime, endTime *int, scoped *model.RelayLogScope,
	q string, useActual bool) []RelayLogModelFacetItem {
	needle := strings.ToLower(strings.TrimSpace(q))
	relayLogCacheLock.Lock()
	counts := make(map[string]int64, relayLogCache.n)
	sources := make(map[string]uint8, relayLogCache.n)
	for i := range relayLogCache.n {
		row := relayLogCache.slot(i).row
		if startTime != nil && endTime != nil && (row.Time < int64(*startTime) || row.Time > int64(*endTime)) {
			continue
		}
		if !relayLogMatchScope(row, scoped) {
			continue
		}
		if !useActual {
			row.RequestModelName = userRequestModel(&row)
		}
		relayLogModelFacetAccumulate(counts, sources, row, needle, useActual)
	}
	relayLogCacheLock.Unlock()
	return relayLogModelFacetItems(counts, sources)
}

// relayLogModelFacetAccumulate: 同一日志同一个模型名只计一次; 两侧同名时来源位都置(计数仍是 1)。
func relayLogModelFacetAccumulate(counts map[string]int64, sources map[string]uint8,
	row model.RelayLog, needle string, useActual bool) {
	request := relayLogModelFacetValue(row.RequestModelName)
	actual := relayLogModelFacetValue(row.ActualModelName)
	if request != "" && relayLogModelFacetQMatches(request, needle) {
		bits := relayLogModelFacetFromRequest
		if useActual && actual == request {
			bits |= relayLogModelFacetFromActual
		}
		counts[request]++
		sources[request] |= bits
	}
	if useActual && actual != "" && actual != request && relayLogModelFacetQMatches(actual, needle) {
		counts[actual]++
		sources[actual] |= relayLogModelFacetFromActual
	}
}

func relayLogModelFacetItems(counts map[string]int64, sources map[string]uint8) []RelayLogModelFacetItem {
	items := make([]RelayLogModelFacetItem, 0, len(counts))
	for value, count := range counts {
		item := RelayLogModelFacetItem{Value: value, Count: count}
		if sources[value]&relayLogModelFacetFromRequest != 0 {
			item.Sources = append(item.Sources, relayLogModelFacetSourceRequest)
		}
		if sources[value]&relayLogModelFacetFromActual != 0 {
			item.Sources = append(item.Sources, relayLogModelFacetSourceActual)
		}
		items = append(items, item)
	}
	relayLogModelFacetSort(items)
	return items
}

// relayLogModelFacetSort 同 SQL 的 ORDER BY cnt DESC, TRIM(value) ASC(同条数按 trim 后的名字精确比较)。
func relayLogModelFacetSort(items []RelayLogModelFacetItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Count != items[j].Count {
			return items[i].Count > items[j].Count
		}
		return relayLogModelFacetValue(items[i].Value) < relayLogModelFacetValue(items[j].Value)
	})
}

// relayLogModelFacetValue 同 SQL 的 TRIM(): 只去空格, 不用 TrimSpace(两侧规则须逐字一致)。
func relayLogModelFacetValue(raw string) string {
	return strings.Trim(raw, " ")
}

func relayLogModelFacetQMatches(value, needle string) bool {
	return needle == "" || strings.Contains(strings.ToLower(value), needle)
}
