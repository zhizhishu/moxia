// reply_guard_sse.go — 流式护栏的 SSE 半场（从 reply_guard_writer.go 拆出，守住单文件行数）：
// 事件切分、三协议增量分类、按通道扣留与终态帧合成。上游事件只在整帧原样放行时写下游；
// 工具调用/签名等结构化帧整帧直通（对照 nemo-guardrails buffer.py:299，Apache-2.0）；
// 心跳（纯注释 / ping）立即写出且不冲刷 pending，其它非文本事件先放出扣留再原样写出。
package relay

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

// replyGuardStreamBufferLimit 是单事件缓冲上限：超过还没有分隔符说明上游坏了，
// 原样写出并转 passing，绝不让一个坏流把内存吃穿。
const replyGuardStreamBufferLimit = 32 << 20

type replyGuardSSEFrame struct {
	name    string
	data    string
	hasData bool
}

// splitReplyGuardSSE 切出最早的完整事件（"\n\n" 或 "\r\n\r\n" 结尾）。
func splitReplyGuardSSE(buf []byte) (raw, rest []byte, ok bool) {
	end, size := bytes.Index(buf, []byte("\n\n")), 2
	if crlf := bytes.Index(buf, []byte("\r\n\r\n")); crlf >= 0 && (end < 0 || crlf < end) {
		end, size = crlf, 4
	}
	if end < 0 {
		return
	}
	return buf[:end+size], buf[end+size:], true
}

