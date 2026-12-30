package op

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
)

// 只按已记录的本地码分类。SQL 和未落库队列共用这张有限的表，不能按任意
// error_code 分组（可能含上游原文，组数也不受控）。状态只作观察，不作归因。
var assistantFailureKinds = []struct {
	label string
	codes []string
}{
	{"客户端取消", []string{model.RelayLogErrorCodeClientCanceled, model.RelayLogErrorCodeClientCanceledLegacy}},
	{"管理员终止", []string{"moxia_request_canceled"}},
	{"客户端超时", []string{model.RelayLogErrorCodeClientTimeout, model.RelayLogErrorCodeClientTimeoutLegacy}},
	{"未选中可用路由", []string{model.RelayLogErrorCodeRouteUnresolved, model.RelayLogErrorCodeRouteUnresolvedLegacy}},
	{"无可用渠道", []string{model.RelayLogErrorCodeNoAvailableChannel, model.RelayLogErrorCodeNoAvailableChannelLegacy}},
	{"渠道熔断", []string{model.RelayLogErrorCodeChannelCircuitOpen, model.RelayLogErrorCodeChannelCircuitOpenLegacy}},
	{"请求解析失败", []string{model.RelayLogErrorCodeRequestUnparsable, model.RelayLogErrorCodeRequestUnparsableLegacy}},
	{"请求模型不在允许范围", []string{model.RelayLogErrorCodeModelNotSupported, model.RelayLogErrorCodeModelNotSupportedLegacy}},
	{"请求审查拦截", []string{model.RelayLogErrorCodeRequestAuditBlocked}},
	{"请求次数受限", []string{model.RelayLogErrorCodeRequestLimited}},
	{"上游响应流异常，断点未知", []string{"moxia_upstream_stream_error"}},
}

const (
	failureRecovered = "recovered"
	failureFolded    = "folded"
	failureSuccess   = "success"
	failureUnknown   = "原因未记录或未识别"
)

func assistantFailureLabel(key string) string {
	switch key {
	case "429":
		return "记录状态 429，原因未定"
	case "4xx":
		return "其他 4xx，原因未定"
	case "5xx":
		return "记录状态 5xx，原因未定"
	}
	if i, err := strconv.Atoi(key); err == nil && i >= 0 && i < len(assistantFailureKinds) {
		return assistantFailureKinds[i].label
	}
	return failureUnknown
}

func assistantFailureBucket(l model.RelayLog) string {
	if !statsLogFailed(l) {
		if l.Severity == model.RelayLogSeverityWarn || l.Severity == model.RelayLogSeverityUnset && l.TotalAttempts > 1 {
			return failureRecovered
		}
		return failureSuccess
	}
	code := strings.TrimSpace(l.ErrorCode)
	for i, group := range assistantFailureKinds {
		if len(group.codes) == 2 && model.IsLocalErrorCode(code, group.codes[0], group.codes[1]) ||
			len(group.codes) == 1 && code == group.codes[0] {
			return strconv.Itoa(i)
		}
	}
	switch {
	case l.ErrorStatus == 429:
		return "429"
	case l.ErrorStatus >= 400 && l.ErrorStatus <= 499:
		return "4xx"
	case l.ErrorStatus >= 500 && l.ErrorStatus <= 599:
		return "5xx"
	default:
		return "unknown"
	}
}

// 只有编译时固定的错误码和桶号进入表达式；工具参数一律绑定。先判最终失败，
// 再分已救回，重试过但最终失败的请求只算一次失败。旧行沿用统计的兜底规则。
func assistantFailureBucketSQL() string {
	var b strings.Builder
	b.WriteString("CASE WHEN " + statsFailedSQL + " THEN CASE")
	for i, group := range assistantFailureKinds {
		fmt.Fprintf(&b, " WHEN TRIM(error_code) IN ('%s') THEN '%d'", strings.Join(group.codes, "','"), i)
	}
	b.WriteString(" WHEN error_status = 429 THEN '429' WHEN error_status BETWEEN 400 AND 499 THEN '4xx'" +
		" WHEN error_status BETWEEN 500 AND 599 THEN '5xx' ELSE 'unknown' END")
	fmt.Fprintf(&b, " WHEN severity = %d OR (severity = %d AND total_attempts > 1) THEN '%s' ELSE '%s' END",
		model.RelayLogSeverityWarn, model.RelayLogSeverityUnset, failureRecovered, failureSuccess)
	return b.String()
}

// 在同一统计快照内同时取得全量用户计数、分类和各桶的一条代表 ID。
// owner 是 statsAggQuery 的 MAX(数值列) 槽；直接读取 int64 的 row.Owner，
// 不经过 statsAggregate 的 int 转换。折叠表没有样本、错误码或重试轨迹。
func assistantFailureSpec(rng StatsRange, userID int) (statsAggSpec, error) {
	spec, err := statsAggSpecFor(StatsByUser, rng)
	if err != nil {
		return spec, err
	}
	spec.k2, spec.rk2 = assistantFailureBucketSQL(), "'"+failureFolded+"'"
	spec.name, spec.rname, spec.owner = "''", "''", "id"
	if userID > 0 {
		spec.extraWhere = " AND user_id = ?"
		spec.rExtraWhere = spec.extraWhere
		spec.extraArgs = []any{userID}
		spec.pendingAllow = func(l model.RelayLog) bool { return l.UserID == userID }
	}
	// 折叠的 UTC 小时不能切开。开头的残桶已被 bucket_hour >= Start 排除，
	// 末尾也只取完整小时，不能把范围外请求算进来。两条查询共用绑定参数。
	if rng.End%statsRollupBucketSeconds != 0 {
		spec.extraWhere += " AND time < ?"
		spec.rExtraWhere += fmt.Sprintf(" AND bucket_hour + %d <= ?", statsRollupBucketSeconds)
		spec.extraArgs = append(spec.extraArgs, rng.End)
	}
	return spec, nil
}
