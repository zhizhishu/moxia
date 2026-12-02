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

// writeNonStreamJSONError appends a JSON error body to a non-stream (application/json)
// response whose head was already committed by blank-line keepalives. Written after the
// leading insignificant whitespace, the whole body stays valid JSON, so the client parses
// a normal error object instead of choking on a spliced SSE event.
func writeNonStreamJSONError(c *gin.Context, code, message string) {
	payload, err := json.Marshal(gin.H{"error": gin.H{"message": message, "type": "upstream_error", "code": code}})
	if err != nil {
		payload = []byte(`{"error":{"message":"upstream error","type":"upstream_error"}}`)
	}
	_, _ = c.Writer.Write(payload)
	c.Writer.Flush()
}
