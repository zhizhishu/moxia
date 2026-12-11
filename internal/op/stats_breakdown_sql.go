package op

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// statsAggSpec 描述一次分组：SQL 端怎么取键，以及内存里还没落库的日志用同样的规则怎么取键。
type statsAggSpec struct {
	k1, k2      string
	k1Args      []any
	k2Args      []any
	name, owner string
	extraWhere  string
	extraArgs   []any
	// rk1 / rk2 / rname / rowner 是同一分组在 stats_usage_rollups 上的写法，参数与
	// k1Args / k2Args / extraArgs 一一对应；rk2 / rname / rowner 留空时退回 '' / '' / 0。
	// rk1 留空 = 这个分组不读汇总表。rExtraWhere 与 extraWhere 成对出现。
	rk1, rk2     string
	rname        string
	rowner       string
	rExtraWhere  string
	goKey        func(model.RelayLog) (k1, k2, name string, owner int)
	pendingAllow func(model.RelayLog) bool
}

const statsModelKeySQL = "COALESCE(NULLIF(TRIM(request_model_name),''), NULLIF(TRIM(actual_model_name),''), NULLIF(TRIM(billing_model),''), 'unknown')"

// statsModelKey 与 statsModelKeySQL 同一规则；SQL 的 TRIM 只去空格，所以这里也只去空格。
func statsModelKey(l model.RelayLog) string {
	for _, v := range []string{l.RequestModelName, l.ActualModelName, l.BillingModel} {
		if s := strings.Trim(v, " "); s != "" {
			return s
		}
	}
	return "unknown"
}

func statsAggSpecFor(by string, rng StatsRange) (statsAggSpec, error) {
	switch by {
	case StatsByModel:
		return statsAggSpec{k1: statsModelKeySQL, k2: "''", name: "''", owner: "0", rk1: "model_name",
			goKey: func(l model.RelayLog) (string, string, string, int) { return statsModelKey(l), "", "", 0 }}, nil
	case StatsByChannel:
		return statsAggSpec{k1: "COALESCE(channel_id,0)", k2: "''", name: "channel_name", owner: "0",
			rk1: "channel_id", rname: "channel_name",
			goKey: func(l model.RelayLog) (string, string, string, int) {
				return strconv.Itoa(l.ChannelId), "", l.ChannelName, 0
			}}, nil
	case StatsByPlan:
		return statsAggSpec{k1: "COALESCE(access_plan_id,0)", k2: "''", name: "COALESCE(NULLIF(access_plan_name,''), access_plan_slug)", owner: "0",
			rk1: "plan_id", rname: "plan_name",
			goKey: func(l model.RelayLog) (string, string, string, int) {
				name := l.AccessPlanName
				if name == "" {
					name = l.AccessPlanSlug
				}
				return strconv.Itoa(l.AccessPlanID), "", name, 0
			}}, nil
	case StatsByUser:
		return statsAggSpec{k1: "COALESCE(user_id,0)", k2: "''", name: "user_name", owner: "0",
			rk1: "user_id", rname: "user_name",
			goKey: func(l model.RelayLog) (string, string, string, int) {
				return strconv.Itoa(l.UserID), "", l.UserName, 0
			}}, nil
	case StatsByAPIKey:
		return statsAggSpec{k1: "COALESCE(api_key_id,0)", k2: "''", name: "request_api_key_name", owner: "COALESCE(user_id,0)",
			rk1: "api_key_id", rname: "api_key_name", rowner: "user_id",
			goKey: func(l model.RelayLog) (string, string, string, int) {
				return strconv.Itoa(l.APIKeyID), "", l.RequestAPIKeyName, l.UserID
			}}, nil
	case StatsByHour:
		if rng.Days != 1 {
			return statsAggSpec{}, statsRangeErr("按小时只能看一天")
		}
		bounds := rng.hourBounds()
		expr, args := statsBucketSQL(bounds)
		rexpr, _ := statsBucketSQLOn("bucket_hour", bounds)
		return statsAggSpec{k1: expr, k1Args: args, k2: "''", name: "''", owner: "0", rk1: rexpr,
			goKey: func(l model.RelayLog) (string, string, string, int) {
				return strconv.Itoa(statsBucketIndex(l.Time, bounds)), "", "", 0
			}}, nil
	default:
		return statsAggSpec{}, statsRangeErr("by 只能是 model / channel / plan / user / apikey / hour")
	}
}

// statsUserDaySpec 按（用户, 天）分组，给「前 N 名每天花多少」用。
func statsUserDaySpec(rng StatsRange) statsAggSpec {
	bounds := rng.dayBounds()
	expr, args := statsBucketSQL(bounds)
	rexpr, _ := statsBucketSQLOn("bucket_hour", bounds)
	return statsAggSpec{k1: "COALESCE(user_id,0)", k2: expr, k2Args: args, name: "user_name", owner: "0",
		rk1: "user_id", rk2: rexpr, rname: "user_name",
		goKey: func(l model.RelayLog) (string, string, string, int) {
			return strconv.Itoa(l.UserID), strconv.Itoa(statsBucketIndex(l.Time, bounds)), l.UserName, 0
		}}
}

// statsFailedSQL 与 statsLogFailed 同一规则：优先用写入时算好的 severity；
// 还没回填的旧行（severity=0）退回原来的判据。
var statsFailedSQL = fmt.Sprintf("(severity = %d OR (severity = %d AND %s))",
	model.RelayLogSeverityError, model.RelayLogSeverityUnset, relayLogErrorSQLCond)

