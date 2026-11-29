package op

import (
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
)

func relayLogClientEmptyRequest(relayLog model.RelayLog) bool {
	return strings.EqualFold(strings.TrimSpace(relayLog.ErrorCode), model.RelayLogErrorCodeClientEmptyRequest) ||
		strings.Contains(strings.ToLower(relayLog.ErrorStrategy), model.RelayLogErrorStrategyLocalValidationPart)
}

func relayLogExcludedFromModelTelemetry(relayLog model.RelayLog) bool {
	if relayLogClientEmptyRequest(relayLog) {
		return true
	}
	strategy := strings.ToLower(relayLog.ErrorStrategy)
	code := strings.ToLower(strings.TrimSpace(relayLog.ErrorCode))
	if strings.Contains(strategy, "breaker_counted=false") {
		return true
	}
	if strings.Contains(strategy, "local_route_selection") {
		return true
	}
	// 用户×方案请求次数限制（next-1129b）：超限 429 同样是「上游一次都没打」的本地拒绝，
	// 不该进模型健康 / 排名 / 异常统计，否则被限流的用户会把某个模型「拉黑」。
	if strings.Contains(strategy, "local_request_limit") {
		return true
	}
	return code == "octopus_client_canceled" || code == "octopus_client_timeout" || code == "octopus_channel_circuit_open"
}
