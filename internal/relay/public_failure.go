package relay

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/utils/snowflake"
)

// 统一对外报错（2026-12 拍板）与请求 ID 的唯一出处。
//
// 产品口径：凡「上游类失败」——上游 429/5xx、上游鉴权/资源问题（401/403/404…）、
// 上游超时/断连、全部候选失败、救援窗口耗尽——一律投影成 HTTP 503（响应头已提交
// 时改成协议正确的流内错误事件），Anthropic 形状 overloaded_error、OpenAI 形状
// server_error + service_unavailable，并在响应头/错误文案里带上这条请求持久日志
// 的 ID。只有客户端自己的问题照实返回：请求格式/参数（400/422 类）、上下文超长、
// 内容政策拒绝、本网关自己的鉴权/限额/配额拒绝。
//
// 为什么统一而不是继续透传上游状态码：上游 401/403/404 与 429 是**我们这一侧**的
// 供应商问题，透传给终端用户既没有可操作价值，又把「网关在替谁背锅」暴露成调用方
// 自己的错误。统一的 503 + request id 让客户端只做一件事：稍后重试并凭 id 追问。
const (
	// publicFailureStatus 是上游类失败对外统一的 HTTP 状态码。
	publicFailureStatus = http.StatusServiceUnavailable
	// publicFailureCode 是上游类失败对外统一的错误码。
	publicFailureCode = dbmodel.RelayLogPublicErrorCodeUnavailable
	// publicFailureMessage 是上游类失败对外统一的固定短文：不含任何上游身份/原文。
	publicFailureMessage = "Service temporarily unavailable, please retry later."
	// requestIDHeader* 是两种协议各自约定的请求 ID 响应头。两个都写：Anthropic
	// SDK 读 request-id，OpenAI SDK 读 x-request-id，多写一个不影响任何客户端。
	requestIDHeaderAnthropic = "request-id"
	requestIDHeaderOpenAI    = "x-request-id"
)

// requestLogIDContextKey 是本请求持久日志 ID 在 gin 上下文里的键。在 handler 入口
// 预分配一次，随后由 metrics / 预选路日志 / 错误投影共用，保证「响应头 / 错误文案 /
// 日志行」三处是同一个 ID（不是进程内递增的实时状态 ID）。
const requestLogIDContextKey = "relay_request_log_id"

// unifiedPublicErrors 报告「统一对外报错」档位是否生效。
func unifiedPublicErrors() bool {
	return upstreamErrorBodyMode() == dbmodel.UpstreamErrorBodyModeUnified
}

// resolveUpstreamErrorBodyMode 是 upstream_error_body_mode 的纯判定（便于表驱动验收）：
// 显式设置 redacted_upstream / custom_message / moxia_standard 保持旧行为（兼容），
// unified 是新口径；读不到设置或值非法（含旧品牌写法）一律按 unified 处理——绝不能因为
// 一次设置读取失败就回退到「外露上游状态码」的旧策略（B03）。
func resolveUpstreamErrorBodyMode(value string, readErr error) string {
	if readErr != nil {
		return dbmodel.UpstreamErrorBodyModeUnified
	}
	if value = strings.TrimSpace(value); value == "custom_message" || value == "redacted_upstream" ||
		value == dbmodel.UpstreamErrorBodyModeUnified || dbmodel.IsMoxiaStandardErrorBodyMode(value) {
		return value
	}
	return dbmodel.UpstreamErrorBodyModeUnified
}

// ensureRelayRequestLogID 返回本请求的持久日志 ID，没有就现在分配一个并挂到上下文。
func ensureRelayRequestLogID(c *gin.Context) int64 {
	if c == nil {
		return 0
	}
	if value, ok := c.Get(requestLogIDContextKey); ok {
		if id, ok := value.(int64); ok && id > 0 {
			return id
		}
	}
	id := snowflake.GenerateID()
	c.Set(requestLogIDContextKey, id)
	return id
}

// relayRequestLogID 只读地取本请求的持久日志 ID（0 = 还没分配）。
func relayRequestLogID(c *gin.Context) int64 {
	if c == nil {
		return 0
	}
	if value, ok := c.Get(requestLogIDContextKey); ok {
		if id, ok := value.(int64); ok && id > 0 {
			return id
		}
	}
	return 0
}