const statsCostSQL = "CASE WHEN cost <> 0 THEN cost ELSE COALESCE(final_input_cost,0)+COALESCE(final_output_cost,0)+COALESCE(final_cache_read_cost,0)+COALESCE(final_cache_write_cost,0) END"

func statsLogFailed(l model.RelayLog) bool {
	if l.Severity == model.RelayLogSeverityUnset {
		return relayLogIsError(l)
	}
	return l.Severity == model.RelayLogSeverityError
}

func statsLogCounted(l model.RelayLog) bool {
	return !strings.Contains(strings.ToLower(l.ErrorStrategy), statsNotCountedMarker)
}

func statsUsageOfLog(l model.RelayLog) model.StatsUsage {
	u := model.StatsUsage{
		InputToken:      int64(l.InputTokens),
		OutputToken:     int64(l.OutputTokens),
		CacheHitToken:   int64(l.CacheHitTokens),
		CacheWriteToken: int64(l.CacheWriteTokens),
		CacheInputToken: int64(l.CacheInputTokens),
		TotalCost:       modelRankLogCost(l),
		WaitTime:        int64(l.UseTime),
	}
	if statsLogFailed(l) {
		u.RequestFailed = 1
	} else {
		u.RequestSuccess = 1
	}
	return u
}

// statsTimeIndexHint 只在 SQLite 上、且索引确实存在时返回 INDEXED BY。
// MySQL / Postgres 的规划器对 time 范围本来就会选它，不加提示，免得索引名不同时直接报错。
func statsTimeIndexHint() string {
	return statsIndexHint(db.GetDB(), false)
}

const statsUsageIndexName = "idx_relay_logs_usage_cover"

func statsIndexHint(conn *gorm.DB, cover bool) string {
	if conn == nil || conn.Dialector == nil || conn.Dialector.Name() != "sqlite" {
		return ""
	}
	if cover && conn.Migrator().HasIndex(&model.RelayLog{}, statsUsageIndexName) {
		return " INDEXED BY " + statsUsageIndexName
	}
	if conn.Migrator().HasIndex(&model.RelayLog{}, statsTimeIndexName) {
		return " INDEXED BY " + statsTimeIndexName
	}
	return ""
}

// statsAggSQL 拼出聚合 SQL。单独拆出来，测试可以对它跑 EXPLAIN QUERY PLAN。
func statsAggSQL(spec statsAggSpec, rng StatsRange, hint string) (string, []any) {
	return statsAggQuery(spec, rng, hint, statsFailedSQL, false)
}

func statsAggQuery(spec statsAggSpec, rng StatsRange, hint, failed string, report bool) (string, []any) {
	cost, strategy, prefix, suffix := statsCostSQL, "COALESCE(error_strategy,'')", "", ""
	var args []any
	if report {
		bucket, bucketArgs := statsBucketSQL(rng.dayBounds())
		prefix, suffix = bucket+" AS day_bucket, ", ", day_bucket"
		args = append(args, bucketArgs...)
		cost, strategy = "COALESCE(cost,0)", "LOWER("+strategy+")"
	}
	query := "SELECT " + prefix + spec.k1 + " AS k1, " + spec.k2 + " AS k2" +
		", COALESCE(MAX(" + spec.name + "),'') AS name" +
		", COALESCE(MAX(" + spec.owner + "),0) AS owner" +
		", COUNT(*) AS requests" +
		", COALESCE(SUM(CASE WHEN " + failed + " THEN 1 ELSE 0 END),0) AS failed" +
		", COALESCE(SUM(input_tokens),0) AS input_token" +
		", COALESCE(SUM(output_tokens),0) AS output_token" +
		", COALESCE(SUM(cache_hit_tokens),0) AS cache_hit_token" +
		", COALESCE(SUM(cache_write_tokens),0) AS cache_write_token" +
		", COALESCE(SUM(cache_input_tokens),0) AS cache_input_token" +
		", COALESCE(SUM(" + cost + "),0) AS cost" +
		", COALESCE(SUM(use_time),0) AS wait_time" +
		" FROM relay_logs" + hint +
		" WHERE time >= ? AND time < ? AND " + strategy + " NOT LIKE ?" + spec.extraWhere +
		" GROUP BY k1, k2" + suffix
	args = append(args, spec.k1Args...)
	args = append(args, spec.k2Args...)
	args = append(args, rng.Start, rng.End, "%"+statsNotCountedMarker+"%")
	args = append(args, spec.extraArgs...)
	return query, args
}

type statsAggRow struct {
	DayBucket       int     `gorm:"column:day_bucket"`
	K1              string  `gorm:"column:k1"`
	K2              string  `gorm:"column:k2"`
	Name            string  `gorm:"column:name"`
	Owner           int64   `gorm:"column:owner"`
	Requests        int64   `gorm:"column:requests"`
	Failed          int64   `gorm:"column:failed"`
	InputToken      int64   `gorm:"column:input_token"`
	OutputToken     int64   `gorm:"column:output_token"`
	CacheHitToken   int64   `gorm:"column:cache_hit_token"`
	CacheWriteToken int64   `gorm:"column:cache_write_token"`
	CacheInputToken int64   `gorm:"column:cache_input_token"`
	Cost            float64 `gorm:"column:cost"`
	WaitTime        int64   `gorm:"column:wait_time"`
}

type statsAggGroup struct {
	k1, k2 string
	name   string
	owner  int
	usage  model.StatsUsage
}
