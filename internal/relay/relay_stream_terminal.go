package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/xsse"
)

// toolCallCompletionGracePeriod preserves the compatibility fallback for providers
// that never send response.completed, while allowing conforming providers to deliver
// the terminal usage event that follows response.output_item.done.
const toolCallCompletionGracePeriod = time.Second

// isRetryableUpstreamStreamError reports whether a forward failure is the
// transient "upstream opened a stream then ended it empty" case, which is safe
// to retry as long as nothing has been written downstream.
func isRetryableUpstreamStreamError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "upstream stream ended without internal response")
}

func previousResponsesOwnerKeyForChannel(ctx context.Context, req *model.InternalLLMRequest, channelID int) int {
	return previousResponsesOwnerKeyForChannelOwned(ctx, req, channelID, 0, 0)
}

func previousResponsesOwnerKeyForChannelOwned(ctx context.Context, req *model.InternalLLMRequest, channelID, reqTokenID, reqUserID int) int {
	if req == nil || req.PreviousResponseID == nil {
		return 0
	}
	return responsesOwnerKeyForChannel(ctx, *req.PreviousResponseID, channelID, reqTokenID, reqUserID)
}

func prioritizeAvailableChannelKey(keys []dbmodel.ChannelKey, preferredID int) []dbmodel.ChannelKey {
	if preferredID == 0 || len(keys) < 2 {
		return keys
	}
	idx := -1
	for i, key := range keys {
		if key.ID == preferredID {
			idx = i
			break
		}
	}
	if idx <= 0 {
		return keys
	}
	prioritized := make([]dbmodel.ChannelKey, len(keys))
	prioritized[0] = keys[idx]
	copy(prioritized[1:idx+1], keys[0:idx])
	copy(prioritized[idx+1:], keys[idx+1:])
	return prioritized
}

// isBenignUpstreamStreamEnd 判断上游 SSE 流读取错误是否属于「自然断流」：上游没发
// data:[DONE] / 完整事件边界就关闭连接（go-sse 报 io.ErrUnexpectedEOF，错误串为
// "go-sse: unexpected end of input"）。这类算正常结束而非协议错误，应按流结束收尾，
// 而不是当失败刷 error 日志、触发换渠道。
func isBenignUpstreamStreamEnd(err error) bool {
	return xsse.IsBenignUpstreamStreamEnd(err)
}

// isMidFrameStreamTruncation 判定「帧中断流」：上游在一个 SSE 事件写到一半时断开
// （io.ErrUnexpectedEOF / "unexpected end of input"）。这与事件边界上的干净 EOF
// 本质不同——干净 EOF 可能是上游的合法收尾（gemini 入站既有测试钉死这一点），
// 而半个事件永远不是合法收尾：没有任何正常上游会把一帧写一半就当结束。
func isMidFrameStreamTruncation(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "unexpected end of input")
}

func (ra *relayAttempt) streamPreludeData(ctx context.Context, outAdapter model.Outbound) ([]byte, error) {
	if ra == nil || ra.inAdapter == nil || ra.internalRequest == nil {
		return nil, nil
	}
	if ra.inboundType != inbound.InboundTypeOpenAIResponse {
		return nil, nil
	}
	switch outAdapter.(type) {
	case *openaiOutbound.ChatOutbound, *openaiOutbound.CustomChatOutbound:
	default:
		return nil, nil
	}
	if ra.internalRequest.Stream == nil || !*ra.internalRequest.Stream {
		return nil, nil
	}
	e := freezeClientEnvelope(ra.c, ra.inboundType, outAdapter, nil)
	return ra.inAdapter.TransformStream(ctx, &model.InternalLLMResponse{
		ID:      e.ID,
		Object:  "chat.completion.chunk",
		Created: e.Created,
		Model:   ra.requestModel,
	})
}

func (ra *relayAttempt) shouldSynthesizeStreamDone() bool {
	if ra == nil {
		return false
	}
	switch ra.inboundType {
	// Gemini is included for successful-end finalization only: its inbound
	// TransformStream treats the internal [DONE] sentinel as a flush trigger
	// for buffered tool calls and returns no [DONE] wire bytes, so a stream
	// that ends cleanly without a finish_reason frame or literal [DONE] (plain
	// EOF) still delivers complete functionCall parts instead of silently
	// dropping them. Failure paths (cancel/timeout/read error) never reach
	// this synthesis and must keep failing without flushing partial calls.
	case inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse, inbound.InboundTypeAnthropic, inbound.InboundTypeGemini:
		return true
	default:
		return false
	}
}

func (ra *relayAttempt) synthesizeStreamDone(ctx context.Context) ([]byte, error) {
	if ra == nil || ra.inAdapter == nil {
		return nil, nil
	}
	return ra.inAdapter.TransformStream(ctx, &model.InternalLLMResponse{Object: "[DONE]"})
}

