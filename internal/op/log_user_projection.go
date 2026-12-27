package op

import (
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
)

func relayLogUserProjection(scope *model.RelayLogScope) bool {
	return scope != nil && scope.UserProjection
}

// Old pre-dispatch audit rows copied the candidate into both model columns.
// No client name survives there. Never reverse-map through today's settings.
// Both the logs and the narrow search index carry these three columns.
const legacyAuditModelSQL = "(error_code = '" + model.RelayLogErrorCodeRequestAuditBlocked + "' AND request_model_name = actual_model_name)"
const userRequestModelSQL = "CASE WHEN " + legacyAuditModelSQL + " THEN '' ELSE request_model_name END"

func userRequestModel(row *model.RelayLog) string {
	if row.ErrorCode == model.RelayLogErrorCodeRequestAuditBlocked && row.RequestModelName == row.ActualModelName {
		return ""
	}
	return row.RequestModelName
}

// RelayLogExportSummary keeps admin light exports compatible without exposing
// their routing identities in an authenticated user's summary.
func RelayLogExportSummary(row model.RelayLog, userProjection bool) model.RelayLogUserSummary {
	summary := RelayLogUserSummary(row)
	if !userProjection {
		// 管理员轻量导出仍拿全部真相：RelayLogUserSummary 已经按普通用户口径把
		// error_status/error_code/total_attempts/route_sticky_hit 降级过，这里改回原值。
		summary.RequestModelName = row.RequestModelName
		summary.ActualModelName = row.ActualModelName
		summary.BillingModel = row.BillingModel
		summary.ErrorStatus = row.ErrorStatus
		summary.ErrorCode = row.ErrorCode
		summary.TotalAttempts = row.TotalAttempts
		summary.RouteStickyHit = row.RouteStickyHit
	}
	return summary
}

// Only the matching copy is changed; persisted rows and billing snapshots remain intact.
func relayLogUserSearchProjection(row model.RelayLog) model.RelayLog {
	row.RequestModelName = userRequestModel(&row)
	row.ActualModelName = row.RequestModelName
	row.UpstreamResponseModel = ""
	row.ChannelId = 0
	row.ChannelName = ""
	row.UserName = ""
	row.Error = ""
	// 错误码/状态不能用原值参与用户侧关键词匹配：否则用搜索就能探测出真实
	// error_code（命不命中即真假），等于绕过了统一公开值的投影。
	row.ErrorCode = ""
	row.ErrorStatus = 0
	return row
}

func relayLogUserSearchCond(trimmed string) (string, []any) {
	// error_code 故意不在列：普通用户能搜 error_code 就等于能用「命中与否」
	// 探测真实上游错误码，统一公开值的投影就形同虚设。
	columns := []string{"request_api_key_name", userRequestModelSQL, "request_endpoint", "request_path", "session_key", "request_user_agent"}
	conditions := make([]string, 0, len(columns)+1)
	args := make([]any, 0, len(columns)+1)
	if id, err := strconv.ParseInt(trimmed, 10, 64); err == nil && id > 0 {
		conditions = append(conditions, "id = ?")
		args = append(args, id)
	}
	pattern := "%" + escapeLogEndpointLike(strings.ToLower(trimmed)) + "%"
	for _, column := range columns {
		conditions = append(conditions, "LOWER("+column+") LIKE ? ESCAPE '\\'")
		args = append(args, pattern)
	}
	return strings.Join(conditions, " OR "), args
}

// RelayLogMatchesScope is shared with live SSE so cache and stream filters agree.
func RelayLogMatchesScope(row model.RelayLog, scope *model.RelayLogScope) bool {
	return relayLogMatchScope(row, scope)
}
