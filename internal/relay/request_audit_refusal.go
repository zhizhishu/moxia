package relay

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

// request_audit_refusal.go — 请求前风控拦截的终态响应（方案 A：默认友好拒绝）。
//
// 判决发生在发包之前（blocksChannel / blocksAnyChannel），所以正常情况下客户端还没收到
// 任何字节。方案 A 参考 litellm proxy_server.py:13149-13230（MIT）
// `_passthrough_block_response` / `_stream_chat_passthrough_block`：回 HTTP 200 的
// assistant 消息 + finish_reason=content_filter + 零 usage，流式回本协议的 SSE 帧——
// 客户端把它当成「模型拒答」，不是一个该重试的错误。设置里写
// block_response_mode=http_400 则回到旧口径（400 + request_audit_blocked 错误体）。
//
// 例外：图片/视频/MJ/raw/异步这些独立入口一律走错误口径
// （writeRequestAuditBlockedPlain）。它们的客户端在 200 上期待二进制或任务 JSON，
// 把文案伪装成图片/任务只会让客户端解析出更坏的结果——「媒体客户端不解析文本」这条
// 不因文案设置而放宽。
//
// 已经提交过响应头（前几轮换家注入过 SSE 心跳 / prelude）时只能在流里补终态：友好档
// 写本协议的拒答帧，错误档写 in-band 错误帧——绝不把 JSON 拼进流里。

// requestAuditBlockOptions 是本次拦截回给客户端的方式与文案。
type requestAuditBlockOptions struct {
	mode    string
	message string
}

// blockResponseOptions 取本请求设置里生效的拦截口径。nil plan / nil cfg（设置读不到、
// 旧配置）按默认：友好拒绝 + DefaultBlockMessage——调用方不必层层判空。
func (p *requestAuditPlan) blockResponseOptions() requestAuditBlockOptions {
	if p == nil || p.cfg == nil {
		return requestAuditBlockOptions{
			mode:    requestaudit.BlockResponseModeFriendly,
			message: requestaudit.DefaultBlockMessage,
		}
	}
	return requestAuditBlockOptions{
		mode:    p.cfg.EffectiveBlockResponseMode(),
		message: p.cfg.EffectiveBlockMessage(),
	}
}

// friendlyAuditBlockInbound 报告这个入站协议有没有「友好拒答」的帧形状：只有三种聊天
// 协议有；其它协议（Gemini / embedding / raw）一律回错误口径，不猜它们的拒答长什么样。
func friendlyAuditBlockInbound(inboundType inbound.InboundType) bool {
	switch inboundType {
	case inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse, inbound.InboundTypeAnthropic:
		return true
	}
	return false
}

// writeRequestAuditBlockedWithOptions 写「本次请求被风控拦截」的终态响应（主链用，
// 知道入站协议与客户端要不要流式）。
func writeRequestAuditBlockedWithOptions(c *gin.Context, inboundType inbound.InboundType, requestModel string, isStream bool, opts requestAuditBlockOptions) {
	if c == nil {
		return
	}
	message := strings.TrimSpace(opts.message)
	if message == "" {
		message = requestaudit.DefaultBlockMessage
	}
	// 显式 http_400，或者这个协议本来就没有友好拒答的形状：都回错误口径。
	if opts.mode == requestaudit.BlockResponseModeHTTP400 || !friendlyAuditBlockInbound(inboundType) {
		writeRequestAuditBlockedError(c, inboundType, requestModel, message)
		return
	}
	writeRequestAuditBlockedFriendly(c, inboundType, requestModel, isStream, message)
}

// writeRequestAuditBlockedError 是旧口径的逐字行为，只把文案换成配置值：
// 头部未提交 → 400 + OpenAI 形状错误体（resp_ErrorAuditBlocked）；已经提交 → 按入站
// 协议写 in-band 错误帧（绝不把 JSON 拼进流里）。
func writeRequestAuditBlockedError(c *gin.Context, inboundType inbound.InboundType, requestModel string, message string) {
	if !c.Writer.Written() {
		resp_ErrorAuditBlocked(c, message)
		return
	}
	switch inboundType {
	case inbound.InboundTypeOpenAIResponse:
		writeResponsesFailedSSE(c, requestModel, requestAuditBlockedCode, message)
	case inbound.InboundTypeAnthropic:
		writeAnthropicErrorSSE(c, "invalid_request_error", message)
	case inbound.InboundTypeOpenAIChat:
		writeChatErrorSSE(c, requestAuditBlockedCode, message)
	}
}