// Terminal-frame identifiers for an upstream half-stream truncation. Fixed and free
// of any upstream identity (public-repo no-leak rule): the message states only the
// protocol-level fact — the upstream ended before a terminal event — and names no
// host, account, channel or URL.
const (
	upstreamStreamTruncatedCode    = "moxia_upstream_stream_truncated"
	upstreamStreamTruncatedMessage = "upstream stream ended before a terminal event"
)

// writeTruncatedStreamTerminal surfaces an upstream half-stream truncation in the
// client's own inbound protocol. The upstream dropped the connection after real
// content had already been flushed downstream but WITHOUT any terminal marker
// (finish_reason / [DONE] / response.completed / message_stop), so the turn is
// incomplete. It reuses the same in-band failure frames as the committed-failure
// path (writeResponsesFailedSSE / writeAnthropicErrorSSE / writeChatErrorSSE) so the
// client learns the stream failed instead of being handed a synthesized success tail.
//
// It writes ONLY downstream bytes (c.Writer): no outbound header/TLS/UA/body is
// touched, so the outbound fingerprint shape is unchanged.
func (ra *relayAttempt) committedStreamTruncatedError() error {
	return &localRelayError{
		status:                http.StatusBadGateway,
		code:                  upstreamStreamTruncatedCode,
		strategy:              "stream_missing_terminal;upstream_forwarded=true",
		message:               upstreamStreamTruncatedMessage,
		committedFailureFrame: true,
	}
}

func (ra *relayAttempt) writeTruncatedStreamTerminal() {
	if ra == nil || ra.c == nil {
		return
	}
	switch ra.inboundType {
	case inbound.InboundTypeOpenAIResponse:
		writeResponsesFailedSSE(ra.c, ra.requestModel, upstreamStreamTruncatedCode, upstreamStreamTruncatedMessage)
	case inbound.InboundTypeAnthropic:
		writeAnthropicErrorSSE(ra.c, "api_error", upstreamStreamTruncatedMessage)
	case inbound.InboundTypeOpenAIChat:
		writeChatErrorSSE(ra.c, upstreamStreamTruncatedCode, upstreamStreamTruncatedMessage)
	case inbound.InboundTypeGemini:
		// gemini 不写任何带内帧（fix-1127 第 4 项）：Gemini 流式没有文档化的
		// 中途错误帧格式，客户端认哪一种无法确认，瞎写一帧可能把客户端解析
		// 搞坏。按用户拍板的回落：只记错误日志（调用侧已记）、不当干净结束——
		// 不合成收尾，让流缺 finishReason 地结束，这本身就是客户端可辨的
		// 「不完整」信号。
	}
}

func (ra *relayAttempt) transformStreamChunk(ctx context.Context, data string, outAdapter model.Outbound) ([]byte, *model.InternalLLMResponse, error) {
	payload := []byte(data)
	if isGeminiOutbound(outAdapter) {
		if err := sniffGeminiStreamError(payload); err != nil {
			return nil, nil, err
		}
	}
	internalStream, err := outAdapter.TransformStream(ctx, payload)
	if err != nil {
		log.Warnf("failed to transform stream: %v", err)
		return nil, nil, err
	}
	if internalStream == nil {
		return nil, nil, nil
	}
	ra.captureUpstreamDeclaredModel(internalStream)
	// Capture envelope ids on this chunk before the client projection.
	ra.captureUpstreamEnvelope(internalStream)
	ra.captureUpstreamIdentity(internalStream)
	ra.observeChatStreamCacheRead(outAdapter, internalStream, payload)
	// The inbound adapter stores the pointer it is given. Hand it a shallow copy
	// whose client-visible model is A and whose system_fingerprint is cleared.
	// Return the original chunk: callers use it only as the unprojected observation.
	clientStream := ra.projectClientResponse(internalStream, outAdapter)

	inStream, err := ra.inAdapter.TransformStream(ctx, clientStream)
	if err != nil {
		log.Warnf("failed to transform stream: %v", err)
		return nil, internalStream, err
	}
	if len(inStream) > 0 && ra.relayRequest != nil && ra.requestState != nil {
		ReportRoutingStreamProgress(ra.requestState.ID, int64(len(inStream)), 0)
	}
	// 实时进度（管理台「实时」页）：只数真实业务文本，按每请求 1s 窗口合并发布，
	// 全程原子加、不拿全局锁；不改任何计费/落库口径（见 request_live_progress.go）。
	ra.requestState.observeDeliveredStreamChunk(internalStream)

	return inStream, internalStream, nil
}

