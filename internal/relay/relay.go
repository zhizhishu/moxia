package relay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tmaxmax/go-sse"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

// handleStreamResponse 处理流式响应
func (ra *relayAttempt) handleStreamResponse(ctx context.Context, response *http.Response, outAdapter model.Outbound) error {
	resetOutboundResponseState(outAdapter)
	// 这条新流从零开始记「首个自报模型名」：换模型判定只在同一条流内部成立，
	// 同一 attempt 里 goto 重试换适配器会合法地换名字，不能把上一条流的名字带进来；
	// 首字时间同理，上一条流的时间戳不能继续挂在这次响应上。
	ra.resetResponseObservationForNewResponse()

	if ct := response.Header.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "text/event-stream") {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 16*1024))
		return fmt.Errorf("upstream returned non-SSE content-type %q for stream request: %s", ct, string(body))
	}

	// Some upstreams return HTTP errors (500/502/503) with Content-Type: text/event-stream
	// but a JSON error body. The SSE reader chokes on JSON, produces zero events, and the
	// relay reports the opaque "upstream stream ended without internal response". Peek the
	// first byte: if the body starts with '{' and the status is not 2xx, read it as a JSON
	// error and surface the upstream message instead of swallowing it behind a stream error.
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

	if err := unwrapResponseEncoding(response); err != nil {
		return fmt.Errorf("failed to unwrap upstream response encoding: %w", err)
	}
	// 设置 SSE 响应头：必须走共享出口，第一次写（含心跳注释）之前就把 request-id 两个头
	// 都钉上——头一提交就再也写不进去了，客户端只能从错误文案里找回同一个 ID（B06）。
	prepareFirstResponseHeaders(ra.c, responseHeadSSE, relayRequestIDString(ra.c))
	firstToken := true

	type sseReadResult struct {
		eventType string
		data      string
		err       error
	}
	// A small buffer lets the reader prefetch upcoming SSE events while this consumer
	// transforms/writes the current one, smoothing inter-token jitter; done-select in
	// the reader keeps early exits leak-free regardless of buffer size.
	results := make(chan sseReadResult, 8)
	// done is closed when this handler returns on ANY path (first-token / data-interval
	// timeout, client disconnect via ctx, a transform/write error, or normal stream end).
	// The reader's channel sends select on it, so a reader parked on `results <- ...` after
	// the consumer already left — an early timeout/disconnect that never drains the cap-1
	// channel — unblocks and exits instead of leaking a goroutine (and its buffered event)
	// for the process lifetime.
	done := make(chan struct{})
	defer close(done)
	safe.SafeGo("relay-sse-reader", func() {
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
			case results <- sseReadResult{eventType: ev.Type, data: ev.Data}:
			case <-done:
				return
			}
		}
	})

	var firstTokenTimer *time.Timer
	var firstTokenC <-chan time.Time
	if firstToken && ra.firstTokenTimeOutSec > 0 {
		firstTokenTimer = time.NewTimer(time.Duration(ra.firstTokenTimeOutSec) * time.Second)
		firstTokenC = firstTokenTimer.C
		defer func() {
			if firstTokenTimer != nil {
				firstTokenTimer.Stop()
			}
		}()
	}

	var keepaliveC <-chan time.Time
	var keepaliveTicker *time.Ticker
	keepaliveInterval := currentStreamKeepaliveInterval()
	if keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		keepaliveC = keepaliveTicker.C
		defer keepaliveTicker.Stop()
	}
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
	// Closure, not a direct defer: when the ceiling passes while content is still flowing the
	// cut point re-arms, and the timer that then needs stopping is the new one.
	defer func() { stopTotalTimeout() }()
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
	// A few Responses-compatible providers omit response.completed after a sequential
	// tool call, so the relay historically treated output_item.done as a terminal
	// fallback. Give a conforming provider a short chance to send response.completed
	// first: that event carries authoritative usage, including cached_tokens. Returning
	// immediately at output_item.done silently discarded that usage after Codex requests
	// began consistently setting parallel_tool_calls=false.
	toolFallback := newToolCallCompletionFallback()
	armToolCallCompletionFallback := toolFallback.arm
	disarmToolCallCompletionFallback := toolFallback.disarm
	defer disarmToolCallCompletionFallback()

	lastWriteAt := time.Now()
	streamDoneSeen := false
	upstreamResponsesCompletedSeen := false
	upstreamTerminalSeen := false
	sawUpstreamCompletion := false
	seenMeaningfulChunk := false
	// upstreamFinishSeen records a real per-turn stop marker on the upstream wire
	// (choices[].finish_reason). It is a terminal marker the other flags do not
	// capture, and the truncation detector must honour it so a chat upstream that
	// ends after a finish_reason chunk (no [DONE]) is not misreported as truncated.
	upstreamFinishSeen := false
	// responsesToolCallTerminalSeen records a responses sequential-CLI tool-call-done
	// that the relay treats as the turn's terminal boundary (the grace-timer path
	// synthesizes the terminal for it). It is a legitimate end, so the truncation
	// detector must not fire after one.
	responsesToolCallTerminalSeen := false
	requireResponsesCompleted := ra.requiresUpstreamResponsesCompleted(outAdapter)
	nativeState := newNativeResponsesStreamState(ra, outAdapter)
	compacting := requireResponsesCompleted && ra.internalRequest.IsResponsesCompactionTrigger()
	compactionCount := 0
	messagesTerm := newMessagesTerminal(ra, outAdapter)
	streamTerminalSeen := func() bool {
		if messagesTerm.active {
			return messagesTerm.Complete()
		}
		if !seenMeaningfulChunk {
			return false
		}
		if streamDoneSeen || upstreamTerminalSeen || (nativeState != nil && nativeState.terminalSeen) {
			return true
		}
		return requireResponsesCompleted && upstreamResponsesCompletedSeen
	}
	// upstreamStreamTruncated reports the half-stream truncation the two "benign end"
	// branches below would otherwise misreport as success: real content already reached
	// the client, yet the upstream produced NO terminal signal for its protocol at all.
	// The negative set is exhaustive per protocol so a legitimate end is never
	// misreported: the [DONE] sentinel (streamDoneSeen), the message_stop /
	// response.completed envelope (upstreamTerminalSeen / sawUpstreamCompletion), a chat
	// choices[].finish_reason (upstreamFinishSeen) and the responses sequential-CLI
	// tool-call-done (responsesToolCallTerminalSeen). Gemini is deliberately excluded:
	// its inbound has no in-band failure frame, and its clean-EOF [DONE] synthesis is a
	// legitimate end that flushes buffered tool calls, so its behaviour must not change.
	upstreamStreamTruncated := func() bool {
		if !ra.wroteMeaningfulDownstream {
			return false
		}
		switch ra.inboundType {
		case inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse, inbound.InboundTypeAnthropic:
		default:
			return false
		}
		if messagesTerm.active {
			// A real upstream Messages turn completes only on message_stop.
			// stop_reason (message_delta), [DONE], and bare EOF cannot sign it.
			return !messagesTerm.Complete()
		}
		return !upstreamTerminalSeen && !streamDoneSeen && !sawUpstreamCompletion &&
			!upstreamFinishSeen && !responsesToolCallTerminalSeen
	}
	// geminiMidFrameTruncated 是 gemini 入站的断流判定（fix-1127 第 4 项）。
	// gemini 不被上面的通用截断检测覆盖——事件边界上的无终端干净 EOF 对它是
	// 合法收尾（上游常这么结束，成功收尾合成冲刷缓冲工具调用的行为被既有测试
	// 钉死）。但「帧中断流」永远不是合法收尾：此时合成 [DONE] 会把半截工具调用
	// 冲刷成看似完整的 functionCall、把一次断流伪装成干净结束。判定条件与通用
	// 检测同一套负集，只是触发源收窄到 mid-frame 断流一种。
	geminiMidFrameTruncated := func() bool {
		if ra.inboundType != inbound.InboundTypeGemini || !ra.wroteMeaningfulDownstream {
			return false
		}
		return !upstreamTerminalSeen && !streamDoneSeen && !sawUpstreamCompletion &&
			!upstreamFinishSeen && !responsesToolCallTerminalSeen
	}
	writeStreamData := func(data []byte) error {
		if len(data) == 0 {
			return nil
		}
		prepareFirstResponseHeaders(ra.c, responseHeadSSE, relayRequestIDString(ra.c))
		if _, err := ra.c.Writer.Write(data); err != nil {
			log.Infof("client disconnected during stream write: %v", err)
			return fmt.Errorf("client disconnected during stream write: %w", err)
		}
		ra.c.Writer.Flush()
		lastWriteAt = time.Now()
		return nil
	}
	writeSynthesizedDone := func() error {
		if streamDoneSeen || !ra.shouldSynthesizeStreamDone() || (nativeState != nil && nativeState.terminalSeen) {
			return nil
		}
		data, err := ra.synthesizeStreamDone(ctx)
		if err != nil {
			return err
		}
		// 凭据脱敏: 合成帧同样要过还原闸门。这一帧是 oct 自己造的 (上游那帧可能根本没有
		// 正文), 而它的正文/工具参数取自入站适配器的累积状态 — 累积的是上游发来的、已脱敏
		// 的值。此前只有上游来的帧过闸门 (见下面逐事件路径), 合成帧直接写下游, 于是客户端
		// 在收尾帧 (Responses response.completed / 工具参数) 里拿到的是占位符, 而同一份文本
		// 的其它副本都已还原。调用方必须在本函数之后 flush: 还原器可能因前一个事件仍在等
		// 占位符闭合而把本帧排在队尾, 只有 Finish 才会按 FIFO 吐净。
		if len(data) > 0 {
			restored, rerr := ra.restoreClientStreamSse(data)
			if rerr != nil {
				log.Errorf("redact: client-format synthesized-stream restore failed: %v", rerr)
				return &localRelayError{
					status:   http.StatusBadGateway,
					code:     "moxia_upstream_stream_error",
					strategy: "stream_restore_error;upstream_forwarded=true",
					message:  fmt.Sprintf("failed to restore synthesized stream terminal event: %v", rerr),
				}
			}
			data = restored
		}
		if err := writeStreamData(data); err != nil {
			return err
		}
		streamDoneSeen = true
		return nil
	}

	// Deferred-commit opener buffer: withhold prelude events until real content arrives,
	// with a hard 1MiB bound so an opener-only upstream cannot buffer forever.
	const maxPendingPreludeBytes = 1 << 20
	prelude := newStreamPreludeBuffer(maxPendingPreludeBytes, func() { _ = response.Body.Close() }, nativeState)
	commitPendingPrelude := func() error {
		if ra.wroteMeaningfulDownstream {
			return nil
		}
		if err := ra.requestState.commitBusiness(); err != nil {
			return err
		}
		pending := prelude.commit()
		if len(pending) > 0 {
			if err := writeStreamData(pending); err != nil {
				return err
			}
		}
		ra.wroteMeaningfulDownstream = true
		ra.noteMeaningfulContent()
		// Commit reached the client: the response is recovered, so release the rescue
		// deadline and let the body stream under the client context.
		ra.releaseRescueDeadline()
		return nil
	}
	nativeDone := newStreamTimer()
	defer nativeDone.stop()

	// 凭据脱敏: 收尾/终止/报错前把客户端格式还原缓冲吐净 — 缓冲里是真实模型输出。
	flushRedactRestore := func() error { return ra.flushRedactRestoreStream(writeStreamData) }

	if data, err := ra.streamPreludeData(ctx, outAdapter); err != nil {
		return err
	} else if len(data) > 0 {
		// Buffer the synthesized responses-over-chat opener (response.created) rather
		// than flushing it, so it takes part in deferred commit like any other opener.
		// Deliberately do NOT arm/cancel the first-token timer here: the opener is not
		// real content, so the slow-first-token channel switch must stay armed until an
		// actual content chunk arrives.
		if err := prelude.addOld(data); err != nil {
			return err
		}
	}

	for {
		select {
		case <-ctx.Done():
			log.Infof("client disconnected, stopping stream")
			if streamTerminalSeen() {
				log.Infof("client disconnected after stream terminal event; treating stream as completed")
				return nil
			}
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("client disconnected during stream: %w", err)
			}
			return errors.New("client disconnected during stream")
		case <-firstTokenC:
			log.Warnf("first token timeout (%ds), switching channel", ra.firstTokenTimeOutSec)
			_ = response.Body.Close()
			return newFirstTokenTimeoutError(ra.firstTokenTimeOutSec)
		case <-keepaliveC:
			if time.Since(lastWriteAt) >= keepaliveInterval {
				if err := writeStreamData(ra.streamKeepaliveData()); err != nil {
					return err
				}
			}
		case <-dataTimeoutC:
			log.Warnf("stream data interval timeout (%s), closing upstream stream", dataIntervalTimeout)
			_ = response.Body.Close()
			return &localRelayError{
				status:   http.StatusGatewayTimeout,
				code:     "moxia_upstream_stream_timeout",
				strategy: "stream_data_interval_timeout;upstream_forwarded=true",
				message:  fmt.Sprintf("upstream stream timed out waiting for SSE event (%s)", dataIntervalTimeout),
			}
		case <-totalTimeoutC:
			// 第三道钟到点。它只管"救援等待"——等首内容、等重试/换渠道；一条**正在真出内容**的流
			// 不许被它砍断(大领导 2026-10 口径)。所以先看内容是否仍在流动：仍在流动就续期再看，
			// 不流动才按"已交付⇒诚实收尾 / 未交付⇒换家救援"处置。续期信号只认实质内容，无内容
			// 事件(心跳/开场)不续期——与 bd1bfb3 的绝对时钟口径一致。
			if ra.wroteMeaningfulDownstream && !ra.meaningfulContentIdle() {
				log.Warnf("relay request total timeout (%s) reached while content is still flowing, letting the stream run", ra.totalBudget)
				totalTimeoutC, stopTotalTimeout = ra.rearmTotalTimeoutCheck()
				continue
			}
			// 上游"一直在慢慢吐字节/一直在发开场事件"时上面两道钟都不会响, 只有这里能结束它。
			_ = response.Body.Close()
			if ra.wroteMeaningfulDownstream {
				return ra.committedTotalTimeoutError()
			}
			return ra.totalTimeoutError()
		case <-nativeDone.ch:
			return nil
		case <-toolFallback.c:
			if !seenMeaningfulChunk {
				return errors.New("upstream stream ended without internal response")
			}
			if err := commitPendingPrelude(); err != nil {
				return err
			}
			// 凭据脱敏: 合成帧先写 (它会进还原器, 可能被前一个未闭合的占位符挡在队尾),
			// 再 flush 才能把缓冲按 FIFO 吐净。
			if err := writeSynthesizedDone(); err != nil {
				return err
			}
			if err := flushRedactRestore(); err != nil {
				return err
			}
			return nil
		case r, ok := <-results:
			if !ok {
				log.Infof("stream end")
				if !seenMeaningfulChunk && !sawUpstreamCompletion {
					return errors.New("upstream stream ended without internal response")
				}
				// A genuine completion (terminal event / [DONE] / upstream-completed
				// seen): flush any buffered opener so the client still gets a valid —
				// if empty — turn before we finish.
				if err := commitPendingPrelude(); err != nil {
					return err
				}
				// Upstream half-stream truncation: real content already reached the client,
				// yet the upstream ended with NO terminal marker at all. Synthesizing a
				// success tail here would fake a completed turn (and record the request as a
				// success); surface the failure in-band instead. Still return nil: returning
				// an error after business data was delivered could trigger a channel swap and
				// opaque replay of the whole body, which the SOP forbids.
				if upstreamStreamTruncated() {
					// 截断不是正常收尾: 先把还原缓冲吐净, 再写带内失败帧。
					if err := flushRedactRestore(); err != nil {
						return err
					}
					// 观测: 本条尝试交付的输出不完整(上游缺终止事件)。
					ra.outputIncompleteReason = dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal
					ra.writeTruncatedStreamTerminal()
					log.Warnf("upstream stream truncated before terminal event; wrote in-band failure frame (inbound=%v)", ra.inboundType)
					return ra.committedStreamTruncatedError()
				}
				// 凭据脱敏: 合成帧先写 (进还原器), 再 flush 把缓冲按 FIFO 吐净。
				if err := writeSynthesizedDone(); err != nil {
					return err
				}
				if err := flushRedactRestore(); err != nil {
					return err
				}
				return nil
			}
			if r.err != nil {
				// go-sse 在上游没发 data:[DONE] / 完整事件边界就断开时返回
				// io.ErrUnexpectedEOF（错误串 "unexpected end of input"）。这是「流自然
				// 结束」而非协议错误：已提交过内容就按正常结束收尾（补 [DONE]），别再
				// 弹 error、也别触发换渠道——否则下游会误以为上游失败而中止。
				if isBenignUpstreamStreamEnd(r.err) {
					if seenMeaningfulChunk || sawUpstreamCompletion {
						if err := commitPendingPrelude(); err != nil {
							return err
						}
						// Upstream half-stream truncation (see the closed-channel branch above):
						// a "benign" read end with content already delivered but no terminal
						// marker is exactly the fake-success case — write the failure frame and
						// still return nil to avoid an opaque replay after business data.
						if upstreamStreamTruncated() {
							// 截断不是正常收尾: 先把还原缓冲吐净, 再写带内失败帧。
							if err := flushRedactRestore(); err != nil {
								return err
							}
							// 观测: 同上 — 输出不完整，按不可重试失败收口。
							ra.outputIncompleteReason = dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal
							ra.writeTruncatedStreamTerminal()
							log.Warnf("upstream stream truncated before terminal event; wrote in-band failure frame (inbound=%v)", ra.inboundType)
							return ra.committedStreamTruncatedError()
						}
						// 凭据脱敏: 合成帧先写 (进还原器), 再 flush 把缓冲按 FIFO 吐净。
						// gemini 帧中断流（fix-1127 第 4 项）：断在半帧上永远不是干净
						// 结束。gemini 客户端认哪种带内错误帧无法确认（Gemini 流式没有
						// 文档化的中途错误帧，参考项目也无一一致做法），按用户拍板的
						// 回落：只记错误日志、不伪造干净结束——不合成 [DONE]（半截工具
						// 调用不冲刷）、记下输出不完整，流就此结束（缺 finishReason
						// 收尾帧本身就是客户端可辨的「不完整」信号）。仍返回 nil：
						// 业务数据已交付，报错会触发换渠道整体重放，SOP 禁止。
						if isMidFrameStreamTruncation(r.err) && geminiMidFrameTruncated() {
							if err := flushRedactRestore(); err != nil {
								return err
							}
							ra.outputIncompleteReason = dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal
							ra.writeTruncatedStreamTerminal()
							log.Warnf("gemini upstream stream truncated mid-frame before terminal event; no in-band frame written (format unconfirmed), stream ends without a finishReason terminal (inbound=%v)", ra.inboundType)
							return ra.committedStreamTruncatedError()
						}
						if err := writeSynthesizedDone(); err != nil {
							return err
						}
						if err := flushRedactRestore(); err != nil {
							return err
						}
						return nil
					}
					return errors.New("upstream stream ended without internal response")
				}
				log.Warnf("failed to read event: %v", r.err)
				// 凭据脱敏: 已提交后报错前先吐还原缓冲, 再走现有带内错误事件机制。
				if ra.wroteMeaningfulDownstream {
					if flushErr := flushRedactRestore(); flushErr != nil {
						log.Errorf("redact: flush before stream error failed: %v", flushErr)
					}
				}
				return fmt.Errorf("failed to read stream event: %w", r.err)
			}
			// Classify once; after a native terminal only [DONE] is accepted (late
			// business events are ignored without resetting timers or progress).
			eventClass := classifyStreamEvent(r.data)
			messagesTerm.Observe(r.eventType, eventClass)
			if eventClass.isDone && (messagesTerm.active || (compacting && !sawUpstreamCompletion)) {
				// A transport sentinel cannot replace message_stop or the V2 completion.
				continue
			}
			if nativeState != nil && nativeState.terminalSeen && !eventClass.isDone {
				continue
			}
			resetDataTimeout()
			eventType := eventClass.eventType
			if eventType == "response.completed" {
				upstreamResponsesCompletedSeen = true
			}
			isTerminalEvent := eventClass.isTerminal(r.eventType)
			if messagesTerm.active {
				isTerminalEvent = eventClass.eventType == "message_stop"
			}
			if isTerminalEvent {
				disarmToolCallCompletionFallback()
			} else if ra.shouldTreatResponsesToolCallDoneAsTerminal(outAdapter, eventClass) {
				armToolCallCompletionFallback()
				responsesToolCallTerminalSeen = true
			}
			if isTerminalEvent {
				upstreamTerminalSeen = true
			}
			completedNow := eventClass.isCompleted(r.eventType)
			if messagesTerm.active {
				completedNow = eventClass.eventType == "message_stop"
			}
			if completedNow {
				sawUpstreamCompletion = true
			}
			if nativeState == nil && requireResponsesCompleted && responsesStreamEventIsPrelude(eventType) {
				if _, err := outAdapter.TransformStream(ctx, []byte(r.data)); err != nil {
					log.Warnf("failed to transform responses stream prelude: %v", err)
					return fmt.Errorf("failed to transform responses stream prelude: %w", err)
				}
				continue
			}
			isDoneEvent := eventClass.isDone
			if isDoneEvent {
				streamDoneSeen = true
				if !seenMeaningfulChunk && !sawUpstreamCompletion {
					return errors.New("upstream stream ended without internal response")
				}
			}

			data, internalStream, err := ra.transformStreamChunk(ctx, r.data, outAdapter)
			meaningfulNow := internalStream != nil && internalStream.Object != "[DONE]" && internalStreamHasMeaningfulResponse(internalStream)
			if meaningfulNow {
				seenMeaningfulChunk = true
			}
			if internalStreamHasFinish(internalStream) {
				upstreamFinishSeen = true
			}
			if err != nil {
				// A 200 SSE stream can still carry an upstream error event, and an
				// invalid_encrypted_content refusal arrives exactly this way. Record the
				// ciphertexts before returning so the NEXT turn stops resending them, then
				// decide whether this attempt may still be retried at all: once real
				// content reached the client the stream is committed and a replay would
				// duplicate output, so remembering is the only safe action left.
				if isResponsesEncryptedContentError(err.Error()) {
					ra.rememberRejectedResponsesEncryptedContent()
					log.Warnf("upstream rejected encrypted reasoning content mid-stream on channel %s (already forwarded=%v)", ra.channel.Name, ra.wroteMeaningfulDownstream)
				}
				return &localRelayError{
					status:   http.StatusBadGateway,
					code:     "moxia_upstream_stream_error",
					strategy: "stream_transform_error;upstream_forwarded=true",
					message:  fmt.Sprintf("failed to transform stream event: %v", err),
					cause:    err,
				}
			}
			if compacting && (completedNow || eventType == "response.output_item.done") {
				n, valid := compactionResults(internalStream)
				compactionCount += n
				if !valid || compactionCount > 1 || (completedNow && compactionCount != 1) {
					// Commit the failure, not a successful empty terminal or a replay.
					if err := commitPendingPrelude(); err != nil {
						return err
					}
					return errors.New("invalid remote compaction result: expected one completed item")
				}
				if completedNow && n == 1 {
					// Snapshot only: use the existing adapter's done + completed events.
					nativeState.disable()
				}
			}
			// 凭据脱敏: 在调用端格式产出后、写下游前逐事件还原占位符。占位符跨事件被缓冲时
			// 本次输出为空 (restore 返回空) → 不写, 待闭合半到达后再吐。
			if len(data) > 0 {
				restored, rerr := ra.restoreClientStreamSse(data)
				if rerr != nil {
					log.Errorf("redact: client-format stream restore failed: %v", rerr)
					return &localRelayError{
						status:   http.StatusBadGateway,
						code:     "moxia_upstream_stream_error",
						strategy: "stream_restore_error;upstream_forwarded=true",
						message:  fmt.Sprintf("failed to restore stream event: %v", rerr),
					}
				}
				data = restored
			}
			nativeChunk, nativeKey, data, derr := ra.resolveNativeResponsesEvent(nativeState, r.eventType, eventClass, r.data, isDoneEvent, ra.wroteMeaningfulDownstream, data)
			if derr != nil {
				return &localRelayError{
					status:   http.StatusBadGateway,
					code:     "moxia_upstream_stream_error",
					strategy: "stream_transform_error;upstream_forwarded=true",
					message:  fmt.Sprintf("failed to transform stream event: %v", derr),
					cause:    derr,
				}
			}
			if len(nativeChunk) > 0 {
				if !ra.wroteMeaningfulDownstream && !meaningfulNow {
					if err := prelude.addOld(data); err != nil {
						return err
					}
					if err := prelude.addNative(nativeChunk, nativeKey); err != nil {
						return err
					}
					continue
				}
				data = nativeChunk
			}
			if len(data) == 0 {
				if eventClass.isKeepalive(r.eventType) {
					if writeErr := writeStreamData(ra.streamKeepaliveData()); writeErr != nil {
						return writeErr
					}
				}
				if isTerminalEvent && seenMeaningfulChunk {
					if writeErr := commitPendingPrelude(); writeErr != nil {
						return writeErr
					}
					// 凭据脱敏: 合成帧先进还原器 (可能被未闭合的占位符挡在队尾), 再 flush。
					if writeErr := writeSynthesizedDone(); writeErr != nil {
						return writeErr
					}
					if writeErr := flushRedactRestore(); writeErr != nil {
						return writeErr
					}
					return nil
				}
				continue
			}
			// Deferred commit: before the first real-content chunk, buffer the opener
			// (message_start / response.created / bare role delta) instead of flushing
			// it, and leave the first-token timer armed. Only ignorable comment
			// heartbeats have reached the client, so a pre-content upstream death still
			// fails over. Once content arrives, flush the buffered opener ahead of it and
			// mark the stream committed — later failures then surface to the client.
			if !ra.wroteMeaningfulDownstream && !meaningfulNow {
				if err := prelude.addOld(data); err != nil {
					return err
				}
				continue
			}
			if err := commitPendingPrelude(); err != nil {
				if streamTerminalSeen() && isClientAbortError(err) {
					log.Infof("client disconnected while writing buffered stream opener; treating stream as completed")
					return nil
				}
				return err
			}
			if firstToken {
				ra.setFirstTokenTime(time.Now())
				firstToken = false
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

			if err := writeStreamData(data); err != nil {
				if streamTerminalSeen() && isClientAbortError(err) {
					log.Infof("client disconnected while writing terminal stream data; treating stream as completed")
					return nil
				}
				return err
			}
			if len(nativeChunk) > 0 {
				nativeState.markEmitted(nativeKey)
			}
			if meaningfulNow {
				ra.noteMeaningfulContent()
			}
			if streamTerminalSeen() {
				if nativeState != nil && nativeState.terminalSeen {
					if streamDoneSeen {
						return nil
					}
					nativeDone.arm(nativeResponsesDoneGracePeriod)
					continue
				}
				// 凭据脱敏: 合成帧先写 (进还原器), 再 flush 把缓冲按 FIFO 吐净。
				if err := writeSynthesizedDone(); err != nil {
					return err
				}
				if err := flushRedactRestore(); err != nil {
					return err
				}
				return nil
			}
		}
	}
}