// writeRequestAuditBlockedFriendly 写友好拒答：非流式回 HTTP 200 + 本协议的完整消息体，
// 流式回本协议的事件序列并以正常终态收尾（chat 的 [DONE]、responses 的
// response.incomplete + [DONE]、Anthropic 的 message_stop）。
//
// 已经提交过头的流（只有 SSE 才可能）只补帧、不改头；提交过头的非 SSE 响应状态行改不了，
// 只能把 JSON 追加进去再中止。
func writeRequestAuditBlockedFriendly(c *gin.Context, inboundType inbound.InboundType, requestModel string, isStream bool, message string) {
	committed := c.Writer.Written()
	now := time.Now()
	streamForm := isStream ||
		(committed && strings.Contains(strings.ToLower(c.Writer.Header().Get("Content-Type")), "text/event-stream"))
	if streamForm {
		if !committed {
			setDownstreamSSEHeadersCtx(c)
			c.Writer.WriteHeader(http.StatusOK)
		}
		switch inboundType {
		case inbound.InboundTypeOpenAIResponse:
			writeAuditRefusalResponsesStream(c, requestModel, message, now)
		case inbound.InboundTypeAnthropic:
			writeAuditRefusalAnthropicStream(c, requestModel, message, now)
		default:
			writeAuditRefusalChatStream(c, requestModel, message, now)
		}
		c.Writer.Flush()
		c.Abort()
		return
	}
	body := auditRefusalBody(inboundType, requestModel, message, now)
	if !committed {
		c.AbortWithStatusJSON(http.StatusOK, body)
		return
	}
	payload, err := json.Marshal(body)
	if err != nil {
		_ = c.Error(err)
		c.Abort()
		return
	}
	_, _ = c.Writer.Write(payload)
	c.Abort()
}

// auditRefusalID 造这条拦截响应的 id：id 前缀照三种协议各自的真实形状，后缀是同一个
// UnixNano——运维在客户端日志里一眼能看出这是本地造的拒答，而不是某个上游的响应。
func auditRefusalID(prefix string, now time.Time) string {
	return fmt.Sprintf("%s%d", prefix, now.UnixNano())
}

// auditRefusalBody 造非流式的拒答体：三个协议各一个形状（字段同各自的真实响应，
// 只把内容换成配置文案、finish/stop 原因改成内容过滤）。
func auditRefusalBody(inboundType inbound.InboundType, requestModel string, message string, now time.Time) gin.H {
	switch inboundType {
	case inbound.InboundTypeOpenAIResponse:
		return auditRefusalResponsesBody(
			auditRefusalID("resp_audit_", now),
			auditRefusalID("msg_audit_", now),
			requestModel, message, now.Unix(),
		)
	case inbound.InboundTypeAnthropic:
		return gin.H{
			"id": auditRefusalID("msg_audit_", now), "type": "message", "role": "assistant",
			"model": requestModel, "content": []gin.H{{"type": "text", "text": message}},
			"stop_reason": "refusal", "stop_sequence": nil,
			"usage": gin.H{"input_tokens": 0, "output_tokens": 0},
		}
	default:
		return gin.H{
			"id": auditRefusalID("chatcmpl-audit-", now), "object": "chat.completion",
			"created": now.Unix(), "model": requestModel,
			"choices": []gin.H{{
				"index": 0, "message": gin.H{"role": "assistant", "content": message},
				"finish_reason": "content_filter",
			}},
			"usage": gin.H{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
		}
	}
}

// auditRefusalResponsesBody 是 Responses 的完整拒答对象：status=incomplete +
// incomplete_details.reason=content_filter，正文同时给结构化 output 与 output_text。
func auditRefusalResponsesBody(responseID, itemID, requestModel, message string, createdAt int64) gin.H {
	return gin.H{
		"id": responseID, "object": "response", "created_at": createdAt,
		"status": "incomplete", "incomplete_details": gin.H{"reason": "content_filter"},
		"model":       requestModel,
		"output":      []gin.H{auditRefusalResponsesItem(itemID, "completed", message, true)},
		"output_text": message,
		"usage":       gin.H{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0},
	}
}

// auditRefusalResponsesItem 造 Responses 的输出项。withContent=false 是
// output_item.added 那个还没产出内容的 in_progress 项：content 是空数组，不是 null。
func auditRefusalResponsesItem(itemID, status, message string, withContent bool) gin.H {
	item := gin.H{
		"id": itemID, "type": "message", "role": "assistant",
		"status": status, "content": []gin.H{},
	}
	if withContent {
		item["content"] = []gin.H{{"type": "output_text", "text": message, "annotations": []gin.H{}}}
	}
	return item
}

// writeAuditRefusalFrame 写一帧 SSE；event 为空表示只有 data 行（OpenAI chat 的形状）。
// 写失败只记 c.Error（客户端多半已经断开），由调用方停止后续帧。
func writeAuditRefusalFrame(c *gin.Context, event string, body gin.H) bool {
	payload, err := json.Marshal(body)
	if err != nil {
		_ = c.Error(err)
		return false
	}
	if event == "" {
		_, err = fmt.Fprintf(c.Writer, "data: %s\n\n", payload)
	} else {
		_, err = fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, payload)
	}
	if err != nil {
		_ = c.Error(err)
		return false
	}
	return true
}