// setFirstTokenTime 给本次响应盖首字时间戳；没有 metrics 就什么也不做。
//
// metrics 是嵌入的 *relayRequest 上的字段：relayRequest 为 nil 时读 ra.metrics 本身
// 就是一次空指针解引用（envelope-only 的 relayAttempt —— 只建 attempt、不建
// relayRequest 的单测 fixture 就是这样），所以先挡 relayRequest，再挡 metrics。
func (ra *relayAttempt) setFirstTokenTime(t time.Time) {
	if ra == nil || ra.relayRequest == nil || ra.metrics == nil {
		return
	}
	ra.metrics.SetFirstTokenTime(t)
	if !t.IsZero() && ra.requestState != nil && !ra.metrics.StartTime.IsZero() {
		if ttftMs := t.Sub(ra.metrics.StartTime).Milliseconds(); ttftMs > 0 {
			ReportRoutingStreamProgress(ra.requestState.ID, 0, ttftMs)
		}
	}
}

func (ra *relayAttempt) requiresUpstreamResponsesCompleted(outAdapter model.Outbound) bool {
	if ra == nil || ra.inboundType != inbound.InboundTypeOpenAIResponse {
		return false
	}
	_, ok := outAdapter.(*openaiOutbound.ResponseOutbound)
	return ok
}

func (c streamEventClass) isCompactionDone() bool {
	return c.eventType == "response.output_item.done" && (c.itemType == "compaction" || c.itemType == "compaction_summary")
}

// Check the single V2 result before adapter deduplication can hide conflicts.
type compactionStreamResult struct {
	id, content string
	seq, index  *int
}

func (c *compactionStreamResult) observe(data string, terminal bool) (replay, valid bool) {
	var event struct {
		Type     string                            `json:"type"`
		Sequence *int                              `json:"sequence_number"`
		Index    *int                              `json:"output_index"`
		Item     *openaiOutbound.ResponsesItem     `json:"item"`
		Response *openaiOutbound.ResponsesResponse `json:"response"`
	}
	if json.Unmarshal([]byte(data), &event) != nil {
		return false, false
	}
	item := event.Item
	if terminal {
		r := event.Response
		if (event.Type != "response.completed" && event.Type != "response.done") || r == nil || r.Error != nil || (r.Status != nil && *r.Status != "completed") {
			return false, false
		}
		item = nil
		for i := range r.Output {
			if typ := r.Output[i].Type; typ == "compaction" || typ == "compaction_summary" {
				if item != nil {
					return false, false
				}
				item = &r.Output[i]
			}
		}
		if item == nil {
			return false, c.content != "" // Some providers omit the streamed item.
		}
	}
	if item == nil || item.EncryptedContent == nil || strings.TrimSpace(*item.EncryptedContent) == "" || (item.Status != nil && *item.Status != "completed") {
		return false, false
	}
	if c.content == "" {
		c.id, c.content = item.ID, *item.EncryptedContent
		c.seq, c.index = event.Sequence, event.Index
		return false, true
	}
	same := c.id == item.ID && c.content == *item.EncryptedContent
	// Sequence is only a fallback when both frames lack an item ID and slot.
	sameSlot := c.index != nil && event.Index != nil && *c.index == *event.Index
	sameSeq := c.index == nil && event.Index == nil && c.seq != nil && event.Sequence != nil && *c.seq >= 0 && *c.seq == *event.Sequence
	return !terminal, same && (terminal || c.id != "" || sameSlot || sameSeq)
}

func responsesStreamEventIsPrelude(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.created", "response.in_progress":
		return true
	default:
		return false
	}
}

// internalStreamHasFinish reports whether an upstream chunk carried a real per-turn
// stop marker (choices[].finish_reason). For the chat wire this is the only terminal
// signal: the SSE-level streamDoneSeen / sawUpstreamCompletion flags only fire on the
// literal [DONE] sentinel or a message_stop / response.completed envelope, so a chat
// stream that ends with a finish_reason chunk and then just closes the socket is a
// *completed* turn, not a truncation. The truncation detector must treat it as such to
// avoid a false in-band failure frame on an otherwise clean EOF.
func internalStreamHasFinish(resp *model.InternalLLMResponse) bool {
	if resp == nil {
		return false
	}
	for _, choice := range resp.Choices {
		if choice.FinishReason != nil && strings.TrimSpace(*choice.FinishReason) != "" {
			return true
		}
	}
	return false
}

func internalStreamHasMeaningfulResponse(resp *model.InternalLLMResponse) bool {
	if resp == nil || resp.Object == "[DONE]" {
		return false
	}
	if usageHasMeaningfulResponse(resp.Usage) {
		return true
	}
	if len(resp.EmbeddingData) > 0 {
		return true
	}
	for _, choice := range resp.Choices {
		if choice.Message != nil && messageHasMeaningfulResponse(choice.Message) {
			return true
		}
		if choice.Delta != nil && messageHasMeaningfulResponse(choice.Delta) {
			return true
		}
	}
	return false
}

