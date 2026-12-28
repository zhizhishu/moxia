package op

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

const (
	UserUsageRangeToday = "today"
	UserUsageRange7d    = "7d"
	UserUsageRange30d   = "30d"
	UserUsageRangeAll   = "all"

	// 「全部」时每天花费图只画最近 30 天（总数仍是全部）。
	userUsageAllChartDays = 30
	userUsageTopModels    = 5
)

func userUsageWindow(rangeKey string, now time.Time) (start int64, chartDays int, err error) {
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch rangeKey {
	case UserUsageRangeToday:
		return midnight.Unix(), 1, nil
	case UserUsageRange7d, "":
		return midnight.AddDate(0, 0, -6).Unix(), 7, nil
	case UserUsageRange30d:
		return midnight.AddDate(0, 0, -29).Unix(), 30, nil
	case UserUsageRangeAll:
		return 0, userUsageAllChartDays, nil
	default:
		return 0, 0, fmt.Errorf("invalid range, expected today, 7d, 30d or all")
	}
}

// UserUsage 算一个用户在一段时间里的用量：总数、每天花费、常用模型。
// 明细与待落库日志沿用模型排行口径；已折叠数据读同一快照内的小时汇总。
func UserUsage(userID int, rangeKey string, ctx context.Context) (model.UserUsageResponse, error) {
	return userUsageAt(userID, rangeKey, time.Now(), ctx)
}

func userUsageAt(userID int, rangeKey string, now time.Time, ctx context.Context) (model.UserUsageResponse, error) {
	if userID <= 0 {
		return model.UserUsageResponse{}, fmt.Errorf("invalid user id")
	}
	if _, err := UserGet(userID); err != nil {
		return model.UserUsageResponse{}, err
	}
	out, err := usageHistoryForRole("user_id", userID, rangeKey, now, ctx, true)
	out.UserID = userID
	return out, err
}

// relayUsageAt 按日志的某一列（user_id / api_key_id）汇总一段时间的用量。
// 用户「用量」页和 Key「用量」页共用这一套口径。
func relayUsageAt(column string, id int, rangeKey string, now time.Time, ctx context.Context) (model.UserUsageResponse, error) {
	return usageHistoryForRole(column, id, rangeKey, now, ctx, false)
}

func usageHistoryForRole(column string, id int, rangeKey string, now time.Time, ctx context.Context, admin bool) (model.UserUsageResponse, error) {
	match := func(l model.RelayLog) bool { return l.UserID == id }
	switch column {
	case "user_id":
	case "api_key_id":
		match = func(l model.RelayLog) bool { return l.APIKeyID == id }
	default:
		return model.UserUsageResponse{}, fmt.Errorf("invalid usage column %q", column)
	}
	start, chartDays, err := userUsageWindow(rangeKey, now)
	if err != nil {
		return model.UserUsageResponse{}, err
	}
	if rangeKey == "" {
		rangeKey = UserUsageRange7d
	}

	rollupName := publicRollupModelSQL
	if admin {
		rollupName = "model_name"
	}
	logs, rolled, err := relayUsageSnapshot(ctx, column, id, start, match, rollupName)
	if err != nil {
		return model.UserUsageResponse{}, err
	}

	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	days := make([]model.UserUsageDay, chartDays)
	dayIndex := make(map[string]int, chartDays)
	for i := 0; i < chartDays; i++ {
		d := today.AddDate(0, 0, i-(chartDays-1)).Format("2006-01-02")
		days[i] = model.UserUsageDay{Date: d}
		dayIndex[d] = i
	}

	out := model.UserUsageResponse{Range: rangeKey, Start: start, End: now.Unix()}
	models := make(map[string]*model.UserUsageModel)
	add := func(at int64, name string, requests, failed, input, output int64, cost float64) {
		out.RequestSuccess += requests - failed
		out.RequestFailed += failed
		out.InputTokens += input
		out.OutputTokens += output
		out.TotalCost += cost
		if i, ok := dayIndex[time.Unix(at, 0).In(loc).Format("2006-01-02")]; ok {
			days[i].Requests += requests
			days[i].Cost += cost
		}
		name = strings.TrimSpace(name)
		if name == "" {
			name = "unknown"
		}
		m := models[name]
		if m == nil {
			m = &model.UserUsageModel{Model: name}
			models[name] = m
		}
		m.Requests += requests
		m.Tokens += input + output
		m.Cost += cost
	}
	for _, l := range logs {
		if relayLogExcludedFromModelTelemetry(l) || !statsLogCounted(l) {
			continue
		}
		var failed int64
		if strings.TrimSpace(l.Error) != "" {
			failed = 1
		}
		name := strings.TrimSpace(userRequestModel(&l))
		if admin {
			name = modelRankRequestedModelName(l)
		} else if name == "" {
			name = "unknown"
		}
		add(l.Time, name, 1, failed, int64(l.InputTokens), int64(l.OutputTokens), modelRankLogCost(l))
	}
	for _, r := range rolled {
		add(r.BucketHour, r.ModelName, r.Requests, r.Failed, r.InputToken, r.OutputToken, r.TotalCost)
	}
	out.Daily = days
	out.TopModels = make([]model.UserUsageModel, 0, len(models))
	for _, m := range models {
		out.TopModels = append(out.TopModels, *m)
	}
	sort.Slice(out.TopModels, func(i, j int) bool {
		a, b := out.TopModels[i], out.TopModels[j]
		if a.Cost != b.Cost {
			return a.Cost > b.Cost
		}
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		return a.Model < b.Model
	})
	if len(out.TopModels) > userUsageTopModels {
		out.TopModels = out.TopModels[:userUsageTopModels]
	}
	return out, nil
}

