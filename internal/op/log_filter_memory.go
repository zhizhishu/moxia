package op

import (
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
)

// relayLogErrorSQLCond is the legacy SQL predicate for an "error" severity log.
// It is only used for rows whose persisted severity is still 0 (backfill has not
// reached them). Classified rows — and every new write — use
// model.ClassifyRelayLogSeverity instead, which is Go's TrimSpace and matches
// the web getRelayLogSeverity. SQL TRIM strips spaces only, so this predicate
// is NOT identical to TrimSpace for tab/newline; that gap closes as each row
// is backfilled, and it never applied to strings the relay actually stores
// (those already passed TrimSpace on the way in).
// COALESCE guards nullable columns: NOT (NULL OR ...) is NULL, which would
// silently drop such rows from the warn/success filters and undercount them.
const relayLogErrorSQLCond = "(TRIM(COALESCE(error,'')) <> '' OR TRIM(COALESCE(error_code,'')) <> '' OR COALESCE(error_status,0) >= 400)"

// relayLogIsError reports whether a log counts as an error (the request failed).
func relayLogIsError(relayLog model.RelayLog) bool {
	return model.ClassifyRelayLogSeverity(relayLog) == model.RelayLogSeverityError
}

// relayLogSeverityValue classifies a log as "error" / "warn" / "success".
//   - error:   the request failed.
//   - warn:    it ultimately succeeded but took more than one channel attempt
//     (a retry/failover happened — TotalAttempts counts real attempts, i.e.
//     len(attempts) minus race losers marked AttemptMsgRacedOut).
//   - success: first-attempt success.
//
// Mirror of the web getRelayLogSeverity rule so client display and server filter
// agree. Every log maps to exactly one bucket, so the three counts sum to total.
func relayLogSeverityValue(relayLog model.RelayLog) string {
	return model.RelayLogSeverityLabel(model.ClassifyRelayLogSeverity(relayLog))
}

// relayLogPublicSeverityValue 是**普通用户可见**的三档取值：没有 warn。
// 重试/换渠道在公开视图里就是一次成功，不能靠 “warn” 反推出调度轨迹（B08）。
func relayLogPublicSeverityValue(relayLog model.RelayLog) string {
	return model.RelayLogSeverityLabel(model.ClassifyRelayLogPublicSeverity(relayLog))
}

// RelayLogSeverityValue is the shared success/warn/error bucket used by list,
// count, cache, and the live SSE tail so a streamed row cannot bypass the
// filter the page asked for.
func RelayLogSeverityValue(relayLog model.RelayLog) string {
	return relayLogSeverityValue(relayLog)
}

func relayLogMatchScope(relayLog model.RelayLog, scope *model.RelayLogScope) bool {
	if scope == nil {
		return true
	}
	matchRow := relayLog
	if scope.UserProjection {
		matchRow = relayLogUserSearchProjection(relayLog)
	}
	if scope.UserID > 0 && relayLog.UserID != scope.UserID {
		return false
	}
	if scope.APIKeyID > 0 && relayLog.APIKeyID != scope.APIKeyID {
		return false
	}
	if scope.RequestSource != "" && (scope.RequestSource != "mcp" || relayLog.RequestSource == nil || *relayLog.RequestSource != scope.RequestSource) {
		return false
	}
	if scope.Endpoint != "" && !relayLogEndpointMatches(relayLog.RequestEndpoint, scope.Endpoint, relayLog.ImageCount) {
		return false
	}
	if scope.Provider != "" && !relayLogProviderMatches(matchRow, scope.Provider) {
		return false
	}
	if scope.Model != "" && !relayLogModelMatches(matchRow, scope.Model) {
		return false
	}
	if scope.Severity != "" {
		value := relayLogSeverityValue(relayLog)
		if scope.UserProjection {
			// 用户范围的筛选必须发生在**公开投影语义**上：用真实 attempts 算出来的
			// warn 桶只有当于“重试过”的探测器，所以直接换成公开口径（无 warn）。
			value = relayLogPublicSeverityValue(relayLog)
		}
		if value != scope.Severity {
			return false
		}
	}
	if scope.RetriedOnly && !scope.UserProjection && relayLog.TotalAttempts <= 1 {
		return false
	}
	if scope.HideModelTest {
		if strings.HasPrefix(relayLog.RequestEndpoint, "model_test") {
			return false
		}
		if relayLog.RequestSource != nil && *relayLog.RequestSource == "model_test" {
			return false
		}
	}
	// 三态: nil 的行(上游没声明模型名)两个桶都不进, 不是"一致"也不是"不一致"。
	if scope.UpstreamModelMismatch != nil && !scope.UserProjection {
		if relayLog.UpstreamModelMismatch == nil || *relayLog.UpstreamModelMismatch != *scope.UpstreamModelMismatch {
			return false
		}
	}
	if scope.Search != "" && !relayLogSearchMatches(matchRow, scope.Search) {
		return false
	}
	return true
}

func relayLogSearchMatches(relayLog model.RelayLog, search string) bool {
	q := strings.ToLower(strings.TrimSpace(search))
	if q == "" {
		return true
	}

	if num, err := strconv.ParseInt(q, 10, 64); err == nil && num > 0 {
		if relayLog.ID == num || int64(relayLog.ChannelId) == num {
			return true
		}
	}

	if strings.Contains(strings.ToLower(relayLog.UserName), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.RequestAPIKeyName), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.RequestModelName), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.ActualModelName), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.UpstreamResponseModel), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.ChannelName), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.RequestEndpoint), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.RequestPath), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.SessionKey), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.Error), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.ErrorCode), q) {
		return true
	}
	if strings.Contains(strings.ToLower(relayLog.RequestUserAgent), q) {
		return true
	}
	return false
}

// relayLogModelMatches checks if the requested model or actual model equals the filter model (case-insensitive).
func relayLogModelMatches(relayLog model.RelayLog, filterModel string) bool {
	target := strings.ToLower(strings.TrimSpace(filterModel))
	if target == "" {
		return true
	}
	return strings.ToLower(strings.TrimSpace(relayLog.RequestModelName)) == target ||
		strings.ToLower(strings.TrimSpace(relayLog.ActualModelName)) == target
}
