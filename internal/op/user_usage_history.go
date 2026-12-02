package op

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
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
// 与 computeModelRequestRank 同一个口径：库里的日志 + 还没落库的内存日志，
// 同样跳过 relayLogExcludedFromModelTelemetry 排除的行，花费用 modelRankLogCost。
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
	out, err := relayUsageAt("user_id", userID, rangeKey, now, ctx)
	out.UserID = userID
	return out, err
}

// relayUsageAt 按日志的某一列（user_id / api_key_id）汇总一段时间的用量。
// 用户「用量」页和 Key「用量」页共用这一套口径。
func relayUsageAt(column string, id int, rangeKey string, now time.Time, ctx context.Context) (model.UserUsageResponse, error) {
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

	var dbLogs []model.RelayLog
	query := db.GetDB().WithContext(ctx).
		Model(&model.RelayLog{}).
		Select(
			"id", "time", "user_id",
			"request_model_name", "actual_model_name", "billing_model",
			"input_tokens", "output_tokens",
			"cost", "final_input_cost", "final_output_cost", "final_cache_read_cost", "final_cache_write_cost",
			"error", "error_code", "error_strategy", "api_key_id",
		).
		Where(column+" = ?", id)
	if start > 0 {
		query = query.Where("time >= ?", start)
	}
	if err := query.Find(&dbLogs).Error; err != nil {
		return model.UserUsageResponse{}, err
	}

	seen := make(map[int64]struct{}, len(dbLogs))
	logs := make([]model.RelayLog, 0, len(dbLogs))
	for _, l := range dbLogs {
		seen[l.ID] = struct{}{}
		logs = append(logs, l)
	}
	relayLogCacheLock.Lock()
	for _, l := range relayLogCache {
		if !match(l) || l.Time < start {
			continue
		}
		if _, ok := seen[l.ID]; ok {
			continue
		}
		logs = append(logs, l)
	}
	relayLogCacheLock.Unlock()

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
	for _, l := range logs {
		if relayLogExcludedFromModelTelemetry(l) {
			continue
		}
		cost := modelRankLogCost(l)
		if strings.TrimSpace(l.Error) == "" {
			out.RequestSuccess++
		} else {
			out.RequestFailed++
		}
		out.InputTokens += int64(l.InputTokens)
		out.OutputTokens += int64(l.OutputTokens)
		out.TotalCost += cost

		if i, ok := dayIndex[time.Unix(l.Time, 0).In(loc).Format("2006-01-02")]; ok {
			days[i].Requests++
			days[i].Cost += cost
		}
		name := modelRankRequestedModelName(l)
		m := models[name]
		if m == nil {
			m = &model.UserUsageModel{Model: name}
			models[name] = m
		}
		m.Requests++
		m.Tokens += int64(l.InputTokens) + int64(l.OutputTokens)
		m.Cost += cost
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
