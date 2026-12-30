package op

import (
	"context"
	"sort"
	"strconv"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

const (
	failureUserLimit   = 5
	failureReasonLimit = 3
)

// AssistantFailureQuery is a closed, admin-only statistics query, not a log search.
// An omitted UserID means all users. Explicit dates are inclusive calendar dates.
type AssistantFailureQuery struct {
	Period, From, To string
	UserID           int
}

func assistantFailureRange(q AssistantFailureQuery, now time.Time) (StatsRange, error) {
	if q.UserID < 0 || q.Period != "" && (q.From != "" || q.To != "") {
		return StatsRange{}, statsRangeErr("失败查询范围无效")
	}
	switch q.Period {
	case "yesterday", "today":
		day := now
		if q.Period == "yesterday" {
			day = now.AddDate(0, 0, -1)
		}
		q.From = day.Format(time.DateOnly)
		q.To = q.From
	case "last_24h":
		// RelayLog.Time has second resolution. Include the current second, not
		// both endpoints of a closed 86400-second interval.
		end := now.Unix() + 1
		return StatsRange{Start: end - 86400, End: end, loc: now.Location()}, nil
	case "":
		if len(q.From) != len(time.DateOnly) || len(q.To) != len(time.DateOnly) {
			return StatsRange{}, statsRangeErr("请指定起止日期")
		}
	default:
		return StatsRange{}, statsRangeErr("未知时间范围")
	}
	return parseStatsRangeAt(q.From, q.To, now)
}

type AssistantFailureCounts struct {
	Requests       int64 `json:"requests"`
	Failed         int64 `json:"failed"`
	Recovered      int64 `json:"recovered_in_retained_logs"`
	FoldedRequests int64 `json:"rollup_requests"`
	FoldedFailed   int64 `json:"rollup_failed"`
}

type AssistantFailureSample struct {
	LogID    string `json:"log_id"`
	Time     string `json:"time"`
	Category string `json:"category"`
	Status   int    `json:"error_status,omitempty"`
	Attempts int    `json:"attempts"`
	Stream   bool   `json:"stream"`
	UseTime  int    `json:"elapsed_ms"`
}

type AssistantFailureReason struct {
	Category string `json:"category"`
	Count    int64  `json:"count"`
	logID    int64
}

type AssistantFailureUser struct {
	UserID int `json:"user_id"`
	AssistantFailureCounts
	Reasons []AssistantFailureReason `json:"top_recorded_categories,omitempty"`
	Sample  *AssistantFailureSample  `json:"sample,omitempty"`
}

type AssistantFailureReport struct {
	Timezone     string   `json:"stats_timezone"`
	Start        string   `json:"start_inclusive"`
	End          string   `json:"end_exclusive"`
	AsOf         string   `json:"as_of"`
	Oldest       string   `json:"site_oldest_retained_stat,omitempty"`
	FilterUserID int      `json:"filter_user_id,omitempty"`
	Coverage     string   `json:"coverage"`
	Notes        []string `json:"notes,omitempty"`
	AssistantFailureCounts
	UsersWithFailures int                    `json:"users_with_failures"`
	TiedForFirst      int                    `json:"tied_for_first,omitempty"`
	Users             []AssistantFailureUser `json:"users"`
	Unassigned        *AssistantFailureUser  `json:"unassigned,omitempty"`
}

func (r StatsRange) failureTime(unix int64) string {
	return time.Unix(unix, 0).In(r.loc).Format(time.RFC3339)
}

// AssistantFailures reads the same retained, rolled-up and pending rows as the
// administrator's statistics. Never apply the spend leaderboard's top-N first.
func AssistantFailures(ctx context.Context, q AssistantFailureQuery) (AssistantFailureReport, error) {
	now := statsNow()
	rng, err := assistantFailureRange(q, now)
	if err != nil {
		return AssistantFailureReport{}, err
	}
	spec, err := assistantFailureSpec(rng, q.UserID)
	if err != nil {
		return AssistantFailureReport{}, err
	}
	// Include the exact filter in the persisted cache key. This is neither
	// the spend breakdown nor a result for a different requested user.
	scope := statsScope{kind: "assistant-failures", role: model.UserRoleAdmin, filter: UsageReportFilter{UserID: q.UserID}}
	stored, pending, err := statsReadSnapshot(ctx, db.GetReadDB(), scope, spec, rng)
	if err != nil {
		return AssistantFailureReport{}, err
	}
	out := AssistantFailureReport{Timezone: rng.loc.String(), Start: rng.failureTime(rng.Start), End: rng.failureTime(rng.End),
		AsOf: now.Format(time.RFC3339), FilterUserID: q.UserID, Users: []AssistantFailureUser{}}
	users := make(map[int]*AssistantFailureUser)
	add := func(uid int, bucket string, requests, failed, logID int64) {
		if uid < 0 {
			uid = 0
		}
		u := users[uid]
		if u == nil {
			u = &AssistantFailureUser{UserID: uid}
			users[uid] = u
		}
		for _, counts := range []*AssistantFailureCounts{&u.AssistantFailureCounts, &out.AssistantFailureCounts} {
			counts.Requests += requests
			counts.Failed += failed
			switch bucket {
			case failureRecovered:
				counts.Recovered += requests
			case failureFolded:
				counts.FoldedRequests += requests
				counts.FoldedFailed += failed
			}
		}
		if failed == 0 || bucket == failureFolded {
			return
		}
		label := assistantFailureLabel(bucket)
		for i := range u.Reasons {
			if reason := &u.Reasons[i]; reason.Category == label {
				reason.Count += failed
				if logID > reason.logID {
					reason.logID = logID
				}
				return
			}
		}
		u.Reasons = append(u.Reasons, AssistantFailureReason{Category: label, Count: failed, logID: logID})
	}
	for _, row := range stored.rows {
		uid, err := strconv.Atoi(row.K1)
		if err != nil {
			return AssistantFailureReport{}, err
		}
		add(uid, row.K2, row.Requests, row.Failed, row.Owner)
	}
	for _, l := range pending {
		add(l.UserID, assistantFailureBucket(l), 1, statsUsageOfLog(l).RequestFailed, l.ID)
	}
	for _, u := range users {
		if u.UserID == 0 {
			out.Unassigned = u
			continue
		}
		if u.Failed > 0 {
			out.UsersWithFailures++
		} else if q.UserID == 0 {
			continue
		}
		out.Users = append(out.Users, *u)
	}
	sort.Slice(out.Users, func(i, j int) bool {
		a, b := out.Users[i], out.Users[j]
		if a.Failed != b.Failed {
			return a.Failed > b.Failed
		}
		return a.UserID < b.UserID
	})
	if q.UserID > 0 {
		out.Notes = append(out.Notes, "仅统计指定用户，不代表全站排名。")
	} else {
		for _, u := range out.Users {
			if u.Failed == 0 || u.Failed != out.Users[0].Failed {
				break
			}
			out.TiedForFirst++
		}
	}
	if len(out.Users) > failureUserLimit {
		out.Users = out.Users[:failureUserLimit]
		out.Notes = append(out.Notes, "全量聚合后仅列失败数前五；同数按用户 ID 排序，并列者可能未列全。")
	}
	if err := out.fillFailureSamples(ctx, rng, pending); err != nil {
		return AssistantFailureReport{}, err
	}
	if err := out.failureCoverage(ctx, rng); err != nil {
		return AssistantFailureReport{}, err
	}
	return out, nil
}

// Fetch only the winning category's representative per displayed group. A
// concurrent prune can remove the row; never substitute a different request.
func (out *AssistantFailureReport) fillFailureSamples(ctx context.Context, rng StatsRange, pending []model.RelayLog) error {
	want := make(map[int64]*AssistantFailureUser)
	pick := func(u *AssistantFailureUser) {
		if u == nil || len(u.Reasons) == 0 {
			return
		}
		sort.Slice(u.Reasons, func(i, j int) bool {
			a, b := u.Reasons[i], u.Reasons[j]
			if a.Count != b.Count {
				return a.Count > b.Count
			}
			return a.Category < b.Category
		})
		if len(u.Reasons) > failureReasonLimit {
			u.Reasons = u.Reasons[:failureReasonLimit]
		}
		if id := u.Reasons[0].logID; id > 0 {
			want[id] = u
		}
	}
	for i := range out.Users {
		pick(&out.Users[i])
	}
	pick(out.Unassigned)
	attach := func(l model.RelayLog) {
		u := want[l.ID]
		if u == nil || l.UserID != u.UserID {
			return
		}
		u.Sample = &AssistantFailureSample{LogID: strconv.FormatInt(l.ID, 10), Time: rng.failureTime(l.Time),
			Category: u.Reasons[0].Category, Status: l.ErrorStatus, Attempts: l.TotalAttempts, Stream: l.IsStream, UseTime: l.UseTime}
		delete(want, l.ID)
	}
	for _, l := range pending {
		attach(l)
	}
	if len(want) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	var rows []model.RelayLog
	q := db.GetReadDB().WithContext(ctx).Model(&model.RelayLog{}).
		Select("id, user_id, time, error_status, total_attempts, is_stream, use_time").
		Where("id IN ? AND time >= ? AND time < ? AND "+statsFailedSQL, ids, rng.Start, rng.End)
	if out.FilterUserID > 0 {
		q = q.Where("user_id = ?", out.FilterUserID)
	}
	if err := q.Limit(len(ids)).Scan(&rows).Error; err != nil {
		return err
	}
	for _, l := range rows {
		attach(l)
	}
	if len(want) > 0 {
		out.Notes = append(out.Notes, "部分样本已不可查，不能补猜日志 ID 或原因。")
	}
	return nil
}

func (out *AssistantFailureReport) failureCoverage(ctx context.Context, rng StatsRange) error {
	oldest, err := statsOldestLogTime(ctx)
	if err != nil {
		return err
	}
	if oldest > 0 {
		out.Oldest = rng.failureTime(oldest)
	}
	health, err := RelayLogQueueHealthGet()
	if err != nil {
		return err
	}
	out.Coverage = "retained"
	if oldest > rng.Start || oldest == 0 {
		out.Coverage = "partial"
		out.Notes = append(out.Notes, "全站最早留存统计未覆盖起点，只有留存范围内的数据。")
	}
	if !health.PersistenceEnabled || health.DroppedTotal > 0 {
		out.Coverage = "partial"
		out.Notes = append(out.Notes, "当前未开启日志持久化或进程曾丢弃日志，记录可能不全。")
	}
	if rng.Start%statsRollupBucketSeconds != 0 || rng.End%statsRollupBucketSeconds != 0 {
		// Hourly rollups cannot establish which side of an irregular boundary
		// an event belongs to. Only flag a shortfall if such buckets exist.
		conn := db.GetReadDB().WithContext(ctx)
		if statsRollupReady(conn) {
			var edges []int64
			for _, ts := range []int64{rng.Start, rng.End} {
				if ts%statsRollupBucketSeconds != 0 {
					edges = append(edges, ts-ts%statsRollupBucketSeconds)
				}
			}
			q := conn.Model(&model.StatsUsageRollup{}).Where("bucket_hour IN ?", edges)
			if out.FilterUserID > 0 {
				q = q.Where("user_id = ?", out.FilterUserID)
			}
			var hit []int64
			if err := q.Limit(1).Pluck("bucket_hour", &hit).Error; err != nil {
				return err
			}
			if len(hit) != 0 {
				out.Coverage = "partial"
				out.Notes = append(out.Notes, "边界小时存在已折叠请求，不能定位到秒；已排除这些不完整小时的汇总。")
			}
		}
	}
	if out.FoldedRequests > 0 {
		out.Notes = append(out.Notes, "折叠统计已计入请求和失败，但不含分类、重试或样本；这些证据只覆盖仍有明细的请求。")
	}
	switch {
	case out.Requests == 0 && (oldest == 0 || oldest >= rng.End):
		out.Coverage = "none"
		out.Notes = append(out.Notes, "没有可覆盖该时段的留存统计，不能据此声称零失败。")
	case out.Requests == 0:
		out.Notes = append(out.Notes, "在可查范围内没有匹配的计数请求，不能据此推断用户是否存在。")
	case out.Failed == 0:
		out.Notes = append(out.Notes, "可查请求中最终失败为零，无失败用户和失败样本。")
	}
	return nil
}
