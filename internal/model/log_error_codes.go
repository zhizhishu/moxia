package model

import "strings"

const (
	RelayLogErrorCodeClientEmptyRequest      = "client_empty_request"
	RelayLogErrorCodeCursorEmptyProbe        = "cursor_empty_probe"
	RelayLogErrorStrategyLocalValidation     = "local_validation;upstream_forwarded=false;billable=false;stats_counted=false"
	RelayLogErrorStrategyLocalCursorProbe    = "local_validation;cursor_empty_probe=true;upstream_forwarded=false;billable=false;stats_counted=false"
	RelayLogErrorStrategyLocalValidationPart = "local_validation"
	// RelayLogErrorCodeRouteUnresolved marks a request that died BEFORE any channel was
	// attempted (the model mapped to no usable route group, or the group held no channels).
	// Nothing was forwarded upstream, so an audit log is the operator's only record.
	//
	// 前缀是现行产品名（moxia_*）。改名前的 octopus_* 值仍然存在历史行里，
	// 读侧一律用 RelayLogErrorCodeIsRouteUnresolved / RelayLogErrorCodeIsRequestUnparsable /
	// RelayLogErrorCodeIsModelNotSupported 判定，不要直接比较字符串。
	RelayLogErrorCodeRouteUnresolved = "moxia_route_unresolved"
	// RelayLogErrorCodeRouteUnresolvedLegacy 是改名前的同一个内部错误码，只用于读历史行。
	RelayLogErrorCodeRouteUnresolvedLegacy = "octopus_route_unresolved"
	// RelayLogErrorStrategyRouteSelectionPart is the marker op.relayLogExcludedFromModelTelemetry
	// already matches on, keeping these pre-attempt rows out of model health telemetry.
	RelayLogErrorStrategyRouteSelectionPart = "local_route_selection"
	// RelayLogErrorCodeRequestUnparsable marks a request whose body could not be read or
	// parsed at all (over the size cap, or malformed). Nothing was forwarded and not even a
	// model name was recoverable, so the audit row is the operator's only trace.
	RelayLogErrorCodeRequestUnparsable = "moxia_request_unparsable"
	// RelayLogErrorCodeRequestUnparsableLegacy 是改名前的同一个内部错误码，只用于读历史行。
	RelayLogErrorCodeRequestUnparsableLegacy = "octopus_request_unparsable"
	// RelayLogErrorCodeModelNotSupported marks a request the calling API key's
	// supported_models allow-list refused. Same posture as the route-selection rows: the
	// request never reached an upstream, so an audit log is the only clue an operator gets.
	RelayLogErrorCodeModelNotSupported = "moxia_model_not_supported"
	// RelayLogErrorCodeModelNotSupportedLegacy 是改名前的同一个内部错误码，只用于读历史行。
	RelayLogErrorCodeModelNotSupportedLegacy = "octopus_model_not_supported"
	// RelayLogErrorCodeRequestLimited marks a request refused by the user×plan
	// 「请求次数限制」(N minutes at most M times, next-1129b). Nothing was forwarded, no
	// quota was spent, and the row carries no usage: it is the operator's only trace that
	// somebody is hitting their own limit (面向前端的字样就是 request_limited)。
	RelayLogErrorCodeRequestLimited      = "request_limited"
	RelayLogErrorCodeRequestAuditBlocked = "moxia_request_audit_blocked"
	// RelayLogErrorStrategyLocalRequestLimit is the strategy string of that row:
	// local_request_limit + reason=request_limited + the same "上游未被触达 / 不计费 /
	// 不进统计" 标记。op.relayLogExcludedFromModelTelemetry 认这个前缀，因此它不会
	// 污染模型健康 / 排名的统计口径。
	RelayLogErrorStrategyLocalRequestLimit     = "local_request_limit;reason=request_limited;upstream_forwarded=false;billable=false;stats_counted=false"
	RelayLogErrorStrategyLocalRequestLimitPart = "local_request_limit"
)

// 本地（我们自己产生、不是上游回的）错误码里会被写进 relay_logs.error_code 的几个。
// 现行写 moxia_*，历史行里是改名前的 octopus_*；读侧一律过 IsLocalErrorCode，不重写历史正文。
const (
	RelayLogErrorCodeClientCanceled           = "moxia_client_canceled"
	RelayLogErrorCodeClientCanceledLegacy     = "octopus_client_canceled"
	RelayLogErrorCodeClientTimeout            = "moxia_client_timeout"
	RelayLogErrorCodeClientTimeoutLegacy      = "octopus_client_timeout"
	RelayLogErrorCodeChannelCircuitOpen       = "moxia_channel_circuit_open"
	RelayLogErrorCodeChannelCircuitOpenLegacy = "octopus_channel_circuit_open"
	RelayLogErrorCodeNoAvailableChannel       = "moxia_no_available_channel"
	RelayLogErrorCodeNoAvailableChannelLegacy = "octopus_no_available_channel"
)

// IsLocalErrorCode reports whether code is the given local error code in either its
// current (moxia_*) or pre-rename (octopus_*) spelling. Callers pass the pair from the
// constants above; both spellings describe the SAME row, so history keeps working
// without rewriting a single audit body.
func IsLocalErrorCode(code, current, legacy string) bool {
	code = strings.TrimSpace(code)
	return code == current || code == legacy
}

// RelayLogErrorCodeIsRouteUnresolved / RelayLogErrorCodeIsRequestUnparsable /
// RelayLogErrorCodeIsModelNotSupported 是那三个「上游一次都没打」的内部错误码唯一的
// 读侧口径：现行写法与历史写法都算。
func RelayLogErrorCodeIsRouteUnresolved(code string) bool {
	return IsLocalErrorCode(code, RelayLogErrorCodeRouteUnresolved, RelayLogErrorCodeRouteUnresolvedLegacy)
}

func RelayLogErrorCodeIsRequestUnparsable(code string) bool {
	return IsLocalErrorCode(code, RelayLogErrorCodeRequestUnparsable, RelayLogErrorCodeRequestUnparsableLegacy)
}

func RelayLogErrorCodeIsModelNotSupported(code string) bool {
	return IsLocalErrorCode(code, RelayLogErrorCodeModelNotSupported, RelayLogErrorCodeModelNotSupportedLegacy)
}
