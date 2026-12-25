package batchimage

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// upstreamError 是一次上游失败，带脱敏后的消息。
type upstreamError struct {
	Op         string
	StatusCode int
	// Code 是上游给的错误码串（如 INVALID_ARGUMENT）。
	Code string
	// Message 是**已脱敏**的消息，可以进日志与客户端。
	Message    string
	policyBody []byte // original structured HTTP error; not used in public diagnostics
}

func (e *upstreamError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("batch image: %s failed: upstream %d %s: %s", e.Op, e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("batch image: %s failed: upstream %d: %s", e.Op, e.StatusCode, e.Message)
}

// Temporary 报告这个错误是否值得重试。
//
// 只有 5xx 与 429 值得重试：4xx 里除了限流都是"请求本身不对"，
// 重试多少次都一样，还会把上游打得更狠。
func (e *upstreamError) Temporary() bool {
	return e.StatusCode >= 500 || e.StatusCode == http.StatusTooManyRequests
}

// newUpstreamError 从一次失败的响应造错误，并把上游消息压成一句话。
func newUpstreamError(op string, statusCode int, body []byte) *upstreamError {
	code, message := parseUpstreamErrorBody(body)
	if message == "" {
		message = "upstream returned status " + strconv.Itoa(statusCode)
	}
	return &upstreamError{Op: op, StatusCode: statusCode, Code: code, Message: message, policyBody: body}
}

// parseUpstreamErrorBody 从上游错误体里抠出 code 与 message。
//
// 上游的错误体有两层：Google 标准的 {"error":{"code":..,"message":..,"status":..}}
// 和网关层的 {"message":..}。两种都认，认不出来就返回空串（由调用方兜底）。
func parseUpstreamErrorBody(body []byte) (string, string) {
	if len(body) == 0 {
		return "", ""
	}
	var envelope struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil {
		if envelope.Error != nil {
			code := strings.TrimSpace(envelope.Error.Status)
			if code == "" && envelope.Error.Code != 0 {
				code = strconv.Itoa(envelope.Error.Code)
			}
			return code, sanitizeUpstreamMessage(envelope.Error.Message)
		}
		if strings.TrimSpace(envelope.Message) != "" {
			return "", sanitizeUpstreamMessage(envelope.Message)
		}
	}
	// 不是 JSON：把前 200 字节压成一行当消息，比"未知错误"有用得多。
	return "", sanitizeUpstreamMessage(string(body))
}

// sanitizeUpstreamMessage 把上游消息压成一句话并截断。
//
// 【为什么必须做】上游消息里可能回显我们的请求地址（含查询串）、也可能是一大段
// HTML。直接透给客户端既难看又可能泄漏渠道信息。
func sanitizeUpstreamMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return ""
	}
	// 压成单行：多行消息进日志会把后面的行污染成假日志。
	message = strings.Join(strings.Fields(message), " ")
	return truncateText(message, 500)
}
