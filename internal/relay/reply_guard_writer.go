// replyGuardWriter 是生成中途实时刹停（方案 B1）的下游 writer：它坐在 handler 与真实
// gin.ResponseWriter 之间，按 Content-Type 决定三种模式——
//   - stream（text/event-stream）：按 SSE 事件解析文本增量，永远压住最后 hold 个 rune，
//     命中后按协议补终态帧再 cancel；上游事件字节原样转发，绝不改写；
//   - whole（application/json 或 +json）：缓存整段非流式响应，收尾时解析文本字段再匹配；
//   - passing：非 2xx / 压缩 / 其它类型，原样透传，一个字节都不解析。
//
// 接口与收尾口径对照 new-api-learning relay/requestplugin/reply.go 的 replyWriter
// （AGPL-3.0，仅作设计对照，未复制代码）：WriteHeader/WriteHeaderNow/Write/Flush/Status/Written/
// Unwrap/decide/finishWhole 的职责划分一致；本实现按本仓各入站协议重写帧形状。
// 「工具调用/思考签名等结构化 JSON 绝不按文本切」的思路对照 nemo-guardrails
// nemoguardrails/rails/llm/buffer.py（Apache-2.0，约 300 行）：那类事件整段直通。
package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

type replyGuardMode int

const (
	replyGuardUndecided replyGuardMode = iota
	replyGuardStream
	replyGuardWhole
	replyGuardPassing
)

type replyGuardTextKind string

const (
	replyGuardContent   replyGuardTextKind = "content"
	replyGuardReasoning replyGuardTextKind = "reasoning"
)

// replyGuardHit 是一次命中：记日志/落审计记录用，日志与记录都不带整段生成文本。
type replyGuardHit struct {
	ruleID   string
	ruleName string
	kind     replyGuardTextKind
	sample   string
	stream   bool
}

// replyGuardPending 是压住未发的完整 SSE 事件：raw 原样，text 是它贡献的文本。
type replyGuardPending struct {
	raw  []byte
	text string
	kind replyGuardTextKind
	end  int // 该事件结束时本通道累计 rune 数
}

type replyGuardWriter struct {
	gin.ResponseWriter
	c        *gin.Context
	guard    *requestaudit.CompiledReplyGuard
	protocol inbound.InboundType
	cancel   func()
	meta     replyGuardMeta

	mu      sync.Mutex
	mode    replyGuardMode
	wrote   bool
	stopped bool
	hit     *replyGuardHit

	// SSE 状态：事件缓冲、当前通道（一类文本一个通道）与扣留队列。
	buf            []byte
	pending        []replyGuardPending
	held           string
	channel        string
	runes          int
	contentEmitted bool
	gemini         *replyGuardGeminiState

	// OpenAI Chat 信封与命中 choice index。
	chatID             json.RawMessage
	chatCreated        json.RawMessage
	chatModel          json.RawMessage
	chatIndex          int
	chatReasoningField string

	// Responses 当前 part 与流信封。
	responsesID      json.RawMessage
	responsesModel   json.RawMessage
	responsesCreated json.RawMessage
	responsesPart    string
	doneItems        replyGuardSlots
	doneParts        map[int]*replyGuardParts
	summaryDelta     bool
	maxOutputIndex   int
	itemID           string
	outputIndex      int
	contentIndex     int
	seq              int64
	seqSeen          bool

	// Anthropic 块索引与 usage。
	anthropicIndex int
	anthropicMax   int
	outputTokens   int

	// whole 状态。
	body []byte
}

func newReplyGuardWriter(c *gin.Context, guard *requestaudit.CompiledReplyGuard, protocol inbound.InboundType, cancel func()) *replyGuardWriter {
	if cancel == nil {
		cancel = func() {}
	}
	return &replyGuardWriter{
		ResponseWriter: c.Writer,
		c:              c,
		guard:          guard,
		protocol:       protocol,
		cancel:         cancel,
	}
}

