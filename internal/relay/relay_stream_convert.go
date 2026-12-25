package relay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tmaxmax/go-sse"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

// firstTokenHandoffFloor is the minimum first-token budget handed to the
// aggregation loop after an identification phase already consumed most of it:
// just enough to drain the bytes already buffered in memory (the replayed peek
// window) without racing the timer against the buffered events. It is NOT a
// fresh budget — the identification elapsed time is subtracted first.
const firstTokenHandoffFloor = 100 * time.Millisecond

// handleStreamResponseAsNonStream aggregates an upstream SSE stream into one
// complete JSON response for a non-stream client. identifyElapsed is the time
// the caller already spent identifying the response framing (the content-type
// fallback peek); it is counted against the first-token budget so the
// aggregation does not get a fresh full window on top of the identification
// wait (F8).
func (ra *relayAttempt) handleStreamResponseAsNonStream(ctx context.Context, response *http.Response, outAdapter model.Outbound, identifyElapsed time.Duration) error {
	resetOutboundResponseState(outAdapter)
	// 同 handleStreamResponse：换模型只在同一条流内部比，每条新流从零开始记；
	// 首字时间也在这里清——非流式客户端聚合 SSE 时，失败尝试已盖的首字不能留。
	ra.resetResponseObservationForNewResponse()

	if ct := response.Header.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
		if strings.Contains(strings.ToLower(ct), "json") {
			// Some Responses-compatible upstreams ignore the forced stream=true and
			// answer with one JSON body. Keep the non-stream client on the normal
			// protected JSON path: unwrap encoding, project the client view, parse
			// usage, and recompute Content-Length.
			return ra.handleResponse(ctx, response, outAdapter)
		}
		body, _ := io.ReadAll(io.LimitReader(response.Body, 16*1024))
		return fmt.Errorf("upstream returned non-SSE content-type %q for forced responses stream request: %s", ct, string(body))
	}
	// Same JSON-error-under-SSE-content-type guard as handleStreamResponse (see rationale there).
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		br := bufio.NewReaderSize(response.Body, 4*1024)
		peek, err := br.Peek(1)
		if err == nil && len(peek) > 0 && peek[0] == '{' {
			body, _ := io.ReadAll(io.LimitReader(br, 16*1024))
			response.Body.Close()
			return fmt.Errorf("upstream %d (stream content-type) body: %s", response.StatusCode, string(body))
		}
		response.Body = io.NopCloser(br)
	}

	// Decompress any upstream Content-Encoding before the SSE reader (see the
	// stream handler above); no-op on the common identity path.
	if err := unwrapResponseEncoding(response); err != nil {
		return fmt.Errorf("failed to unwrap upstream response encoding: %w", err)
	}

	type sseReadResult struct {
		data string
		err  error
	}
	// Same prefetch rationale as handleStreamResponse's cap-8 results channel.
	results := make(chan sseReadResult, 8)
	// See handleStreamResponse: done lets a reader parked on a full-buffer send exit when this
	// consumer returns early (idle-timeout / error) instead of leaking for the process life.
	done := make(chan struct{})
	defer close(done)
	safe.SafeGo("relay-sse-reader-nonstream", func() {
		defer close(results)
		readCfg := &sse.ReadConfig{MaxEventSize: maxSSEEventSize}
		for ev, err := range sse.Read(response.Body, readCfg) {
			if err != nil {
				select {
				case results <- sseReadResult{err: err}:
				case <-done:
				}
				return
			}
			select {
			case results <- sseReadResult{data: ev.Data}:
			case <-done:
				return
			}
		}
	})

	// A stalled or empty upstream must not hang a non-stream client until its own
	// deadline: mirror handleStreamResponse's first-token guard so we fail fast
	// (and let the balancer switch channels) when no meaningful token arrives.
	// Heartbeats / prelude events do NOT reset this — only a real token disarms it
	// below — so a ping-only stall is caught here rather than slipping past the
	// idle timeout, which every event (pings included) resets.
	var firstTokenTimer *time.Timer
	var firstTokenC <-chan time.Time
	if ra.firstTokenTimeOutSec > 0 {
		budget := time.Duration(ra.firstTokenTimeOutSec) * time.Second
		// 识别阶段已耗的时间计入首 token 预算, 不重新赠送完整窗口(F8)。
		// 识别本身受同一超时约束(超时即失败), 所以剩余额正常总是正数;
		// 边界处(识别恰好耗尽预算)只留排空内存缓冲的下限, 避免定时器和
		// 已缓冲事件赛跑。
		budget -= identifyElapsed
		if budget < firstTokenHandoffFloor {
			budget = firstTokenHandoffFloor
		}
		firstTokenTimer = time.NewTimer(budget)
		firstTokenC = firstTokenTimer.C
		defer func() {
			if firstTokenTimer != nil {
				firstTokenTimer.Stop()
			}
		}()
	}

	// No downstream client stream here, so we also guard against a stalled or
	// ping-only upstream with the same idle cutoff handleStreamResponse uses.
	var dataTimeoutC <-chan time.Time
	var dataTimeoutTimer *time.Timer
	dataIntervalTimeout := internalTestExtraTimeoutBudget(relayAttemptGin(ra), ctx, currentStreamDataIntervalTimeout())
	if dataIntervalTimeout > 0 {
		dataTimeoutTimer = time.NewTimer(dataIntervalTimeout)
		dataTimeoutC = dataTimeoutTimer.C
		defer dataTimeoutTimer.Stop()
	}
	// 第三道钟: 整次请求的绝对时长上限。刻意在这里只取"剩余额度", 所以它跨尝试是绝对的——
	// 换渠道/重试都继承剩下的部分, 不会重新赠送一个完整窗口; 上游持续吐字节也重置不了它。
	totalTimeoutC, stopTotalTimeout := ra.armTotalTimeout()
	defer stopTotalTimeout()
	resetDataTimeout := func() {
		if dataTimeoutTimer == nil {
			return
		}
		if !dataTimeoutTimer.Stop() {
			select {
			case <-dataTimeoutTimer.C:
			default:
			}
		}
		dataTimeoutTimer.Reset(dataIntervalTimeout)
	}
	disarmFirstToken := func() {
		if firstTokenTimer != nil {
			if !firstTokenTimer.Stop() {
				select {
				case <-firstTokenTimer.C:
				default:
				}
			}
			firstTokenTimer = nil
			firstTokenC = nil
		}
	}
	var toolCallCompletionTimer *time.Timer
	var toolCallCompletionC <-chan time.Time
	armToolCallCompletionFallback := func() {
		if toolCallCompletionTimer == nil {
			toolCallCompletionTimer = time.NewTimer(toolCallCompletionGracePeriod)
			toolCallCompletionC = toolCallCompletionTimer.C
			return
		}
		if !toolCallCompletionTimer.Stop() {
			select {
			case <-toolCallCompletionTimer.C:
			default:
			}
		}
		toolCallCompletionTimer.Reset(toolCallCompletionGracePeriod)
		toolCallCompletionC = toolCallCompletionTimer.C
	}
	disarmToolCallCompletionFallback := func() {
		if toolCallCompletionTimer == nil {
			return
		}
		if !toolCallCompletionTimer.Stop() {
			select {
			case <-toolCallCompletionTimer.C:
			default:
			}
		}
		toolCallCompletionC = nil
	}
	defer disarmToolCallCompletionFallback()

	// The inbound adapter is shared across every channel/key retry (relayRequest.inAdapter)
	// and accumulates stream chunks until a successful GetInternalResponse clears them, so
	// a failed attempt that produced partial content would leak into the successful
	// failover attempt's aggregated body ("OLDNEW"). The keepalive below keeps the client
	// alive long enough for failover to actually land, making that leakage reachable — so
	// reset the adapter's stream state before transforming this attempt's chunks.
	if r, ok := ra.inAdapter.(interface{ ResetStreamAggregation() }); ok {
		r.ResetStreamAggregation()
	}

	// Keep the non-stream client (and any idle-timeout reverse proxy in front of it)
	// warm while a slow/reasoning upstream buffers, mirroring CLIProxyAPI's blank-line
	// keepalive. A "\n" is JSON insignificant whitespace, so it never corrupts the
	// aggregated body; it commits the response head but NOT wroteMeaningfulDownstream,
	// so failover across channels stays possible (see the all-channels-failed path).
	// X-Accel-Buffering: no tells an nginx/1Panel front proxy not to buffer the
	// heartbeats, so they actually reach the client instead of being held back.
	prepareFirstResponseHeaders(ra.c, responseHeadJSON, relayRequestIDString(ra.c))
	var keepaliveC <-chan time.Time
	var keepaliveTicker *time.Ticker
	if keepaliveInterval := currentStreamKeepaliveInterval(); keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		keepaliveC = keepaliveTicker.C
		defer keepaliveTicker.Stop()
	}

	streamDoneSeen := false
	seenMeaningfulChunk := false
	sawUpstreamCompletion := false
	// A chat finish_reason is a real terminal even if the upstream omits [DONE].
	// A partial tool-call delta followed by plain EOF is not; treating it as a
	// successful aggregate fabricates a tool invocation with incomplete args.
	upstreamFinishSeen := false
	requireResponsesCompleted := ra.requiresUpstreamResponsesCompleted(outAdapter)
	messagesTerm := newMessagesTerminal(ra, outAdapter)