// formatRelayRequestID 把日志 ID 序列化成字符串：JS 的 Number 存不下 64 位
// 雪花 ID，必须按字符串穿过 wire 与前端。
func formatRelayRequestID(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

// relayRequestIDString 是本请求对外的 request id 字符串（空 = 还没分配）。
func relayRequestIDString(c *gin.Context) string {
	return formatRelayRequestID(relayRequestLogID(c))
}

// publicFailureMessageFor 在固定短文后附上 request id；没有 ID 时只返回短文。
func publicFailureMessageFor(requestID string) string {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return publicFailureMessage
	}
	return publicFailureMessage + " (request id: " + requestID + ")"
}

// anthropicErrorTypeFor 把网关内部的错误分类翻成 Anthropic 的错误类型词汇。
// 统一投影（503）在 Anthropic 协议里就是 overloaded_error——它是最标准的
// "服务暂不可用，稍后重试"事件类型，SDK 会按可重试错误处理。
func anthropicErrorTypeFor(status int, typ string) string {
	switch status {
	case publicFailureStatus:
		return "overloaded_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	}
	switch typ {
	case "invalid_request_error", "authentication_error", "permission_error", "not_found_error",
		"rate_limit_error", "api_error", "overloaded_error", "insufficient_quota":
		return typ
	}
	if status >= 400 && status < 500 {
		return "invalid_request_error"
	}
	return "api_error"
}

// writePublicRequestIDHeader 在响应头未提交时写上 request id（两个协议头都写）。
// 已提交后 header 写不进去也不报错，调用方仍能从错误文案里拿到同一个 ID。
func writePublicRequestIDHeader(c *gin.Context, requestID string) {
	if c == nil || c.Writer == nil || requestID == "" {
		return
	}
	c.Header(requestIDHeaderAnthropic, requestID)
	c.Header(requestIDHeaderOpenAI, requestID)
}

// writeAnthropicErrorJSON 是预流（响应头未提交）阶段的 Anthropic 原生错误体：
// {"type":"error","error":{"type":...,"message":...}}。此前 /v1/messages 走的是网关
// 自己的 {code,error_code,message}，Anthropic SDK 解析不出来只能显示 unknown error。
func writeAnthropicErrorJSON(c *gin.Context, status int, errType string, message string) {
	if c == nil || c.Writer == nil {
		return
	}
	body := anthropicStreamErrorBody{Type: "error"}
	body.Error.Type = errType
	body.Error.Message = message
	payload, err := json.Marshal(body)
	if err != nil {
		payload = []byte(`{"type":"error","error":{"type":"api_error","message":"upstream request failed"}}`)
	}
	c.Data(status, "application/json; charset=utf-8", payload)
}

// publicFailureProjection 是「上游类失败」对普通用户的统一 (status, type, code, message)。
func publicFailureProjection(requestID string) (int, string, string, string) {
	return publicFailureStatus, "server_error", publicFailureCode, publicFailureMessageFor(requestID)
}

// writeRawOpenAIHTTPError is the pre-upgrade / video-create terminal response.
// The raw metrics row already owns the ID; never mint a second one for the wire.
func writeRawOpenAIHTTPError(c *gin.Context, err error, s clientErrorScope, gateExhausted bool) (int, string) {
	if !unifiedPublicErrors() {
		// Explicit legacy modes retain the original diagnostic scope and envelope.
		s = clientErrorScope{Secrets: s.Secrets}
	}
	status, typ, code, message := relayErrorResponseFor(err, s)
	if gateExhausted {
		status, typ, code, message = http.StatusTooManyRequests, channelRateLimitedType, channelRateLimitedCode, channelRateLimitedMessage
		c.Header("Retry-After", strconv.Itoa(channelRateLimitedRetryAfterSeconds))
	}
	writePublicRequestIDHeader(c, s.RequestID)
	writeRelayErrorPreStream(c, inbound.InboundTypeOpenAIChat, status, typ, code, message)
	return status, code
}

// writeRelayUnavailablePreStream 是「上游未被触达的 503」（无可用渠道/选路失败）的
// 唯一写出口：统一档位下与上游 5xx 同一个投影 + 同一个 request id；旧档位保持原样。
func writeRelayUnavailablePreStream(c *gin.Context, inboundType inbound.InboundType, message string) {
	requestID := relayRequestIDString(c)
	if unifiedPublicErrors() {
		status, typ, code, msg := publicFailureProjection(requestID)
		writePublicRequestIDHeader(c, requestID)
		writeRelayErrorPreStream(c, inboundType, status, typ, code, msg)
		return
	}
	writeRelayErrorPreStream(c, inboundType, publicFailureStatus, "api_error", "no_available_channel", message)
}
