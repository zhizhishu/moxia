package op

// stats_usage_rollups：日志删除前的用量折叠。
//
// 请求日志按保留天数 / 容量上限 / 手动清空被删掉时，仪表盘拆分、前 N 名趋势与用量
// 报表原本会跟着丢数据。现在删除流程在**同一个事务里、删主表之前**，把这一批日志按
// （UTC 整点, 用户, Key, 渠道, 方案, 模型）折叠进这张轻量表：每条请求只可能在
// relay_logs 或 stats_usage_rollups 之一，统计读侧把两边合并，所以既不会因为删日志
// 少算，也不会重复计。模型名 / 成功失败 / 费用口径与 relay_logs 完全同源
// （statsModelKeySQL / statsFailedSQL / statsCostSQL）。
//
// 热路径零开销：写请求时不碰这张表，只有删除流程动它。它有
// 自己的保留天数 stats_keep_period（默认 0 = 永久），与请求日志清理互不影响。

import (
	"context"
	"sort"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// statsRollupSeq 在每次改汇总表的事务前后各 +1：奇数 = 正在写。读侧据此判断“先复制待落库队列、再开快照”
// 中间有没有折叠提交（见 statsReadSnapshot）。
var statsRollupSeq atomic.Uint64

func statsRollupWrite(fn func() error) error {
	statsRollupSeq.Add(1)
	defer statsRollupSeq.Add(1)
	return fn()
}

// 只建了部分表的测试库 / 迁移跑一半的库里没有这张表：折叠与读取都跳过（同 relayLogImageTableReady）。
func statsRollupReady(conn *gorm.DB) bool {
	return conn != nil && conn.Migrator().HasTable(&model.StatsUsageRollup{})
}

const (
	statsRollupBucketSeconds = 3600
	statsRollupInsertBatch   = 200
	statsRollupPruneDeadline = 30 * time.Second
)

// statsRollupSource 是 relay_logs 里折叠一条日志所需的列，列名与 statsRollupSourceSQL 的别名一致。
type statsRollupSource struct {
	ID              int64   `gorm:"column:id"`
	Time            int64   `gorm:"column:time"`
	UserID          int     `gorm:"column:user_id"`
	APIKeyID        int     `gorm:"column:api_key_id"`
	ChannelID       int     `gorm:"column:channel_id"`
	PlanID          int     `gorm:"column:plan_id"`
	ModelName       string  `gorm:"column:model_name"`
	PublicRequests  int64   `gorm:"column:public_requests"`
	UserName        string  `gorm:"column:user_name"`
	APIKeyName      string  `gorm:"column:api_key_name"`
	ChannelName     string  `gorm:"column:channel_name"`
	PlanName        string  `gorm:"column:plan_name"`
	Failed          int64   `gorm:"column:failed"`
	InputToken      int64   `gorm:"column:input_token"`
	OutputToken     int64   `gorm:"column:output_token"`
	CacheHitToken   int64   `gorm:"column:cache_hit_token"`
	CacheWriteToken int64   `gorm:"column:cache_write_token"`
	CacheInputToken int64   `gorm:"column:cache_input_token"`
	TotalCost       float64 `gorm:"column:total_cost"`
	ChargedCost     float64 `gorm:"column:charged_cost"`
	WaitTime        int64   `gorm:"column:wait_time"`
}

// The ordinary report, including model filters and CSV, must never fall back
// to routing/billing identities. Preserve the original admin grouping on disk.
const publicUsageModelSQL = "COALESCE(NULLIF(TRIM(" + userRequestModelSQL + "),''), 'unknown')"

const rollupModelSQL = "CASE WHEN error_code = '" + model.RelayLogErrorCodeRequestAuditBlocked +
	"' THEN COALESCE(NULLIF(TRIM(" + userRequestModelSQL + "),''), 'unknown') ELSE " + statsModelKeySQL + " END"

// statsRollupSourceSQL 逐行取、不 GROUP BY：分组在 Go 里做，避开三种数据库对
// GROUP BY 别名/表达式支持程度的差异；不读正文列。
var statsRollupSourceSQL = "SELECT id, time, COALESCE(user_id,0) AS user_id, COALESCE(api_key_id,0) AS api_key_id" +
	", COALESCE(channel_id,0) AS channel_id, COALESCE(access_plan_id,0) AS plan_id" +
	", " + rollupModelSQL + " AS model_name" +
	", CASE WHEN NULLIF(TRIM(" + userRequestModelSQL + "),'') IS NULL THEN 0 ELSE 1 END AS public_requests" +
	", COALESCE(user_name,'') AS user_name, COALESCE(request_api_key_name,'') AS api_key_name" +
	", COALESCE(channel_name,'') AS channel_name" +
	", COALESCE(NULLIF(access_plan_name,''), access_plan_slug, '') AS plan_name" +
	", CASE WHEN " + statsFailedSQL + " THEN 1 ELSE 0 END AS failed" +
	", COALESCE(input_tokens,0) AS input_token, COALESCE(output_tokens,0) AS output_token" +
	", COALESCE(cache_hit_tokens,0) AS cache_hit_token, COALESCE(cache_write_tokens,0) AS cache_write_token" +
	", COALESCE(cache_input_tokens,0) AS cache_input_token" +
	", " + statsCostSQL + " AS total_cost, COALESCE(cost,0) AS charged_cost, COALESCE(use_time,0) AS wait_time" +
	" FROM relay_logs WHERE id IN ? AND LOWER(COALESCE(error_strategy,'')) NOT LIKE ? ORDER BY id"

type statsRollupKey struct {
	bucket    int64
	userID    int
	apiKeyID  int
	channelID int
	planID    int
	model     string
}

type statsRollupAcc map[statsRollupKey]*model.StatsUsageRollup

func (acc statsRollupAcc) add(s statsRollupSource) {
	name := statsRollupText(s.ModelName)
	key := statsRollupKey{
		bucket:    s.Time - s.Time%statsRollupBucketSeconds,
		userID:    s.UserID,
		apiKeyID:  s.APIKeyID,
		channelID: s.ChannelID,
		planID:    s.PlanID,
		model:     name,
	}
	row := acc[key]
	if row == nil {
		row = &model.StatsUsageRollup{
			BucketHour: key.bucket,
			UserID:     s.UserID,
			APIKeyID:   s.APIKeyID,
			ChannelID:  s.ChannelID,
			PlanID:     s.PlanID,
			ModelName:  name,
		}
		acc[key] = row
	}
	// 名字只作兜底显示：同一组里后到的非空名字覆盖旧的（老日志没记名字时也能补上）。
	if v := statsRollupText(s.UserName); v != "" {
		row.UserName = v
	}
	if v := statsRollupText(s.APIKeyName); v != "" {
		row.APIKeyName = v
	}
	if v := statsRollupText(s.ChannelName); v != "" {
		row.ChannelName = v
	}
	if v := statsRollupText(s.PlanName); v != "" {
		row.PlanName = v
	}
	row.Requests++
	row.PublicRequests += s.PublicRequests
	row.Failed += s.Failed
	row.InputToken += s.InputToken
	row.OutputToken += s.OutputToken
	row.CacheHitToken += s.CacheHitToken
	row.CacheWriteToken += s.CacheWriteToken
	row.CacheInputToken += s.CacheInputToken
	row.TotalCost += s.TotalCost
	row.ChargedCost += s.ChargedCost
	row.WaitTime += s.WaitTime
}

// rows 输出按（小时, 用户, Key, 渠道, 方案, 模型）排序的切片：同一批里加锁/写入顺序确定。
func (acc statsRollupAcc) rows() []model.StatsUsageRollup {
	rows := make([]model.StatsUsageRollup, 0, len(acc))
	for _, row := range acc {
		rows = append(rows, *row)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.BucketHour != b.BucketHour {
			return a.BucketHour < b.BucketHour
		}
		if a.UserID != b.UserID {
			return a.UserID < b.UserID
		}
		if a.APIKeyID != b.APIKeyID {
			return a.APIKeyID < b.APIKeyID
		}
		if a.ChannelID != b.ChannelID {
			return a.ChannelID < b.ChannelID
		}
		if a.PlanID != b.PlanID {
			return a.PlanID < b.PlanID
		}
		return a.ModelName < b.ModelName
	})
	return rows
}