// decide 只看首个响应头：非 2xx / 非 identity 编码 / 非流非 JSON 一律不碰。
func (w *replyGuardWriter) decideLocked() {
	if w.mode != replyGuardUndecided {
		return
	}
	status := w.ResponseWriter.Status()
	if status == 0 {
		status = http.StatusOK
	}
	header := w.ResponseWriter.Header()
	if status < 200 || status >= 300 {
		w.mode = replyGuardPassing
		return
	}
	if encoding := strings.ToLower(strings.TrimSpace(header.Get("Content-Encoding"))); encoding != "" && encoding != "identity" {
		w.mode = replyGuardPassing
		return
	}
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(header.Get("Content-Type"), ";")[0]))
	switch {
	case mediaType == "text/event-stream":
		w.mode = replyGuardStream
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		w.mode = replyGuardWhole
	default:
		w.mode = replyGuardPassing
	}
}

func (w *replyGuardWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// gin 的 WriteHeader 只记状态不提交；照原样交给 inner。
	w.ResponseWriter.WriteHeader(code)
}

func (w *replyGuardWriter) WriteHeaderNow() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.decideLocked()
	if w.mode != replyGuardWhole {
		w.ResponseWriter.WriteHeaderNow()
	}
}

func (w *replyGuardWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return len(p), nil
	}
	w.decideLocked()
	w.wrote = true
	switch w.mode {
	case replyGuardStream:
		// 与原始行为一致：第一次 Write 就提交头（即便这一片会被扣留）。
		if !w.ResponseWriter.Written() {
			w.ResponseWriter.WriteHeaderNow()
		}
		if err := w.streamWriteLocked(p); err != nil {
			return 0, err
		}
		return len(p), nil
	case replyGuardWhole:
		// 非流式长等待的 "\n" 保活：JSON 空白直接透传，保住既有提交语义。
		if len(w.body) == 0 && replyGuardJSONWhitespace(p) {
			if _, err := w.ResponseWriter.Write(p); err != nil {
				return 0, err
			}
			return len(p), nil
		}
		w.body = append(w.body, p...)
		return len(p), nil
	default:
		return w.ResponseWriter.Write(p)
	}
}

func (w *replyGuardWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *replyGuardWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	if w.mode == replyGuardWhole && len(w.body) > 0 {
		return
	}
	w.ResponseWriter.Flush()
}

func (w *replyGuardWriter) Status() int { return w.ResponseWriter.Status() }

func (w *replyGuardWriter) Size() int { return w.ResponseWriter.Size() }

func (w *replyGuardWriter) Written() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ResponseWriter.Written() || w.wrote
}

