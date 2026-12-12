// requestaudit/block_response.go — 请求前拦截时回给客户端的方式与文案（方案 A）。
//
// 参考 litellm proxy_server.py:13149-13230（MIT）`_passthrough_block_response` 与
// `_stream_chat_passthrough_block`：发上游之前就被拦下的请求回 HTTP 200 的 assistant
// 消息、`finish_reason: "content_filter"`、零 usage，流式回 SSE 帧——客户端把这当成一次
// 正常的「模型拒答」，而不是一个要重试的错误。默认就走这一档；管理员仍可按设置回到
// 旧的 400 错误体（block_response_mode=http_400）。
//
// 这里只放设置形状、默认值与归一化；真正写响应帧在 relay/request_audit_refusal.go
// （那是 gin 的事，requestaudit 包不引 gin）。
package requestaudit

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// BlockResponseModeFriendly 是默认口径：HTTP 200 + assistant 文案（流式回 SSE 帧）。
	BlockResponseModeFriendly = "friendly_refusal"
	// BlockResponseModeHTTP400 是旧口径：HTTP 400 + request_audit_blocked 错误体。
	BlockResponseModeHTTP400 = "http_400"
	// DefaultBlockMessage 是没配 block_message 时回给客户端的文案：中文、中性、
	// 不带任何上游/规则/渠道细节。
	DefaultBlockMessage = "触发违规，无法生成内容"
	// MaxBlockMessageRunes 是 block_message 的字符上限：这是给人看的一句话，写超了
	// 就是配置写错了，读侧直接拒收而不是悄悄截断。
	MaxBlockMessageRunes = 500
)

// normalizeBlockResponse 归一化并校验拦截响应口径（ParseConfig 调用）：
//   - 方式去空白、大小写不敏感；空值 = 默认友好拒绝，写错的值直接拒（别在运行时猜，
//     猜错就是把「要 400」的配置静默变成 200）；
//   - 文案只去空白，空值 = DefaultBlockMessage；超过 MaxBlockMessageRunes 拒收。
//
// 不把默认值写回结构体：空值保持空，"旧配置解析后逐字不变" 的对照（DeepEqual / JSON
// 黄金样本）才不会被升级漂移。
func (c *Config) normalizeBlockResponse() error {
	if c == nil {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(c.BlockResponseMode))
	switch mode {
	case "", BlockResponseModeFriendly, BlockResponseModeHTTP400:
	default:
		return fmt.Errorf("%w: block_response_mode must be friendly_refusal or http_400", ErrInvalidConfig)
	}
	c.BlockResponseMode = mode
	c.BlockMessage = strings.TrimSpace(c.BlockMessage)
	if utf8.RuneCountInString(c.BlockMessage) > MaxBlockMessageRunes {
		return fmt.Errorf("%w: block_message must be at most 500 characters", ErrInvalidConfig)
	}
	return nil
}

// EffectiveBlockResponseMode 是生效的拦截响应方式：nil 或空值 = 友好拒绝（默认），
// 调用方不必先判空。手写的 Config（测试、调用方直构）没走 ParseConfig 也按同一口径读。
func (c *Config) EffectiveBlockResponseMode() string {
	if c == nil {
		return BlockResponseModeFriendly
	}
	if mode := strings.ToLower(strings.TrimSpace(c.BlockResponseMode)); mode != "" {
		return mode
	}
	return BlockResponseModeFriendly
}

// EffectiveBlockMessage 是生效的拦截文案：nil 或空值 = DefaultBlockMessage。
func (c *Config) EffectiveBlockMessage() string {
	if c == nil {
		return DefaultBlockMessage
	}
	if message := strings.TrimSpace(c.BlockMessage); message != "" {
		return message
	}
	return DefaultBlockMessage
}