// statsRollupText 把名字截到 MySQL utf8mb4 唯一索引键长安全的上限（按字符，不按字节）。
func statsRollupText(s string) string {
	if utf8.RuneCountInString(s) <= model.StatsUsageRollupTextMax {
		return s
	}
	return string([]rune(s)[:model.StatsUsageRollupTextMax])
}

var (
	statsRollupKeyColumns  = []string{"bucket_hour", "user_id", "api_key_id", "channel_id", "plan_id", "model_name"}
	statsRollupSumColumns  = []string{"requests", "public_requests", "failed", "input_token", "output_token", "cache_hit_token", "cache_write_token", "cache_input_token", "total_cost", "charged_cost", "wait_time"}
	statsRollupNameColumns = []string{"user_name", "api_key_name", "channel_name", "plan_name"}
)

// MySQL 用 VALUES(col) 取新值；Postgres 旧值必须带表名（不带会报 ambiguous）；SQLite 不带表名就是旧值。
func statsRollupOnConflict(conn *gorm.DB) clause.OnConflict {
	dialect := conn.Dialector.Name()
	oldCol := func(c string) string {
		if dialect == "postgres" {
			return "stats_usage_rollups." + c
		}
		return c
	}
	newCol := func(c string) string {
		if dialect == "mysql" {
			return "VALUES(" + c + ")"
		}
		return "excluded." + c
	}
	set := make(clause.Set, 0, len(statsRollupSumColumns)+len(statsRollupNameColumns))
	for _, c := range statsRollupSumColumns {
		set = append(set, clause.Assignment{Column: clause.Column{Name: c}, Value: gorm.Expr(oldCol(c) + " + " + newCol(c))})
	}
	for _, c := range statsRollupNameColumns {
		set = append(set, clause.Assignment{Column: clause.Column{Name: c},
			Value: gorm.Expr("CASE WHEN " + newCol(c) + " <> '' THEN " + newCol(c) + " ELSE " + oldCol(c) + " END")})
	}
	cols := make([]clause.Column, len(statsRollupKeyColumns))
	for i, c := range statsRollupKeyColumns {
		cols[i] = clause.Column{Name: c}
	}
	return clause.OnConflict{Columns: cols, DoUpdates: set}
}