// writeAuditRefusalChatStream 是 OpenAI chat 的流式拒答：两片 delta（先正文、后
// finish_reason=content_filter + 零 usage），再补 [DONE]——与真实 chat 流的收尾一致。
func writeAuditRefusalChatStream(c *gin.Context, requestModel, message string, now time.Time) {
	id := auditRefusalID("chatcmpl-audit-", now)
	created := now.Unix()
	chunk := func(choices []gin.H) gin.H {
		return gin.H{
			"id": id, "object": "chat.completion.chunk",
			"created": created, "model": requestModel, "choices": choices,
		}
	}
	first := chunk([]gin.H{{
		"index":         0,
		"delta":         gin.H{"role": "assistant", "content": message},
		"finish_reason": nil,
	}})
	last := chunk([]gin.H{{
		"index":         0,
		"delta":         gin.H{},
		"finish_reason": "content_filter",
	}})
	last["usage"] = gin.H{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
	if !writeAuditRefusalFrame(c, "", first) || !writeAuditRefusalFrame(c, "", last) {
		return
	}
	_, _ = fmt.Fprint(c.Writer, "data: [DONE]\n\n")
}

// writeAuditRefusalResponsesStream 是 Responses 的流式拒答：八步事件序列
// （sequence_number 0..7）跑完一次完整的输出项生命周期，最后用 response.incomplete
// 带上与非流式同一份完整对象，再补 data: [DONE]（与 writeResponsesFailedSSE 同一个
// 收尾形状）。
func writeAuditRefusalResponsesStream(c *gin.Context, requestModel, message string, now time.Time) {
	responseID := auditRefusalID("resp_audit_", now)
	itemID := auditRefusalID("msg_audit_", now)
	createdAt := now.Unix()
	created := gin.H{
		"id": responseID, "object": "response", "created_at": createdAt,
		"status": "in_progress", "model": requestModel, "output": []gin.H{},
	}
	sequence := 0
	emit := func(event string, body gin.H) bool {
		body["type"] = event
		body["sequence_number"] = sequence
		sequence++
		return writeAuditRefusalFrame(c, event, body)
	}
	steps := []struct {
		event string
		body  gin.H
	}{
		{"response.created", gin.H{"response": created}},
		{"response.output_item.added", gin.H{
			"output_index": 0,
			"item":         auditRefusalResponsesItem(itemID, "in_progress", "", false),
		}},
		{"response.content_part.added", gin.H{
			"item_id": itemID, "output_index": 0, "content_index": 0,
			"part": gin.H{"type": "output_text", "text": "", "annotations": []gin.H{}},
		}},
		{"response.output_text.delta", gin.H{
			"item_id": itemID, "output_index": 0, "content_index": 0, "delta": message,
		}},
		{"response.output_text.done", gin.H{
			"item_id": itemID, "output_index": 0, "content_index": 0, "text": message,
		}},
		{"response.content_part.done", gin.H{
			"item_id": itemID, "output_index": 0, "content_index": 0,
			"part": gin.H{"type": "output_text", "text": message, "annotations": []gin.H{}},
		}},
		{"response.output_item.done", gin.H{
			"output_index": 0,
			"item":         auditRefusalResponsesItem(itemID, "completed", message, true),
		}},
		{"response.incomplete", gin.H{
			"response": auditRefusalResponsesBody(responseID, itemID, requestModel, message, createdAt),
		}},
	}
	for _, step := range steps {
		if !emit(step.event, step.body) {
			return
		}
	}
	_, _ = fmt.Fprint(c.Writer, "data: [DONE]\n\n")
}

// writeAuditRefusalAnthropicStream 是 Anthropic 的流式拒答：message_start →
// content_block_start → content_block_delta → content_block_stop → message_delta
// （stop_reason=refusal）→ message_stop。Anthropic 流没有 [DONE] 哨兵。
func writeAuditRefusalAnthropicStream(c *gin.Context, requestModel, message string, now time.Time) {
	start := gin.H{
		"id": auditRefusalID("msg_audit_", now), "type": "message", "role": "assistant",
		"model": requestModel, "content": []gin.H{},
		"stop_reason": nil, "stop_sequence": nil,
		"usage": gin.H{"input_tokens": 0, "output_tokens": 0},
	}
	steps := []struct {
		event string
		body  gin.H
	}{
		{"message_start", gin.H{"type": "message_start", "message": start}},
		{"content_block_start", gin.H{
			"type": "content_block_start", "index": 0,
			"content_block": gin.H{"type": "text", "text": ""},
		}},
		{"content_block_delta", gin.H{
			"type": "content_block_delta", "index": 0,
			"delta": gin.H{"type": "text_delta", "text": message},
		}},
		{"content_block_stop", gin.H{"type": "content_block_stop", "index": 0}},
		{"message_delta", gin.H{
			"type":  "message_delta",
			"delta": gin.H{"stop_reason": "refusal", "stop_sequence": nil},
			"usage": gin.H{"output_tokens": 0},
		}},
		{"message_stop", gin.H{"type": "message_stop"}},
	}
	for _, step := range steps {
		if !writeAuditRefusalFrame(c, step.event, step.body) {
			return
		}
	}
}

// writeRequestAuditBlockedPlain 是主链之外那些独立转发入口（图片 / raw / 视频 / MJ /
// 异步）共用的拦截响应：**永远是错误口径**，不随 block_response_mode 变成 200——媒体
// 客户端要的是二进制/任务 JSON，不是一句文案。头部未提交时就是 400 JSON（文案用配置
// 值）；已经提交过 SSE 心跳时退化成 in-band 错误帧（Content-Type 不是 SSE 就什么也不补，
// 宁少写不写坏）。
func writeRequestAuditBlockedPlain(c *gin.Context, plan *requestAuditPlan) {
	if c == nil {
		return
	}
	message := strings.TrimSpace(plan.blockResponseOptions().message)
	if message == "" {
		message = requestaudit.DefaultBlockMessage
	}
	if !c.Writer.Written() {
		resp_ErrorAuditBlocked(c, message)
		return
	}
	if strings.Contains(strings.ToLower(c.Writer.Header().Get("Content-Type")), "text/event-stream") {
		writeChatErrorSSE(c, requestAuditBlockedCode, message)
	}
}

// resp_ErrorAuditBlocked 用 400 原样形状回客户端（风控命中属客户端内容问题，
// 与「风控不救原样退回」四条规则同族；不用 5xx 避免客户端盲目重试）。
func resp_ErrorAuditBlocked(c *gin.Context, message string) {
	c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
		"error": gin.H{
			"type":    "invalid_request_error",
			"code":    requestAuditBlockedCode,
			"message": message,
		},
	})
}
