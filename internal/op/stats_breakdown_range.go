package op

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// StatsRangeMaxDays 是一次最多能看的天数（含首尾）。
	StatsRangeMaxDays = 90

	statsBreakdownDefaultLimit = 50
	statsBreakdownMaxLimit     = 200
	statsUserTrendDefaultTop   = 5
	statsUserTrendMaxTop       = 12

	// statsTimeIndexName 是 RelayLog.Time 上 `gorm:"index"` 生成的单列索引。
	statsTimeIndexName = "idx_relay_logs_time"
	// statsNotCountedMarker 出现在 error_strategy 里的行不进统计（模型测试、本地校验）。
	statsNotCountedMarker = "stats_counted=false"
	// statsPendingIDChunk 是去重时一次 `id IN (...)` 的上限，远低于 SQLite 绑定参数上限。
	statsPendingIDChunk = 500
)

// 维度。
const (
	StatsByModel   = "model"
	StatsByChannel = "channel"
	StatsByPlan    = "plan"
	StatsByUser    = "user"
	StatsByAPIKey  = "apikey"
	StatsByHour    = "hour"
)

// StatsRangeError 是调用方传错了参数（时间段 / 维度），handler 回 400。
type StatsRangeError struct{ Msg string }

func (e *StatsRangeError) Error() string { return e.Msg }

func statsRangeErr(format string, args ...any) error {
	return &StatsRangeError{Msg: fmt.Sprintf(format, args...)}
}

// StatsRange 是解析好的时间段：[Start, End) unix 秒，按统计时区的整天切。
type StatsRange struct {
	FromDate string
	ToDate   string
	Start    int64
	End      int64
	Days     int
	loc      *time.Location
	first    time.Time
}

// ParseStatsRange 解析 from/to（统计时区里的日期，含首尾；2006-01-02 或 20060102）。
func ParseStatsRange(fromRaw, toRaw string) (StatsRange, error) {
	return parseStatsRangeAt(fromRaw, toRaw, statsNow())
}

func parseStatsDate(raw string, loc *time.Location) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{"2006-01-02", "20060102"} {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseStatsRangeAt(fromRaw, toRaw string, now time.Time) (StatsRange, error) {
	loc := now.Location()
	if strings.TrimSpace(fromRaw) == "" || strings.TrimSpace(toRaw) == "" {
		return StatsRange{}, statsRangeErr("from 和 to 都要填，格式 2006-01-02")
	}
	from, ok := parseStatsDate(fromRaw, loc)
	if !ok {
		return StatsRange{}, statsRangeErr("from 格式不对，要写成 2006-01-02")
	}
	to, ok := parseStatsDate(toRaw, loc)
	if !ok {
		return StatsRange{}, statsRangeErr("to 格式不对，要写成 2006-01-02")
	}
	if from.Year() < 2000 {
		return StatsRange{}, statsRangeErr("开始日期太早")
	}
	if to.Before(from) {
		return StatsRange{}, statsRangeErr("结束日期早于开始日期")
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	if to.After(today) {
		return StatsRange{}, statsRangeErr("结束日期不能晚于今天")
	}
	days := 0
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		days++
		if days > StatsRangeMaxDays {
			return StatsRange{}, statsRangeErr("一次最多看 %d 天", StatsRangeMaxDays)
		}
	}
	return StatsRange{
		FromDate: from.Format("2006-01-02"),
		ToDate:   to.Format("2006-01-02"),
		Start:    from.Unix(),
		End:      to.AddDate(0, 0, 1).Unix(),
		Days:     days,
		loc:      loc,
		first:    from,
	}, nil
}

// dayBounds 返回每天开始的 unix 秒，最后一个是 End（长度 Days+1）。
func (r StatsRange) dayBounds() []int64 {
	bounds := make([]int64, 0, r.Days+1)
	for i := 0; i <= r.Days; i++ {
		bounds = append(bounds, r.first.AddDate(0, 0, i).Unix())
	}
	return bounds
}

// dates 返回每一天（2006-01-02），与 dayBounds 的前 Days 个对应。
func (r StatsRange) dates() []string {
	out := make([]string, 0, r.Days)
	for i := 0; i < r.Days; i++ {
		out = append(out, r.first.AddDate(0, 0, i).Format("2006-01-02"))
	}
	return out
}

// hourBounds 只用于一天的时间段：每小时开始的 unix 秒 + End，严格递增。
// 夏令时那天会少一格或某一格是两小时，按本地钟点切，不会丢数据。
func (r StatsRange) hourBounds() []int64 {
	bounds := make([]int64, 0, 26)
	for h := 0; h < 24; h++ {
		t := time.Date(r.first.Year(), r.first.Month(), r.first.Day(), h, 0, 0, 0, r.loc).Unix()
		if t < r.Start || (len(bounds) > 0 && t <= bounds[len(bounds)-1]) {
			continue
		}
		bounds = append(bounds, t)
	}
	if len(bounds) == 0 || bounds[0] != r.Start {
		bounds = append([]int64{r.Start}, bounds...)
	}
	return append(bounds, r.End)
}

// statsBucketSQL 把 time 映射到 bounds 的格子序号；所有行已在 [bounds[0], bounds[n]) 内。
// 用 CASE 而不是整除，三种数据库写法一样，夏令时也按本地钟点算。
func statsBucketSQL(bounds []int64) (string, []any) {
	return statsBucketSQLOn("time", bounds)
}

// statsBucketSQLOn 与 statsBucketSQL 同一规则，列名可换（折叠用量表用 bucket_hour）。
func statsBucketSQLOn(column string, bounds []int64) (string, []any) {
	cells := len(bounds) - 1
	if cells <= 1 {
		return "0", nil
	}
	var b strings.Builder
	args := make([]any, 0, cells-1)
	b.WriteString("CASE")
	for i := 1; i < cells; i++ {
		b.WriteString(" WHEN " + column + " < ? THEN ")
		b.WriteString(strconv.Itoa(i - 1))
		args = append(args, bounds[i])
	}
	b.WriteString(" ELSE ")
	b.WriteString(strconv.Itoa(cells - 1))
	b.WriteString(" END")
	return b.String(), args
}

func statsBucketIndex(t int64, bounds []int64) int {
	// 第一个 > t 的边界的前一格。
	i := sort.Search(len(bounds), func(i int) bool { return bounds[i] > t })
	return i - 1
}