// Unwrap 让 http.ResponseController 能穿透到底层连接。
func (w *replyGuardWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// finish 是 forward 的 deferred 收尾：nil 接收者（未激活）原样返回，零副作用。
// 命中刹停的这一笔按成功终态吞掉 cancel 引起的 context.Canceled/读流错误——上游没坏，
// 绝不换渠重发、不记熔断；stopped 时 writer 保持安装，继续丢弃 handler 的残留写入。
func (w *replyGuardWriter) finish(status int, err error) (int, error) {
	if w == nil {
		return status, err
	}
	w.mu.Lock()
	var flushErr error
	if w.mode == replyGuardStream && !w.stopped {
		flushErr = w.finishStreamLocked()
	} else if w.mode == replyGuardWhole && !w.stopped {
		w.finishWholeLocked()
	}
	stopped, hit := w.stopped, w.hit
	if !stopped && w.c != nil && w.c.Writer == gin.ResponseWriter(w) {
		w.c.Writer = w.ResponseWriter
	}
	meta := w.meta
	w.mu.Unlock()
	w.cancel()
	if stopped {
		if hit != nil {
			recordReplyGuardStop(meta, *hit)
		}
		if status < 200 || status >= 300 {
			status = http.StatusOK
		}
		return status, nil
	}
	if err == nil && flushErr != nil {
		return status, fmt.Errorf("client disconnected during stream write: %w", flushErr)
	}
	return status, err
}

// finishStreamLocked 把残留 buf 当作最后一个事件处理，再放出全部扣留事件并 flush。
func (w *replyGuardWriter) finishStreamLocked() error {
	if len(w.buf) > 0 {
		raw := w.buf
		w.buf = nil
		if err := w.handleSSEEventLocked(raw); err != nil {
			return err
		}
		if w.stopped {
			return nil
		}
	}
	if err := w.releaseLocked(true); err != nil {
		return err
	}
	w.ResponseWriter.Flush()
	return nil
}

// finishWholeLocked 解析整段非流式响应；命中就写替换体（状态沿用 handler 已记录的值）。
func (w *replyGuardWriter) finishWholeLocked() {
	body := w.body
	w.body = nil
	if len(body) == 0 {
		return
	}
	replacement, hit := matchReplyGuardWhole(w.protocol, body, w.guard, w.meta.requestModel)
	if hit == nil {
		w.writeWholeLocked(body)
		return
	}
	w.stopped, w.hit = true, hit
	w.writeWholeReplacementLocked(replacement)
	w.ResponseWriter.Flush()
	w.cancel()
}

func (w *replyGuardWriter) writeWholeLocked(body []byte) {
	// 状态已由 handler 的 WriteHeader 透传记在 inner 上；不再用上游 status 覆盖。
	_, _ = w.ResponseWriter.Write(body)
}

func (w *replyGuardWriter) writeWholeReplacementLocked(body []byte) {
	if !w.ResponseWriter.Written() {
		header := w.ResponseWriter.Header()
		header.Set("Content-Type", "application/json; charset=utf-8")
		if header.Get("Content-Length") != "" {
			header.Set("Content-Length", strconv.Itoa(len(body)))
		}
	}
	_, _ = w.ResponseWriter.Write(body)
}

// replyGuardJSONWhitespace 报告 p 是否全是 JSON 无意义空白（非空）。
func replyGuardJSONWhitespace(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	for _, b := range p {
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return false
		}
	}
	return true
}

// replyGuardJSONString 取原始 JSON 里的字符串值；null/数组/数字一律 ok=false。
func replyGuardJSONString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// replyGuardChatReasoning 取思考链文本：本仓 reasoning_content 与 reasoning 同义
// （model_message.go），先取 reasoning_content；同时返回真正的字段名供刹停帧原样使用。
func replyGuardChatReasoning(delta map[string]json.RawMessage) (string, string) {
	if text, ok := replyGuardJSONString(delta["reasoning_content"]); ok {
		return text, "reasoning_content"
	}
	if text, ok := replyGuardJSONString(delta["reasoning"]); ok {
		return text, "reasoning"
	}
	return "", ""
}

// scanChatTextLocked 扫一段 Chat 文本：windowed 且与当前通道一致时用「已扣留 + 本段」窗口
// （补回末帧跨片漏词）；多 choice / 不同通道才单段扫描。
func (w *replyGuardWriter) scanChatTextLocked(key string, kind replyGuardTextKind, text string, windowed bool) bool {
	if !windowed || (w.channel != "" && w.channel != key) {
		return w.scanSegmentLocked(text, kind)
	}
	window := w.held + text
	if matched, ruleID, ruleName, start := w.guard.MatchFor(w.meta.requestModel, window, kind == replyGuardReasoning); matched {
		w.stopStreamLocked(window, start, kind, ruleID, ruleName)
		return true
	}
	return false
}

