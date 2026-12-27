package op

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

type MCPUsage struct {
	Calls  int64   `json:"calls"`
	Images int64   `json:"images"`
	Cost   float64 `json:"cost"`
	Failed int64   `json:"failed"`
}

type MCPToolUsage struct {
	Tool string `json:"tool"`
	MCPUsage
}

type MCPKeyUsage struct {
	APIKeyID   int    `json:"api_key_id"`
	Name       string `json:"name"`
	LastUsedAt int64  `json:"last_used_at"`
	LastClient string `json:"last_client"`
	MCPUsage
}

type MCPUserUsage struct {
	UserID         int            `json:"user_id"`
	Name           string         `json:"name"`
	LastUsedAt     int64          `json:"last_used_at"`
	LastAPIKeyID   int            `json:"last_api_key_id"`
	LastAPIKeyName string         `json:"last_api_key_name"`
	LastClient     string         `json:"last_client"`
	Tools          []MCPToolUsage `json:"tools"`
	MCPUsage
}

type MCPChannelUsage struct {
	ChannelID int    `json:"channel_id"`
	Name      string `json:"name"`
	MCPUsage
}

type MCPFailureGroup struct {
	Tool        string `json:"tool"`
	Error       string `json:"error"`
	Count       int64  `json:"count"`
	LastAt      int64  `json:"last_at"`
	SampleLogID int64  `json:"sample_log_id"`
}

type MCPStats struct {
	Totals       MCPUsage          `json:"totals"`
	PrevTotals   MCPUsage          `json:"prev_totals"`
	Bucket       string            `json:"bucket"`
	Starts       []int64           `json:"starts"`
	Series       []int64           `json:"series"`
	FailedSeries []int64           `json:"failed_series"`
	TopKeys      []MCPKeyUsage     `json:"top_keys"`
	TopUsers     []MCPUserUsage    `json:"top_users"`
	TopChannels  []MCPChannelUsage `json:"top_channels"`
	Failures     []MCPFailureGroup `json:"failures"`
	Recent       []model.RelayLog  `json:"recent"`
}

const mcpBreakdownLimit = 20

// MCPToolNameFromLog 同时识别历史图片回环和未进入回环的工具调用。
func MCPToolNameFromLog(row model.RelayLog) string {
	switch row.RequestEndpoint {
	case "images_generations":
		return "generate_image"
	case "images_edits":
		return "edit_image"
	case "mcp_list_image_models":
		return "list_image_models"
	}
	switch row.RequestPath {
	case "/v1/images/generations", "/mcp/generate_image":
		return "generate_image"
	case "/v1/images/edits", "/mcp/edit_image":
		return "edit_image"
	case "/mcp/list_image_models":
		return "list_image_models"
	}
	return strings.TrimPrefix(row.RequestEndpoint, "mcp_")
}

func (u *MCPUsage) add(row *model.RelayLog) {
	u.Calls++
	u.Images += int64(row.ImageCount)
	u.Cost += row.Cost
	if row.Error != "" {
		u.Failed++
	}
}

func (u *MCPUserUsage) addTool(tool string, row *model.RelayLog) {
	for i := range u.Tools {
		if u.Tools[i].Tool == tool {
			u.Tools[i].add(row)
			return
		}
	}
	item := MCPToolUsage{Tool: tool}
	item.add(row)
	u.Tools = append(u.Tools, item)
}

func MCPStatsGet(ctx context.Context, user model.User, days int) (MCPStats, error) {
	// Unix 秒半开区间：含当前这一秒，两期等长，时区切换不增减桶。
	return mcpStatsUntil(ctx, user, days, time.Now().Unix()+1)
}