func relayUsageSnapshot(ctx context.Context, column string, id int, start int64, match func(model.RelayLog) bool, rollupName string) ([]model.RelayLog, []model.StatsUsageRollup, error) {
	base := db.GetReadDB().WithContext(ctx)
	opts := &sql.TxOptions{}
	if base.Dialector.Name() != "sqlite" {
		opts.Isolation = sql.LevelRepeatableRead
	}
	for attempt := 0; attempt < statsRollupReadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		seq, candidates := relayUsagePending(start, match)
		var logs []model.RelayLog
		var rolled []model.StatsUsageRollup
		stable := false
		err := base.Transaction(func(tx *gorm.DB) error {
			q := tx.Model(&model.RelayLog{}).Select(
				"id", "time", "user_id", "request_model_name", "actual_model_name", "billing_model",
				"input_tokens", "output_tokens", "cost", "final_input_cost", "final_output_cost",
				"final_cache_read_cost", "final_cache_write_cost", "error", "error_code", "error_strategy", "api_key_id",
			).Where(column+" = ?", id)
			if start > 0 {
				q = q.Where("time >= ?", start)
			}
			if err := q.Find(&logs).Error; err != nil {
				return err
			}
			// 第一条 SELECT 已固定明细与汇总的快照。若复制队列时发生折叠，
			// 已删除的 ID 无法再用主表去重；丢弃本次读取，而不是少算或双计。
			stable = len(candidates) == 0 || (seq%2 == 0 && statsRollupSeq.Load() == seq)
			if !stable {
				return nil
			}
			pending, err := statsDedupePending(tx, candidates)
			if err != nil {
				return err
			}
			logs = append(logs, pending...)
			if !statsRollupReady(tx) {
				return nil
			}
			q = tx.Model(&model.StatsUsageRollup{}).Select("bucket_hour, "+rollupName+" AS model_name, "+
				"COALESCE(SUM(requests),0) AS requests, COALESCE(SUM(failed),0) AS failed, "+
				"COALESCE(SUM(input_token),0) AS input_token, COALESCE(SUM(output_token),0) AS output_token, "+
				"COALESCE(SUM(total_cost),0) AS total_cost").Where(column+" = ?", id)
			if start > 0 {
				q = q.Where("bucket_hour >= ?", start)
			}
			return q.Group("bucket_hour, " + rollupName).Scan(&rolled).Error
		}, opts)
		if err != nil {
			return nil, nil, err
		}
		if stable {
			return logs, rolled, nil
		}
	}
	return nil, nil, fmt.Errorf("usage snapshot changed during retention; retry")
}

func relayUsagePending(start int64, match func(model.RelayLog) bool) (uint64, []model.RelayLog) {
	// A flusher can briefly keep a committed ID in the queue. Take our copy
	// between flushes so even an immediate fold cannot leave a stale candidate.
	relayLogFlushLock.Lock()
	defer relayLogFlushLock.Unlock()
	seq := statsRollupSeq.Load()
	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()
	var pending []model.RelayLog
	for _, l := range relayLogCache.rows {
		if !match(l) || l.Time < start || relayLogExcludedFromModelTelemetry(l) || !statsLogCounted(l) {
			continue
		}
		// Never retain request/response bodies for the duration of the DB read.
		pending = append(pending, model.RelayLog{
			ID: l.ID, Time: l.Time, RequestModelName: l.RequestModelName, ActualModelName: l.ActualModelName,
			BillingModel: l.BillingModel, ErrorCode: l.ErrorCode,
			InputTokens: l.InputTokens, OutputTokens: l.OutputTokens, Cost: modelRankLogCost(l), Error: l.Error,
		})
	}
	return seq, pending
}