func usageHasMeaningfulResponse(usage *model.Usage) bool {
	if usage == nil {
		return false
	}
	if usage.CompletionTokens > 0 {
		return true
	}
	if usage.TotalTokens > 0 && usage.PromptTokens == 0 && usage.CacheCreationInputTokens == 0 && usage.PromptTokensDetails == nil {
		return true
	}
	if usage.CompletionTokensDetails != nil && usage.CompletionTokensDetails.ReasoningTokens > 0 {
		return true
	}
	return false
}

func messageHasMeaningfulResponse(msg *model.Message) bool {
	if msg == nil {
		return false
	}
	if strings.TrimSpace(messageText(msg)) != "" || strings.TrimSpace(msg.GetReasoningContent()) != "" || strings.TrimSpace(msg.Refusal) != "" {
		return true
	}
	if len(msg.ToolCalls) > 0 || len(msg.Images) > 0 || msg.Audio != nil {
		return true
	}
	if len(msg.ResponsesCompactionItems) > 0 || len(msg.ResponsesCompactionEvents) > 0 {
		return true
	}
	return false
}

// streamEventClass is the one lightweight parse of an SSE payload that the
// stream loops' dispatch checks share. Each check used to decode the same event
// itself just to read its "type", so a single chunk was JSON-parsed three to
// four times per iteration; classifyStreamEvent does it once and every check
// below reads the cached fields.
type streamEventClass struct {
	// eventType is the payload's top-level "type", trimmed. Empty when the
	// payload is not a JSON object or is the [DONE] sentinel.
	eventType string
	// itemType is the payload's nested "item"."type", trimmed. Empty when absent.
	itemType string
	// isDone marks the "[DONE]" sentinel, which is never JSON.
	isDone bool
}

func classifyStreamEvent(data string) streamEventClass {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return streamEventClass{}
	}
	if strings.HasPrefix(trimmed, "[DONE]") {
		return streamEventClass{isDone: true}
	}
	var envelope struct {
		Type string `json:"type"`
		Item *struct {
			Type string `json:"type"`
		} `json:"item,omitempty"`
	}
	if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
		return streamEventClass{}
	}
	class := streamEventClass{eventType: strings.TrimSpace(envelope.Type)}
	if envelope.Item != nil {
		class.itemType = strings.TrimSpace(envelope.Item.Type)
	}
	return class
}

func (ra *relayAttempt) shouldTreatResponsesToolCallDoneAsTerminal(outAdapter model.Outbound, class streamEventClass) bool {
	if !ra.requiresUpstreamResponsesCompleted(outAdapter) || ra.internalRequest == nil {
		return false
	}
	if ra.internalRequest.IsResponsesCompactionTrigger() || ra.internalRequest.ParallelToolCalls == nil || *ra.internalRequest.ParallelToolCalls {
		return false
	}
	return class.isToolCallDone()
}

// isToolCallDone reports a responses tool-call finalization event.
func (c streamEventClass) isToolCallDone() bool {
	if c.isDone || c.eventType != "response.output_item.done" {
		return false
	}
	switch c.itemType {
	case "tool_call", "function_call", "local_shell_call", "tool_search_call", "custom_tool_call", "mcp_tool_call":
		return true
	default:
		return false
	}
}

// isTerminal reports the upstream stream's terminal boundary: the [DONE]
// sentinel, or a terminal type carried by either the SSE event name or the
// payload itself.
func (c streamEventClass) isTerminal(sseEventType string) bool {
	if c.isDone {
		return true
	}
	switch strings.TrimSpace(sseEventType) {
	case "message_stop", "response.completed", "response.done":
		return true
	}
	switch c.eventType {
	case "message_stop", "response.completed", "response.done":
		return true
	default:
		return false
	}
}

// isCompleted reports a REAL terminal completion from the upstream
// (message_stop / response.completed), excluding the [DONE] sentinel.
// [DONE] only marks the SSE channel closing, not a successful completion, so it
// must not be treated as "the model completed" when deciding whether an
// otherwise content-less stream is a legitimate empty completion vs a dropped one.
func (c streamEventClass) isCompleted(sseEventType string) bool {
	if c.isDone {
		return false
	}
	switch strings.TrimSpace(sseEventType) {
	case "message_stop", "response.completed", "response.done":
		return true
	}
	switch c.eventType {
	case "message_stop", "response.completed", "response.done":
		return true
	default:
		return false
	}
}

func (c streamEventClass) isKeepalive(sseEventType string) bool {
	if strings.EqualFold(strings.TrimSpace(sseEventType), "ping") {
		return true
	}
	return strings.EqualFold(c.eventType, "ping")
}

// isStreamKeepaliveEvent keeps the raw-payload form for callers that have not
// already classified the event.
func isStreamKeepaliveEvent(eventType string, data string) bool {
	return classifyStreamEvent(data).isKeepalive(eventType)
}