// parseReplyGuardSSEFrame 按 SSE 行语义取 event 名与 data（多行 data 用 "\n" 拼）。
func parseReplyGuardSSEFrame(raw []byte) replyGuardSSEFrame {
	frame := replyGuardSSEFrame{}
	var data strings.Builder
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		field, value := line, []byte(nil)
		if index := bytes.IndexByte(line, ':'); index >= 0 {
			field, value = line[:index], line[index+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		switch string(field) {
		case "event":
			frame.name = string(value)
		case "data":
			if frame.hasData {
				data.WriteByte('\n')
			}
			data.Write(value)
			frame.hasData = true
		}
	}
	frame.data = data.String()
	return frame
}

// replyGuardSSEIsPing 报告心跳帧：没有 data 行（纯注释/空块）或 ping 事件。
func replyGuardSSEIsPing(frame replyGuardSSEFrame) bool {
	if !frame.hasData || frame.name == "ping" {
		return true
	}
	if frame.name != "" || !strings.Contains(frame.data, "\"ping\"") {
		return false
	}
	var probe struct {
		Type string `json:"type"`
	}
	return json.Unmarshal([]byte(frame.data), &probe) == nil && probe.Type == "ping"
}

func (w *replyGuardWriter) streamWriteLocked(p []byte) error {
	w.buf = append(w.buf, p...)
	for !w.stopped {
		raw, rest, ok := splitReplyGuardSSE(w.buf)
		if !ok {
			break
		}
		w.buf = rest
		if err := w.handleSSEEventLocked(raw); err != nil {
			return err
		}
	}
	if !w.stopped && len(w.buf) > replyGuardStreamBufferLimit {
		overflow := w.buf
		w.buf, w.mode = nil, replyGuardPassing
		if err := w.releaseLocked(true); err != nil {
			return err
		}
		return w.outLocked(overflow)
	}
	return nil
}

func (w *replyGuardWriter) outLocked(raw []byte) error {
	if w.stopped || len(raw) == 0 {
		return nil
	}
	_, err := w.ResponseWriter.Write(raw)
	return err
}

func (w *replyGuardWriter) emitFrameLocked(raw []byte) { _, _ = w.ResponseWriter.Write(raw) }

func (w *replyGuardWriter) emitPendingLocked(event replyGuardPending) error {
	if event.text != "" {
		if event.kind == replyGuardContent {
			w.contentEmitted = true
		}
		if w.protocol == inbound.InboundTypeOpenAIResponse {
			w.responsesPart += event.text
		}
	}
	return w.outLocked(event.raw)
}

// releaseLocked 从队首放出事件：all=false 时只放「通道累计 rune − 队首结束点 ≥ hold」
// 的（即永远压住最后 hold 个 rune，hold=0 立即放），all=true 放净。
func (w *replyGuardWriter) releaseLocked(all bool) error {
	hold := w.guard.HoldRunes()
	for len(w.pending) > 0 && (all || w.runes-w.pending[0].end >= hold) {
		event := w.pending[0]
		w.pending = w.pending[1:]
		w.held = w.held[len(event.text):]
		if err := w.emitPendingLocked(event); err != nil {
			return err
		}
	}
	if all {
		w.held = ""
	}
	return nil
}

func (w *replyGuardWriter) passEventLocked(raw []byte) error {
	if err := w.releaseLocked(true); err != nil {
		return err
	}
	return w.outLocked(raw)
}

func (w *replyGuardWriter) scanSegmentLocked(text string, kind replyGuardTextKind) bool {
	matched, ruleID, ruleName, start := w.guard.Match(text, kind == replyGuardReasoning)
	if !matched {
		return false
	}
	w.stopStreamLocked(text, start, kind, ruleID, ruleName)
	return true
}

// textEventLocked 处理一段同通道文本：切通道先放净，窗口命中就停，否则入队再按 hold 放行。
func (w *replyGuardWriter) textEventLocked(key string, kind replyGuardTextKind, text string, raw []byte) error {
	if w.channel != "" && w.channel != key {
		if err := w.releaseLocked(true); err != nil {
			return err
		}
	}
	if w.channel != key {
		w.channel, w.runes = key, 0
		w.held, w.responsesPart = "", ""
	}
	window := w.held + text
	if matched, ruleID, ruleName, start := w.guard.Match(window, kind == replyGuardReasoning); matched {
		w.stopStreamLocked(window, start, kind, ruleID, ruleName)
		return nil
	}
	w.runes += utf8.RuneCountInString(text)
	w.held += text
	w.pending = append(w.pending, replyGuardPending{raw: bytes.Clone(raw), text: text, kind: kind, end: w.runes})
	return w.releaseLocked(false)
}

// emptyTextEventLocked 是「只有 role / 空 delta / 未开思考链扫描的 reasoning」事件：
// 队列为空时直接透传不滞留（避免关闭思考链扫描时纯思考帧积压），队列非空时挂在当前通道尾部保序。
func (w *replyGuardWriter) emptyTextEventLocked(raw []byte) error {
	if len(w.pending) == 0 {
		return w.outLocked(raw)
	}
	if w.channel == "" {
		w.channel = "c" + strconv.Itoa(w.chatIndex)
	}
	w.pending = append(w.pending, replyGuardPending{raw: bytes.Clone(raw), kind: replyGuardContent, end: w.runes})
	return w.releaseLocked(false)
}

func (w *replyGuardWriter) handleSSEEventLocked(raw []byte) error {
	frame := parseReplyGuardSSEFrame(raw)
	if replyGuardSSEIsPing(frame) {
		return w.outLocked(raw)
	}
	switch w.protocol {
	case inbound.InboundTypeOpenAIResponse:
		return w.handleResponsesEventLocked(frame, raw)
	case inbound.InboundTypeAnthropic:
		return w.handleAnthropicEventLocked(frame, raw)
	default:
		return w.handleChatEventLocked(frame, raw)
	}
}

func (w *replyGuardWriter) handleChatEventLocked(frame replyGuardSSEFrame, raw []byte) error {
	if !frame.hasData || strings.TrimSpace(frame.data) == "[DONE]" {
		return w.passEventLocked(raw)
	}
	var chunk replyGuardChatChunk
	if json.Unmarshal([]byte(frame.data), &chunk) != nil {
		return w.passEventLocked(raw)
	}
	if len(chunk.ID) > 0 {
		w.chatID = chunk.ID
	}
	if len(chunk.Created) > 0 {
		w.chatCreated = chunk.Created
	}
	if len(chunk.Model) > 0 {
		w.chatModel = chunk.Model
	}
	if len(chunk.Choices) == 0 {
		return w.passEventLocked(raw)
	}
	mixed := len(chunk.Choices) > 1
	for _, choice := range chunk.Choices {
		if rawJSONPresentRelay(choice.FinishReason) || rawJSONPresentRelay(choice.Delta["tool_calls"]) ||
			rawJSONPresentRelay(choice.Delta["function_call"]) {
			mixed = true
		}
	}
	if mixed {
		// 单 choice 的终态/工具帧仍要接上已扣留的窗口（末帧补上被切开的词）；
		// 多 choice 或通道不同才退回单段扫描。
		windowed := len(chunk.Choices) == 1
		for _, choice := range chunk.Choices {
			w.chatIndex = choice.Index
			content, _ := replyGuardJSONString(choice.Delta["content"])
			reasoning, field := replyGuardChatReasoning(choice.Delta)
			if content != "" && w.scanChatTextLocked("c"+strconv.Itoa(choice.Index), replyGuardContent, content, windowed) {
				return nil
			}
			if w.guard.ChecksReasoning() && reasoning != "" {
				w.chatReasoningField = field
				if w.scanChatTextLocked("r"+strconv.Itoa(choice.Index), replyGuardReasoning, reasoning, windowed) {
					return nil
				}
			}
		}
		return w.passEventLocked(raw)
	}
	choice := chunk.Choices[0]
	w.chatIndex = choice.Index
	content, _ := replyGuardJSONString(choice.Delta["content"])
	reasoning, field := replyGuardChatReasoning(choice.Delta)
	if !w.guard.ChecksReasoning() {
		reasoning = ""
	}
	if content != "" && reasoning != "" {
		// 两段同时出现 = other：各自单扫，不拼窗口。
		w.chatReasoningField = field
		if w.scanSegmentLocked(content, replyGuardContent) || w.scanSegmentLocked(reasoning, replyGuardReasoning) {
			return nil
		}
		return w.passEventLocked(raw)
	}
	if content != "" {
		return w.textEventLocked("c"+strconv.Itoa(choice.Index), replyGuardContent, content, raw)
	}
	if reasoning != "" {
		w.chatReasoningField = field
		return w.textEventLocked("r"+strconv.Itoa(choice.Index), replyGuardReasoning, reasoning, raw)
	}
	return w.emptyTextEventLocked(raw)
}

func (w *replyGuardWriter) responseParts(idx int) *replyGuardParts {
	if w.doneParts == nil {
		w.doneParts = make(map[int]*replyGuardParts)
	}
	if w.doneParts[idx] == nil {
		w.doneParts[idx] = &replyGuardParts{content: replyGuardSlots{}, summary: replyGuardSlots{}}
	}
	return w.doneParts[idx]
}

func (w *replyGuardWriter) handleResponsesEventLocked(frame replyGuardSSEFrame, raw []byte) error {
	var event replyGuardResponsesEvent
	if json.Unmarshal([]byte(frame.data), &event) != nil {
		return w.passEventLocked(raw)
	}
	if event.SequenceNumber != nil && (!w.seqSeen || *event.SequenceNumber > w.seq) {
		w.seq, w.seqSeen = *event.SequenceNumber, true
	}
	eventType := event.Type
	if eventType == "" {
		eventType = frame.name
	}
	w.maxOutputIndex = max(w.maxOutputIndex, event.OutputIndex)
	switch eventType {
	case "response.created", "response.in_progress":
		if event.Response != nil {
			w.responsesID, w.responsesModel, w.responsesCreated = event.Response.ID, event.Response.Model, event.Response.CreatedAt
		}
	case "response.output_item.done":
		if w.doneItems == nil {
			w.doneItems = replyGuardSlots{}
		}
		w.doneItems[event.OutputIndex] = event.Item
		delete(w.doneParts, event.OutputIndex)
	case "response.content_part.done":
		w.responseParts(event.OutputIndex).content[event.ContentIndex] = event.Part
	case "response.reasoning_summary_part.done":
		w.responseParts(event.OutputIndex).summary[event.SummaryIndex] = event.Part
	case "response.output_text.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		kind, index := replyGuardContent, event.ContentIndex
		if eventType != "response.output_text.delta" {
			if !w.guard.ChecksReasoning() {
				break
			}
			kind = replyGuardReasoning
		}
		w.summaryDelta = eventType == "response.reasoning_summary_text.delta"
		if w.summaryDelta {
			index = event.SummaryIndex
		}
		w.itemID, w.outputIndex, w.contentIndex = event.ItemID, event.OutputIndex, index
		key := eventType + ":" + event.ItemID + ":" + strconv.Itoa(event.OutputIndex) + ":" + strconv.Itoa(index)
		return w.textEventLocked(key, kind, event.Delta, raw)
	}
	return w.passEventLocked(raw)
}

func (w *replyGuardWriter) handleAnthropicEventLocked(frame replyGuardSSEFrame, raw []byte) error {
	var event replyGuardAnthropicEvent
	if json.Unmarshal([]byte(frame.data), &event) != nil {
		return w.passEventLocked(raw)
	}
	if event.Message != nil && event.Message.Usage != nil {
		w.outputTokens = event.Message.Usage.OutputTokens
	}
	if event.Usage != nil {
		w.outputTokens = event.Usage.OutputTokens
	}
	eventType := event.Type
	if eventType == "" {
		eventType = frame.name
	}
	index := 0
	if event.Index != nil {
		index = *event.Index
		w.anthropicIndex = index
		if index > w.anthropicMax {
			w.anthropicMax = index
		}
	}
	if eventType == "content_block_delta" {
		switch event.Delta["type"] {
		case "text_delta":
			return w.textEventLocked("a"+strconv.Itoa(index), replyGuardContent, event.Delta["text"], raw)
		case "thinking_delta":
			if w.guard.ChecksReasoning() {
				return w.textEventLocked("t"+strconv.Itoa(index), replyGuardReasoning, event.Delta["thinking"], raw)
			}
		}
	}
	return w.passEventLocked(raw)
}

// stopStreamLocked 先置 stopped（防重入），补协议终态帧、flush，再 cancel 掐断上游。
func (w *replyGuardWriter) stopStreamLocked(window string, start int, kind replyGuardTextKind, ruleID, ruleName string) {
	w.stopped = true
	safe := window[:start]
	sep := ""
	if w.contentEmitted || (kind == replyGuardContent && safe != "") {
		sep = "\n\n"
	}
	w.hit = &replyGuardHit{ruleID: ruleID, ruleName: ruleName, kind: kind, sample: replyGuardSample(window, start), stream: true}
	message := w.guard.Message()
	switch w.protocol {
	case inbound.InboundTypeOpenAIResponse:
		w.stopResponsesLocked(safe, sep, message)
	case inbound.InboundTypeAnthropic:
		w.stopAnthropicLocked(safe, kind, sep, message)
	default:
		w.stopChatLocked(safe, kind, sep, message)
	}
	w.buf, w.pending, w.held = nil, nil, ""
	w.ResponseWriter.Flush()
	w.cancel()
}

func (w *replyGuardWriter) chatFrameLocked(delta map[string]any, finish any) []byte {
	data := encodeReplyGuardJSON(map[string]any{
		"id": w.chatID, "object": "chat.completion.chunk", "created": w.chatCreated, "model": w.chatModel,
		"choices": []any{map[string]any{"index": w.chatIndex, "delta": delta, "finish_reason": finish}},
	})
	return []byte("data: " + string(data) + "\n\n")
}

func (w *replyGuardWriter) stopChatLocked(safe string, kind replyGuardTextKind, sep, message string) {
	if safe != "" {
		field := "content"
		if kind == replyGuardReasoning {
			field = w.chatReasoningField
			if field == "" {
				field = "reasoning_content"
			}
		}
		w.emitFrameLocked(w.chatFrameLocked(map[string]any{field: safe}, nil))
	}
	w.emitFrameLocked(w.chatFrameLocked(map[string]any{"content": sep + message}, nil))
	w.emitFrameLocked(w.chatFrameLocked(map[string]any{}, "content_filter"))
	w.emitFrameLocked([]byte("data: [DONE]\n\n"))
}

func (w *replyGuardWriter) responsesFrameLocked(eventType string, payload map[string]any) []byte {
	payload["type"] = eventType
	if w.seqSeen {
		w.seq++
		payload["sequence_number"] = w.seq
	}
	return []byte("event: " + eventType + "\ndata: " + string(encodeReplyGuardJSON(payload)) + "\n\n")
}

func (w *replyGuardWriter) stopResponsesLocked(safe, sep, message string) {
	if w.doneItems == nil {
		w.doneItems = replyGuardSlots{}
	}
	if w.hit.kind == replyGuardReasoning {
		w.closeResponseReasoning(safe)
		w.itemID, w.outputIndex, w.contentIndex = "msg_reply_guard", w.maxOutputIndex+1, 0
		w.responsesPart, safe, sep = "", "", ""
		w.emitFrameLocked(w.responsesFrameLocked("response.output_item.added", map[string]any{
			"output_index": w.outputIndex, "item": map[string]any{"type": "message", "id": w.itemID, "status": "in_progress", "role": "assistant", "content": []any{}},
		}))
		w.emitFrameLocked(w.responsesFrameLocked("response.content_part.added", map[string]any{
			"item_id": w.itemID, "output_index": w.outputIndex, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
		}))
	}
	itemID := w.itemID
	if itemID == "" {
		itemID = "msg_reply_guard"
	}
	full := w.responsesPart + safe + sep + message
	w.emitFrameLocked(w.responsesFrameLocked("response.output_text.delta", map[string]any{
		"item_id": itemID, "output_index": w.outputIndex, "content_index": w.contentIndex, "delta": safe + sep + message,
	}))
	w.emitFrameLocked(w.responsesFrameLocked("response.output_text.done", map[string]any{
		"item_id": itemID, "output_index": w.outputIndex, "content_index": w.contentIndex, "text": full,
	}))
	part := map[string]any{"type": "output_text", "text": full, "annotations": []any{}}
	w.emitFrameLocked(w.responsesFrameLocked("response.content_part.done", map[string]any{
		"item_id": itemID, "output_index": w.outputIndex, "content_index": w.contentIndex, "part": part,
	}))
	parts := w.responseParts(w.outputIndex).content
	parts[w.contentIndex] = encodeReplyGuardJSON(part)
	item := map[string]any{"type": "message", "id": itemID, "status": "incomplete", "role": "assistant", "content": parts.ordered()}
	w.doneItems[w.outputIndex] = encodeReplyGuardJSON(item)
	w.emitFrameLocked(w.responsesFrameLocked("response.output_item.done", map[string]any{"output_index": w.outputIndex, "item": item}))
	w.emitFrameLocked(w.responsesFrameLocked("response.incomplete", map[string]any{"response": map[string]any{
		"id": w.responsesID, "object": "response", "created_at": w.responsesCreated, "status": "incomplete",
		"incomplete_details": map[string]any{"reason": "content_filter"}, "model": w.responsesModel, "output": w.doneItems.ordered(),
	}}))
}

func (w *replyGuardWriter) anthropicFrameLocked(eventType string, payload map[string]any) []byte {
	payload["type"] = eventType
	return []byte("event: " + eventType + "\ndata: " + string(encodeReplyGuardJSON(payload)) + "\n\n")
}

func (w *replyGuardWriter) stopAnthropicLocked(safe string, kind replyGuardTextKind, sep, message string) {
	index := w.anthropicIndex
	text := safe + sep + message
	if kind == replyGuardReasoning {
		if safe != "" {
			w.emitFrameLocked(w.anthropicFrameLocked("content_block_delta", map[string]any{"index": index, "delta": map[string]any{"type": "thinking_delta", "thinking": safe}}))
		}
		w.emitFrameLocked(w.anthropicFrameLocked("content_block_stop", map[string]any{"index": index}))
		index, text = w.anthropicMax+1, sep+message
		w.emitFrameLocked(w.anthropicFrameLocked("content_block_start", map[string]any{"index": index, "content_block": map[string]any{"type": "text", "text": ""}}))
	}
	w.emitFrameLocked(w.anthropicFrameLocked("content_block_delta", map[string]any{"index": index, "delta": map[string]any{"type": "text_delta", "text": text}}))
	w.emitFrameLocked(w.anthropicFrameLocked("content_block_stop", map[string]any{"index": index}))
	w.emitFrameLocked(w.anthropicFrameLocked("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "refusal", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": w.outputTokens}}))
	w.emitFrameLocked(w.anthropicFrameLocked("message_stop", map[string]any{}))
}
