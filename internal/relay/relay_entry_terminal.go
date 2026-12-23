package relay

import (
	"encoding/json"

	"github.com/gin-gonic/gin"
)

// 渠道级硬限流闸门的终态常量（见 balancer.AdmitChannelGate 与 Handler 收尾路径）。
// channel_rate_limited 是“本次请求一次都没发出去，因为渠道并发位/RPM 名额满了”的
// 唯一口径：调用方据此按限流节奏排队重试，而不是把渠道当成坏上游。
const (
	channelRateLimitedCode              = "channel_rate_limited"
	channelRateLimitedMessage           = "all channels busy (rpm/concurrency limit), please retry shortly"
	channelRateLimitedType              = "rate_limit_error"
	channelRateLimitedRetryAfterSeconds = 1
)

// nonStreamJSONKeepaliveContextKey 是「这条响应的 body 已经被换行保活提交成 JSON」的
// 请求级事实。它挂在 gin 上下文而不是某次尝试的 relayRequest 上：竞速的各个 racer 各自
// 持一份 relayRequest 副本，但下游 writer 只有一个——谁写出换行，最终收尾都必须写 JSON
// 错误体，不能把 SSE 帧拼进 application/json。
const nonStreamJSONKeepaliveContextKey = "relay_non_stream_json_keepalive"

// writeNonStreamJSONError appends a JSON error body to a non-stream (application/json)
// response whose head was already committed by blank-line keepalives. Written after the
// leading insignificant whitespace, the whole body stays valid JSON, so the client parses
// a normal error object instead of choking on a spliced SSE event.
//
// 头已经提交，HTTP 状态码改不了，所以错误体必须自带本请求的 request id（响应头已写不
// 进去）：在线调用方仍能凭它查日志/追问（B04）。返回真实写结果，收尾路径据此记
// 「错误帧已发/写失败」，不得先标已发再写（B10）。
func writeNonStreamJSONError(c *gin.Context, code, message string) bool {
	body := gin.H{"message": message, "type": "upstream_error", "code": code}
	if requestID := relayRequestIDString(c); requestID != "" {
		body["request_id"] = requestID
	}
	payload, err := json.Marshal(gin.H{"error": body})
	if err != nil {
		payload = []byte(`{"error":{"message":"upstream error","type":"upstream_error"}}`)
	}
	if _, werr := c.Writer.Write(payload); werr != nil {
		return false
	}
	c.Writer.Flush()
	return true
}
