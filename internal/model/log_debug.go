package model

import "strings"

// 日志模式（log_mode）：普通 / 调试。
//
// 普通（默认）：运行日志只打 warn 及以上；中继日志保留 HTTP 失败记录。
// 调试：运行日志打到 debug；中继日志在失败记录之外附加协议与选路信息。
//
// 🔴 调试只是「多看」，不是「多做」：它不改发往上游的任何字节（头、头序、TLS、body），
// 不改路由（优先/轮询照旧），不改计费。所有采集都发生在请求发出之后的只读副本上。
const (
	// 日志模式：normal（普通，默认）/ debug（调试）。即时生效，不用重启。
	SettingKeyLogMode SettingKey = "log_mode"
	// 调试模式开着多少小时后自动回到普通（0 = 不自动关，最长 168）。默认 24。
	SettingKeyLogDebugAutoOffHours SettingKey = "log_debug_auto_off_hours"
	// 调试模式这一次是什么时候打开的（Unix 秒，0 = 没开）。由服务端在切到调试时写入，
	// 与上面的小时数一起算出自动关闭的时刻。
	SettingKeyLogDebugSince SettingKey = "log_debug_since"
)

const (
	LogModeNormal = "normal"
	LogModeDebug  = "debug"

	// DefaultLogDebugAutoOffHours：调试模式默认 24 小时后自动回到普通，防止忘关。
	DefaultLogDebugAutoOffHours = "24"
	// MaxLogDebugAutoOffHours：自动关闭最长 7 天。0 = 不自动关。
	MaxLogDebugAutoOffHours = 168
)

// 调试元数据预算与 HTTP 错误文档分开；后者在采集和日志排队时按实际字节计量。
const (
	RelayLogDebugMaxCalls        = 12        // 最多 12 次完整协议记录；HTTP 失败另计
	RelayLogDebugMaxHeaders      = 64        // 每组请求头/响应头最多 64 个
	RelayLogDebugMaxHeaderValue  = 512       // 单个头的值最多 512 字节
	RelayLogDebugMaxRouteTrace   = 4 * 1024  // 选路说明最多 4KB
	RelayLogDebugMaxNotes        = 8         // 每次调用最多 8 条备注
	RelayLogDebugMaxRoutes       = 8         // 最多记 8 次选路（正常 / 回退 / 救援重选）
	RelayLogDebugMaxTotalBytes   = 48 * 1024 // 不含错误文档的调试元数据预算
	RelayLogDebugRetentionDays   = 3         // 调试详情只留 3 天，过期只清这一列，日志本身照常保留
	RelayLogDebugHeaderHiddenTag = "[已隐藏]"
)

// RelayLogDebugInfo 是 HTTP 失败记录和可选的调试明细。
// 仅管理员详情和完整导出可见；列表、实时流、摘要及普通用户读取都不带。
type RelayLogDebugInfo struct {
	// InboundHeaders 是客户端发给我们的请求头（既有管理员详情契约；不用于出站认证材料遮蔽）。
	InboundHeaders []RelayLogDebugHeader `json:"inbound_headers,omitempty"`
	// Routes 是选路决定：哪个分组、优先还是轮询、候选顺序和原因。
	Routes []RelayLogDebugRoute `json:"routes,omitempty"`
	// Calls 是已记录的上游 HTTP 调用，按发出顺序。普通模式仅包含失败。
	Calls []RelayLogDebugCall `json:"calls,omitempty"`
	// Timing 是整次请求的分段耗时（毫秒；-1 = 没测到）。
	Timing RelayLogDebugTiming `json:"timing"`
	// Truncated 表示有明细缺失；具体的失败文档状态见各调用的 ErrorBodyState。
	Truncated bool `json:"truncated,omitempty"`
	// DroppedCalls 是超出采集上限没记下的调用次数。
	DroppedCalls int `json:"dropped_calls,omitempty"`
}

type RelayLogDebugHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// DedupeRelayLogDebugHeaders collapses case-insensitive duplicate header names
// into one record while preserving first-seen order and distinct value order.
// Older persisted debug rows and manually built diagnostic lists can carry
// case-variant duplicates; every diagnostic output should emit one key per name.
func DedupeRelayLogDebugHeaders(headers []RelayLogDebugHeader) []RelayLogDebugHeader {
	if len(headers) == 0 {
		return nil
	}
	out := make([]RelayLogDebugHeader, 0, len(headers))
	index := make(map[string]int, len(headers))
	values := make([]map[string]struct{}, 0, len(headers))
	for _, h := range headers {
		key := strings.ToLower(strings.TrimSpace(h.Name))
		if key == "" {
			key = h.Name
		}
		if i, ok := index[key]; ok {
			if h.Value == "" || out[i].Value == RelayLogDebugHeaderHiddenTag {
				continue
			}
			if h.Value == RelayLogDebugHeaderHiddenTag {
				out[i].Value = RelayLogDebugHeaderHiddenTag
				continue
			}
			if _, dup := values[i][h.Value]; dup {
				continue
			}
			values[i][h.Value] = struct{}{}
			if out[i].Value == "" {
				out[i].Value = h.Value
			} else {
				out[i].Value += ", " + h.Value
			}
			continue
		}
		index[key] = len(out)
		seen := map[string]struct{}{}
		if h.Value != "" {
			seen[h.Value] = struct{}{}
		}
		values = append(values, seen)
		out = append(out, h)
	}
	return out
}

type RelayLogDebugRoute struct {
	// Stage：primary = 正常选路；fallback = 路由规则的回退池。
	Stage     string `json:"stage"`
	GroupID   int    `json:"group_id,omitempty"`
	GroupName string `json:"group_name,omitempty"`
	// Mode：fill_first（优先）/ spread（轮询）/ 其它原样。
	Mode       string `json:"mode"`
	Sticky     bool   `json:"sticky,omitempty"`
	Candidates int    `json:"candidates"`
	// Trace 是负载均衡器给出的候选排序说明（优先级、层级、负载、失败数、粘性）。
	Trace string `json:"trace,omitempty"`
}

type RelayLogDebugCall struct {
	ChannelID   int    `json:"channel_id"`
	ChannelName string `json:"channel_name,omitempty"`
	// ChannelKeyID 只记 Key 的编号，绝不记 Key 本身。
	ChannelKeyID int    `json:"channel_key_id,omitempty"`
	Method       string `json:"method,omitempty"`
	// URL 已去掉查询串里的凭据。
	URL string `json:"url,omitempty"`
	// StartMs 是相对请求开始的毫秒偏移；HeaderMs 是从发出到收到响应头的耗时。
	StartMs  int64 `json:"start_ms"`
	HeaderMs int64 `json:"header_ms"`
	Status   int   `json:"status,omitempty"`
	// RequestHeaders 是发往上游的请求头快照（发出后只读；认证材料在截断前整值隐藏）。
	RequestHeaders  []RelayLogDebugHeader `json:"request_headers,omitempty"`
	ResponseHeaders []RelayLogDebugHeader `json:"response_headers,omitempty"`
	// Error 是这次调用在拿到响应头之前的错误（连接失败、超时等）。
	Error string `json:"error,omitempty"`
	// ErrorBody 是获授权的原文或已保留的前缀。只有 complete 且正文缺省时表示已读到空响应。
	// not_read / read_error / unsupported_encoding / non_text 无可用正文；incomplete /
	// size_limit / row_limit 可能有片段。历史记录缺状态时不能推断是否完整。
	ErrorBody      string `json:"error_body,omitempty"`
	ErrorBodyState string `json:"error_body_state,omitempty"`
	// Notes 是这次调用之后网关做了什么（同 Key 改发、降级等）。
	Notes []string `json:"notes,omitempty"`
}

type RelayLogDebugTiming struct {
	TotalMs       int64 `json:"total_ms"`
	BeforeSendMs  int64 `json:"before_send_ms"` // 请求开始 → 第一次发往上游
	HeaderWaitMs  int64 `json:"header_wait_ms"` // 最后一次调用：发出 → 响应头
	FirstTokenMs  int64 `json:"first_token_ms"` // 请求开始 → 首字
	GenerationMs  int64 `json:"generation_ms"`  // 首字 → 结束
	UpstreamCalls int   `json:"upstream_calls"` // 一共发了几次上游请求
}