func statsRollupUpsert(tx *gorm.DB, rows []model.StatsUsageRollup) error {
	if len(rows) == 0 {
		return nil
	}
	return tx.Clauses(statsRollupOnConflict(tx)).CreateInBatches(rows, statsRollupInsertBatch).Error
}

// statsRollupFoldLogs 把即将删除的这批日志折叠进汇总表（只能由 relayLogDeleteBatchTx 调用：
// 同一事务、第一条写之后、DELETE 之前）。
func statsRollupFoldLogs(tx *gorm.DB, ids []int64) error {
	if len(ids) == 0 || !statsRollupReady(tx) {
		return nil
	}
	query := statsRollupSourceSQL
	if tx.Dialector.Name() != "sqlite" {
		// 多实例同时清理：后到的实例等这批提交后再读，读到的已是删掉之后的样子，不会重复折叠。
		query += " FOR UPDATE"
	}
	acc := statsRollupAcc{}
	for start := 0; start < len(ids); start += relayLogDeleteChunk {
		end := start + relayLogDeleteChunk
		if end > len(ids) {
			end = len(ids)
		}
		var rows []statsRollupSource
		if err := tx.Raw(query, ids[start:end], "%"+statsNotCountedMarker+"%").Scan(&rows).Error; err != nil {
			return err
		}
		for _, s := range rows {
			acc.add(s)
		}
	}
	return statsRollupUpsert(tx, acc.rows())
}