func mcpStatsUntil(ctx context.Context, user model.User, days int, until int64) (MCPStats, error) {
	admin := user.IsAdmin()
	if (!admin && user.ID <= 0) || (days != 1 && days != 7 && days != 30) {
		return MCPStats{}, errors.New("invalid MCP statistics scope")
	}
	scope := model.RelayLogScope{RequestSource: "mcp"}
	if !admin {
		scope.UserID, scope.Redact, scope.UserProjection = user.ID, true, true
	}
	window := int64(days) * 86400
	since := until - window
	n, bucket := days, "day"
	if days == 1 {
		n, bucket = 24, "hour"
	}
	step := window / int64(n)
	out := MCPStats{
		Bucket: bucket, Starts: make([]int64, n), Series: make([]int64, n), FailedSeries: make([]int64, n),
		TopKeys: []MCPKeyUsage{}, TopUsers: []MCPUserUsage{}, TopChannels: []MCPChannelUsage{},
		Failures: []MCPFailureGroup{}, Recent: []model.RelayLog{},
	}
	for i := range out.Starts {
		out.Starts[i] = since + int64(i)*step
	}

	// 两期只扫一次轻列。先遇到的行就是该用户、Key、渠道或报错的真实最近记录。
	conn := db.GetDB().WithContext(ctx)
	query := func() *gorm.DB {
		q := conn.Model(&model.RelayLog{})
		return relayLogApplyScopeBase(q, &scope).Order("time DESC, id DESC")
	}
	cols := "id, time, api_key_id, request_api_key_name, request_user_agent, request_endpoint, request_path, " +
		"image_count, error, cost, final_input_cost, final_output_cost, final_cache_read_cost, final_cache_write_cost"
	if admin {
		cols += ", user_id, user_name, channel_id, channel_name"
	}
	rows, err := query().Where("time >= ? AND time < ?", since-window, until).Select(cols).Rows()
	if err != nil {
		return out, err
	}
	defer rows.Close()

	keys := make(map[int]*MCPKeyUsage)
	users := make(map[int]*MCPUserUsage)
	channels := make(map[int]*MCPChannelUsage)
	failures := make(map[[2]string]*MCPFailureGroup)
	var recentIDs []int64
	for rows.Next() {
		var row model.RelayLog
		if err := conn.ScanRows(rows, &row); err != nil {
			return out, err
		}
		// 交付后包装失败也可能已结算；老成功行没有总额时才回退到费用快照。
		if row.Cost == 0 && row.Error == "" {
			row.Cost = row.FinalInputCost + row.FinalOutputCost + row.FinalCacheReadCost + row.FinalCacheWriteCost
		}
		if row.Time < since {
			out.PrevTotals.add(&row)
			continue
		}
		if len(recentIDs) < 20 {
			recentIDs = append(recentIDs, row.ID)
		}
		out.Totals.add(&row)
		i := min(max(int((row.Time-since)/step), 0), n-1)
		out.Series[i]++
		tool := MCPToolNameFromLog(row)
		if row.Error != "" {
			out.FailedSeries[i]++
			errText := row.Error
			if scope.Redact {
				errText = RelayLogRedact(row).Error
			}
			msg := []rune(strings.Join(strings.Fields(errText), " "))
			summary := string(msg[:min(len(msg), 240)])
			key := [2]string{tool, summary}
			if failures[key] == nil {
				failures[key] = &MCPFailureGroup{Tool: tool, Error: summary, LastAt: row.Time, SampleLogID: row.ID}
			}
			failures[key].Count++
		}
		if keys[row.APIKeyID] == nil {
			keys[row.APIKeyID] = &MCPKeyUsage{
				APIKeyID: row.APIKeyID, Name: row.RequestAPIKeyName, LastUsedAt: row.Time, LastClient: row.RequestUserAgent,
			}
		}
		keys[row.APIKeyID].add(&row)
		if !admin {
			continue
		}
		if users[row.UserID] == nil {
			users[row.UserID] = &MCPUserUsage{
				UserID: row.UserID, Name: row.UserName, LastUsedAt: row.Time, LastClient: row.RequestUserAgent,
				LastAPIKeyID: row.APIKeyID, LastAPIKeyName: row.RequestAPIKeyName,
			}
		}
		users[row.UserID].add(&row)
		users[row.UserID].addTool(tool, &row)
		if row.ChannelId > 0 {
			if channels[row.ChannelId] == nil {
				channels[row.ChannelId] = &MCPChannelUsage{ChannelID: row.ChannelId, Name: row.ChannelName}
			}
			channels[row.ChannelId].add(&row)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}

	for _, key := range keys {
		out.TopKeys = append(out.TopKeys, *key)
	}
	for _, user := range users {
		slices.SortFunc(user.Tools, func(a, b MCPToolUsage) int {
			return cmp.Or(cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.Tool, b.Tool))
		})
		out.TopUsers = append(out.TopUsers, *user)
	}
	for _, ch := range channels {
		out.TopChannels = append(out.TopChannels, *ch)
	}
	for _, f := range failures {
		out.Failures = append(out.Failures, *f)
	}
	out.rank()

	// 只为本次统计中最新的 20 条取列表元数据；同一 scope 在回读时仍然生效。
	if len(recentIDs) > 0 {
		q := query().Where("id IN ?", recentIDs)
		if scope.UserProjection {
			q = q.Select("id, user_id, api_key_id, time, request_endpoint, request_path, request_source, image_count, " +
				"request_user_agent, " + userRequestModelSQL + " AS request_model_name, request_api_key_name, input_tokens, output_tokens, cache_hit_tokens, " +
				"cache_write_tokens, cache_input_tokens, cache_hit_rate, ftut, use_time, cost, error, error_code, error_status, " +
				"total_attempts, session_key, session_source, route_sticky_hit, is_stream, usage_source, usage_missing_reason, " +
				"access_plan_slug, access_plan_name, base_input_price, base_output_price")
		} else {
			q = q.Omit("request_content", "response_content", "upstream_request_body", "model_audit_report", "debug_info")
		}
		if err := q.Find(&out.Recent).Error; err != nil {
			return out, err
		}
		for i, row := range out.Recent {
			row = RelayLogOmitContent(row)
			if scope.Redact {
				row = RelayLogRedact(row)
				row.ActualModelName, row.BillingModel = row.RequestModelName, row.RequestModelName
			}
			out.Recent[i] = row
		}
	}
	return out, nil
}

func (s *MCPStats) rank() {
	slices.SortFunc(s.TopKeys, func(a, b MCPKeyUsage) int {
		return cmp.Or(cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.APIKeyID, b.APIKeyID))
	})
	slices.SortFunc(s.TopUsers, func(a, b MCPUserUsage) int {
		return cmp.Or(cmp.Compare(b.Cost, a.Cost), cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.UserID, b.UserID))
	})
	slices.SortFunc(s.TopChannels, func(a, b MCPChannelUsage) int {
		return cmp.Or(cmp.Compare(b.Cost, a.Cost), cmp.Compare(b.Calls, a.Calls), cmp.Compare(a.ChannelID, b.ChannelID))
	})
	slices.SortFunc(s.Failures, func(a, b MCPFailureGroup) int {
		return cmp.Or(cmp.Compare(b.LastAt, a.LastAt), cmp.Compare(b.Count, a.Count), cmp.Compare(b.SampleLogID, a.SampleLogID))
	})
	s.TopKeys = s.TopKeys[:min(len(s.TopKeys), 10)]
	s.TopUsers = s.TopUsers[:min(len(s.TopUsers), mcpBreakdownLimit)]
	s.TopChannels = s.TopChannels[:min(len(s.TopChannels), mcpBreakdownLimit)]
	s.Failures = s.Failures[:min(len(s.Failures), 20)]
}