readLoop:
	for {
		select {
		case <-ctx.Done():
			_ = response.Body.Close()
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("client disconnected during forced responses stream: %w", err)
			}
			return errors.New("client disconnected during forced responses stream")
		case <-firstTokenC:
			log.Warnf("first token timeout (%ds), switching channel", ra.firstTokenTimeOutSec)
			_ = response.Body.Close()
			return newFirstTokenTimeoutError(ra.firstTokenTimeOutSec)
		case <-dataTimeoutC:
			log.Warnf("forced responses stream data interval timeout (%s), closing upstream stream", dataIntervalTimeout)
			_ = response.Body.Close()
			return &localRelayError{
				status:   http.StatusGatewayTimeout,
				code:     "moxia_upstream_stream_timeout",
				strategy: "stream_data_interval_timeout;upstream_forwarded=true",
				message:  fmt.Sprintf("upstream stream timed out waiting for SSE event (%s)", dataIntervalTimeout),
			}
		case <-totalTimeoutC:
			// 第三道钟到点(非流式聚合路径): 处置同上——已交付诚实收尾, 未交付换家/进救援。
			_ = response.Body.Close()
			if ra.wroteMeaningfulDownstream {
				return ra.committedTotalTimeoutError()
			}
			return ra.totalTimeoutError()
		case <-toolCallCompletionC:
			sawUpstreamCompletion = true
			break readLoop
		case <-keepaliveC:
			// Blank-line heartbeat: JSON insignificant whitespace that keeps the client
			// connection warm without committing content, so failover stays possible.
			// Mark JSON-committed BEFORE the write: a Write that commits the response head
			// then returns a partial-write error would otherwise leave the
			// all-channels-failed path splicing an SSE error into this JSON stream.
			ra.wroteNonStreamJSONKeepalive = true
			// 同一事实也钉在响应上：竞速的 racer 各持一份 relayRequest 副本，收尾路径只
			// 能通过 gin 上下文知道「body 已经是 JSON」（B04）。
			ra.c.Set(nonStreamJSONKeepaliveContextKey, true)
			if werr := writeFirstResponseBeat(ra.c, responseHeadJSON, []byte("\n"), relayRequestIDString(ra.c), nil); werr != nil {
				_ = response.Body.Close()
				return fmt.Errorf("client disconnected during forced responses stream keepalive: %w", werr)
			}
		case r, ok := <-results:
			if !ok {
				break readLoop
			}
			if r.err != nil {
				return fmt.Errorf("failed to read stream event: %w", r.err)
			}
			resetDataTimeout()
			// Same single classification parse as the streaming loop above: the
			// prelude / completed / tool-call-done / [DONE] checks share one decode
			// instead of re-parsing the payload for each of them.
			eventClass := classifyStreamEvent(r.data)
			messagesTerm.Observe("", eventClass)
			if messagesTerm.active && eventClass.isDone {
				// Only a real message_stop completes a Messages upstream; ignore
				// a transport [DONE] sentinel instead of letting it finalize.
				continue
			}
			eventType := eventClass.eventType
			if requireResponsesCompleted && responsesStreamEventIsPrelude(eventType) {
				if _, err := outAdapter.TransformStream(ctx, []byte(r.data)); err != nil {
					return fmt.Errorf("failed to transform responses stream prelude: %w", err)
				}
				continue
			}
			completedNow := eventClass.isCompleted(eventType)
			if messagesTerm.active {
				completedNow = eventClass.eventType == "message_stop"
			}
			if completedNow {
				sawUpstreamCompletion = true
				disarmToolCallCompletionFallback()
				// A terminal completion ends the turn even with zero output tokens, so
				// stop the first-token guard: a prompt empty-but-legitimate finish must
				// not be misreported as a first-token timeout.
				disarmFirstToken()
			} else if ra.shouldTreatResponsesToolCallDoneAsTerminal(outAdapter, eventClass) {
				// Preserve the old compatibility fallback, but wait briefly for the
				// authoritative response.completed event and its usage payload.
				armToolCallCompletionFallback()
				disarmFirstToken()
			}
			isDoneEvent := eventClass.isDone
			if isDoneEvent {
				streamDoneSeen = true
				if !seenMeaningfulChunk && !sawUpstreamCompletion {
					return errors.New("upstream stream ended without internal response")
				}
			}

			_, internalStream, err := ra.transformStreamChunk(ctx, r.data, outAdapter)
			if err != nil {
				return err
			}
			if internalStreamHasFinish(internalStream) {
				upstreamFinishSeen = true
			}
			// Signature-only thinking (display:"omitted") is real content even though it
			// has no visible text; count it before treating the stream as empty.
			if internalStream != nil && internalStream.Object != "[DONE]" && internalStreamHasMeaningfulResponseOrSignature(internalStream) {
				if !seenMeaningfulChunk {
					seenMeaningfulChunk = true
					if ra.metrics != nil && ra.metrics.FirstTokenTime.IsZero() {
						ra.setFirstTokenTime(time.Now())
					}
					// First real token arrived: disarm the first-token guard so a
					// slow-but-progressing upstream is never cut mid-generation.
					disarmFirstToken()
				}
			}
			// A terminal completion carries the full response; stop reading once we have
			// it instead of blocking on a [DONE]/EOF the upstream may never send — that
			// would hang until the idle timeout, and the completion already disarmed the
			// first-token guard. The post-loop path synthesizes the missing [DONE].
			if sawUpstreamCompletion {
				break readLoop
			}
		}
	}
	if !seenMeaningfulChunk && !sawUpstreamCompletion {
		return errors.New("upstream stream ended without internal response")
	}
	// Only the streaming handler checked for a meaningful response followed by
	// EOF without *any* protocol terminal. The non-stream aggregate path used
	// to synthesize a 200 with partial tool arguments and no diagnostic marker.
	// Gemini's original clean-EOF synthesis is intentionally unchanged: its
	// inbound has no compatible in-band error terminal (same protocol exception
	// as the streaming truncation detector).
	if seenMeaningfulChunk && ((messagesTerm.active && !messagesTerm.Complete()) ||
		(!messagesTerm.active && !streamDoneSeen && !sawUpstreamCompletion && !upstreamFinishSeen)) {
		switch ra.inboundType {
		case inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse, inbound.InboundTypeAnthropic:
			ra.outputIncompleteReason = dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal
			return &localRelayError{
				status:   http.StatusBadGateway,
				code:     "moxia_upstream_stream_truncated",
				strategy: "stream_missing_terminal;upstream_forwarded=true",
				message:  "upstream stream ended before a terminal event",
			}
		}
	}
	if !streamDoneSeen && ra.shouldSynthesizeStreamDone() {
		if _, err := ra.synthesizeStreamDone(ctx); err != nil {
			return err
		}
	}

	internalResponse, err := ra.inAdapter.GetInternalResponse(ctx)
	if err != nil {
		return fmt.Errorf("failed to aggregate forced responses stream: %w", err)
	}
	if internalResponse == nil {
		return errors.New("upstream stream ended without internal response")
	}
	inResponse, err := ra.inAdapter.TransformResponse(ctx, internalResponse)
	if err != nil {
		return fmt.Errorf("failed to transform forced responses stream: %w", err)
	}
	// 凭据脱敏: 聚合出的调用端格式 body 在写下游前一次性还原占位符。还原失败一律 fail-closed:
	// 头未提交时由上层 failover; 头已由空行 keepalive 提交且无更优渠道时, 请求级收尾路径
	// (relay.go writeNonStreamJSONError) 会写出带内 JSON 错误 —— 绝不把未还原的
	// {{Redact:…}} 占位符当 200 返回给调用方。
	if ra.redactSession != nil && ra.redactApplied {
		restored, rerr := ra.redactAuditRestoreJSONBody(inResponse)
		if rerr != nil {
			return fmt.Errorf("redact: restored aggregated inbound response failed: %w", rerr)
		}
		inResponse = restored
	}
	ra.wroteMeaningfulDownstream = true
	ra.releaseRescueDeadline()
	if ra.wroteNonStreamJSONKeepalive {
		// Response head already committed by blank-line keepalives; append the aggregated
		// JSON body — valid JSON after the leading insignificant whitespace.
		if _, werr := ra.c.Writer.Write(inResponse); werr != nil {
			return fmt.Errorf("failed to write aggregated forced responses body: %w", werr)
		}
		ra.c.Writer.Flush()
	} else {
		prepareFirstResponseHeaders(ra.c, responseHeadJSON, relayRequestIDString(ra.c))
		ra.c.Header("Content-Length", strconv.Itoa(len(inResponse)))
		ra.c.Data(http.StatusOK, "application/json", inResponse)
	}
	return nil
}