// StatsUsageRollupCleanup 按 stats_keep_period 删过期的折叠用量；0（默认）= 永久保留。
// 读不到设置也什么都不删：宁可多留，不误删。
func StatsUsageRollupCleanup(ctx context.Context) error {
	keep, err := SettingGetInt(model.SettingKeyStatsKeepPeriod)
	if err != nil || keep <= 0 {
		return nil
	}
	if keep > model.StatsKeepPeriodMaxDays {
		keep = model.StatsKeepPeriodMaxDays
	}
	conn := db.GetDB().WithContext(ctx)
	if !statsRollupReady(conn) {
		return nil
	}
	cutoff := time.Now().Add(-time.Duration(keep) * 24 * time.Hour).Unix()
	start := time.Now()
	for {
		var ids []int64
		if err := conn.Model(&model.StatsUsageRollup{}).Where("bucket_hour < ?", cutoff).
			Order("id ASC").Limit(relayLogDeleteChunk).Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if err := statsRollupWrite(func() error {
			return conn.Where("id IN ?", ids).Delete(&model.StatsUsageRollup{}).Error
		}); err != nil {
			return err
		}
		if len(ids) < relayLogDeleteChunk || time.Since(start) > statsRollupPruneDeadline {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

func statsOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// statsRollupAggQuery 在汇总表上按与 relay_logs 相同的键聚合；spec 没给 rk1 时返回空串，调用方跳过。
// 参数顺序与 statsAggQuery 一致：day_bucket 参数 → k1Args → k2Args → 起止 → extraArgs。
// 不需要“不计入”过滤：折叠时已经筛过 stats_counted=false。
func statsRollupAggQuery(spec statsAggSpec, rng StatsRange, report bool) (string, []any) {
	if spec.rk1 == "" {
		return "", nil
	}
	k2, name, owner := statsOr(spec.rk2, "''"), statsOr(spec.rname, "''"), statsOr(spec.rowner, "0")
	cost, prefix, suffix := "total_cost", "", ""
	var args []any
	if report {
		bucket, bucketArgs := statsBucketSQLOn("bucket_hour", rng.dayBounds())
		prefix, suffix = bucket+" AS day_bucket, ", ", day_bucket"
		args = append(args, bucketArgs...)
		cost = "charged_cost"
	}
	query := "SELECT " + prefix + spec.rk1 + " AS k1, " + k2 + " AS k2" +
		", COALESCE(MAX(" + name + "),'') AS name" +
		", COALESCE(MAX(" + owner + "),0) AS owner" +
		", COALESCE(SUM(requests),0) AS requests" +
		", COALESCE(SUM(failed),0) AS failed" +
		", COALESCE(SUM(input_token),0) AS input_token" +
		", COALESCE(SUM(output_token),0) AS output_token" +
		", COALESCE(SUM(cache_hit_token),0) AS cache_hit_token" +
		", COALESCE(SUM(cache_write_token),0) AS cache_write_token" +
		", COALESCE(SUM(cache_input_token),0) AS cache_input_token" +
		", COALESCE(SUM(" + cost + "),0) AS cost" +
		", COALESCE(SUM(wait_time),0) AS wait_time" +
		" FROM stats_usage_rollups WHERE bucket_hour >= ? AND bucket_hour < ?" + spec.rExtraWhere +
		" GROUP BY k1, k2" + suffix
	args = append(args, spec.k1Args...)
	args = append(args, spec.k2Args...)
	args = append(args, rng.Start, rng.End)
	args = append(args, spec.extraArgs...)
	return query, args
}

// statsEarliest 取两个时间里较早的非零值。
func statsEarliest(a, b int64) int64 {
	if a == 0 || (b != 0 && b < a) {
		return b
	}
	return a
}