// encodeReplyGuardJSON 合成帧统一出口：SetEscapeHTML(false)，并去掉 Encode 的换行。
func encodeReplyGuardJSON(value any) []byte {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// replyGuardSample 取命中位置前后各一段原文（前 32 / 后 64 rune）落审计记录。
func replyGuardSample(text string, matchStart int) string {
	if matchStart < 0 || matchStart > len(text) {
		return ""
	}
	runes := []rune(text)
	pos := utf8.RuneCountInString(text[:matchStart])
	low, high := pos-32, pos+64
	if low < 0 {
		low = 0
	}
	if high > len(runes) {
		high = len(runes)
	}
	return string(runes[low:high])
}

type replyGuardChatChunk struct {
	ID      json.RawMessage `json:"id"`
	Created json.RawMessage `json:"created"`
	Model   json.RawMessage `json:"model"`
	Usage   json.RawMessage `json:"usage"`
	Choices []struct {
		Index        int                        `json:"index"`
		Delta        map[string]json.RawMessage `json:"delta"`
		FinishReason json.RawMessage            `json:"finish_reason"`
	} `json:"choices"`
}

// 只在截停时按索引拼快照；完成项保留原始 JSON，不重放事件或补造工具项。
type replyGuardSlots map[int]json.RawMessage

func (s replyGuardSlots) ordered() []json.RawMessage {
	out := make([]json.RawMessage, 0, len(s))
	for _, idx := range slices.Sorted(maps.Keys(s)) {
		out = append(out, s[idx])
	}
	return out
}

type replyGuardParts struct {
	content, summary replyGuardSlots
}

// 思考只收尾已放行的前缀，提示另起 assistant 消息。
func (w *replyGuardWriter) closeResponseReasoning(safe string) {
	parts := w.responseParts(w.outputIndex)
	target, key, kind := parts.content, "content_index", "reasoning_text"
	textEvent, partEvent := "response.reasoning_text", "response.content_part.done"
	if w.summaryDelta {
		target, key, kind = parts.summary, "summary_index", "summary_text"
		textEvent, partEvent = "response.reasoning_summary_text", "response.reasoning_summary_part.done"
	}
	frame := map[string]any{"item_id": w.itemID, "output_index": w.outputIndex, key: w.contentIndex}
	if safe != "" {
		frame["delta"] = safe
		w.emitFrameLocked(w.responsesFrameLocked(textEvent+".delta", frame))
		delete(frame, "delta")
	}
	full := w.responsesPart + safe
	frame["text"] = full
	w.emitFrameLocked(w.responsesFrameLocked(textEvent+".done", frame))
	delete(frame, "text")
	target[w.contentIndex] = encodeReplyGuardJSON(map[string]any{"type": kind, "text": full})
	frame["part"] = target[w.contentIndex]
	w.emitFrameLocked(w.responsesFrameLocked(partEvent, frame))
	item := map[string]any{"type": "reasoning", "id": w.itemID, "status": "incomplete", "summary": parts.summary.ordered()}
	if len(parts.content) > 0 {
		item["content"] = parts.content.ordered()
	}
	w.doneItems[w.outputIndex] = encodeReplyGuardJSON(item)
	w.emitFrameLocked(w.responsesFrameLocked("response.output_item.done", map[string]any{"output_index": w.outputIndex, "item": item}))
}

type replyGuardResponsesEvent struct {
	Type           string          `json:"type"`
	ItemID         string          `json:"item_id"`
	OutputIndex    int             `json:"output_index"`
	ContentIndex   int             `json:"content_index"`
	SummaryIndex   int             `json:"summary_index"`
	Item           json.RawMessage `json:"item"`
	Part           json.RawMessage `json:"part"`
	Delta          string          `json:"delta"`
	SequenceNumber *int64          `json:"sequence_number"`
	Response       *struct {
		ID        json.RawMessage `json:"id"`
		Model     json.RawMessage `json:"model"`
		CreatedAt json.RawMessage `json:"created_at"`
	} `json:"response"`
}

type replyGuardAnthropicEvent struct {
	Type    string            `json:"type"`
	Index   *int              `json:"index"`
	Delta   map[string]string `json:"delta"`
	Message *struct {
		Usage *struct {
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
	Usage *struct {
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}
