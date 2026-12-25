package relay

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

func (ra *relayAttempt) streamKeepaliveData() []byte {
	// Before the first meaningful chunk is committed downstream, keep the connection
	// warm with an SSE comment (":\n\n") for EVERY inbound protocol. A comment is
	// ignored by every SSE client and commits nothing, so a pre-content upstream
	// failure can still fail over. An Anthropic "event: ping" would be a real event
	// that must follow message_start — emitting it before commit would both violate
	// the protocol ordering and count as a committed envelope.
	if ra == nil || !ra.wroteMeaningfulDownstream {
		return []byte(":\n\n")
	}
	if ra.inboundType == inbound.InboundTypeAnthropic {
		return []byte("event: ping\ndata: {\"type\":\"ping\"}\n\n")
	}
	return []byte(":\n\n")
}

// setDownstreamSSEHeadersCtx stages the text/event-stream + anti-buffering response
// headers on the downstream writer. Safe to call more than once: gin just overwrites
// the staged values, and it becomes a no-op once the response head is committed.
func setDownstreamSSEHeadersCtx(c *gin.Context) {
	setDownstreamSSEHeadersCtxWithID(c, relayRequestIDString(c))
}

// setDownstreamSSEHeadersCtxWithID 是 setDownstreamSSEHeadersCtx 的显式 ID 版本：心跳
// 协程不在主 goroutine 上，不直接读 gin 上下文（避免与主流程的 Key 写并发），由启动方
// 先把 request id 算好传进来。预内容心跳会把响应头提交成 200，之后再写 request id 头
// 就来不及了，所以必须在提交前写。
func setDownstreamSSEHeadersCtxWithID(c *gin.Context, requestID string) {
	writePublicRequestIDHeader(c, requestID)
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
}

type responseHeadContract int

const (
	responseHeadSSE responseHeadContract = iota
	responseHeadJSON
)

// prepareFirstResponseHeaders is the single first-response-header commit
// decision. It only stages protocol headers while the response head is still
// uncommitted; once anything reached the wire it returns false and never tries
// to "fix" headers after the fact.
func prepareFirstResponseHeaders(c *gin.Context, contract responseHeadContract, requestID string) bool {
	if c == nil || c.Writer == nil || c.Writer.Written() {
		return false
	}
	switch contract {
	case responseHeadSSE:
		setDownstreamSSEHeadersCtxWithID(c, requestID)
	case responseHeadJSON:
		writePublicRequestIDHeader(c, requestID)
		c.Header("Content-Type", "application/json")
		c.Header("X-Accel-Buffering", "no")
	}
	return true
}

// writeFirstResponseBeat writes one keepalive/blank-line beat through the same
// header-commit decision. The first beat stages the complete protocol headers;
// continuation beats only append bytes. committed records a real successful
// write, never an inferred header map mutation.
func writeFirstResponseBeat(c *gin.Context, contract responseHeadContract, beat []byte, requestID string, committed *atomic.Bool) error {
	if len(beat) == 0 || c == nil || c.Writer == nil {
		return nil
	}
	if requestID == "" {
		requestID = relayRequestIDString(c)
	}
	prepareFirstResponseHeaders(c, contract, requestID)
	_, err := c.Writer.Write(beat)
	if err == nil {
		c.Writer.Flush()
		if committed != nil {
			committed.Store(true)
		}
	}
	return err
}

// startDownstreamFirstByteKeepalive is the context-only sibling of
// (*relayAttempt).startFirstByteKeepalive for the raw-protocol streaming path
// (codex /responses etc.), which has no relayAttempt. It injects ignorable SSE comment
// heartbeats (":\n\n") to the downstream client while a streaming request waits for its
// first upstream byte, so a slow-first-token upstream does not trip the client's idle
// timeout. It commits the SSE / anti-buffering headers before the first heartbeat so a
// front proxy does not buffer them. The returned stop() halts injection and waits
// (WaitGroup) for the goroutine to exit, so the caller's later writes to c.Writer never
// race it. Downstream-only: it never touches the upstream request, so it cannot affect
// the codex/claude/gemini upstream fingerprint. delay<=0 or interval<=0 is a no-op.
func startDownstreamFirstByteKeepalive(ctx context.Context, c *gin.Context) func() {
	return startDownstreamKeepaliveWithDelay(ctx, c, currentFirstByteKeepaliveDelay())
}

// startInterventionKeepalive is the hold-loop variant: the intervention hold restarts
// its keepalive every round (stopped before goto runIterator, restarted on re-entry),
// so one round's keepalive lifetime is bounded by the hold backoff cap (~15s) plus the
// attempt time. The 20s first-byte delay would never fire inside a round — the held
// client would sit byte-silent until the rescue budget dies (a codex TUI's ~300s
// stream-idle timeout then races the budget). The dedicated short delay keeps
// "working" heartbeats flowing. Downstream-only; never touches the upstream fingerprint.
func startInterventionKeepalive(ctx context.Context, c *gin.Context) func() {
	return startDownstreamKeepaliveWithDelay(ctx, c, currentInterventionKeepaliveDelay())
}

// startRescueCommitKeepalive is the rescue contract's CONTINUATION heartbeat: the first
// beat has already been written synchronously by writeRescueFirstBeat (so a client cannot
// slip past「救援已确认」→「注释已到」窗口), and this loop only keeps the cadence until
// business content starts or the request finally fails.
//
// A heartbeat is an ignorable SSE comment: it is not business content (wroteMeaningfulDownstream
// stays false, so failover/retry continue), it carries no protocol envelope, and it changes no
// usage/billing figure.
//
// The trade-off is explicit: the head is now committed, so an exhausted rescue CANNOT return a
// real HTTP status for stream clients any more. That is exactly why the final failure path must
// write a protocol-correct in-band error event (see finishRelayRequest).
//
// interval<=0 (admin turned downstream keepalives off) is a no-op — the admin's switch wins.
func startRescueCommitKeepalive(ctx context.Context, c *gin.Context, committed *atomic.Bool) func() {
	if ctx == nil || c == nil || c.Writer == nil {
		return func() {}
	}
	interval := currentStreamKeepaliveInterval()
	if interval <= 0 {
		return func() {}
	}
	// delay = interval: 首拍已同步写出，续拍从下一个间隔开始，绝不把同一拍写两次。
	return startDownstreamKeepalive(ctx, c, interval, nil, committed)
}

// writeRescueFirstBeat 同步写出救援首拍：SSE 头 + request-id（头一提交就写不进去了）+
// 一个注释心跳，全部在调用方 goroutine 写完并 flush。调用方据此区分「客户端还在」与
// 「写失败 = 客户端已断开」；写失败必须原样返回，不能吞成成功。
// interval<=0（管理员关掉下游心跳）时不写任何字节。
func writeRescueFirstBeat(c *gin.Context, committed *atomic.Bool) error {
	if c == nil || c.Writer == nil || currentStreamKeepaliveInterval() <= 0 {
		return nil
	}
	return writeFirstResponseBeat(c, responseHeadSSE, []byte(":\n\n"), relayRequestIDString(c), committed)
}

// startDownstreamKeepaliveWithDelay injects ignorable SSE comment heartbeats (":\n\n")
// downstream after delay, then every relay_stream_keepalive_interval_seconds, until
// the returned stop func is called. delay<=0 or interval<=0 is a no-op.
func startDownstreamKeepaliveWithDelay(ctx context.Context, c *gin.Context, delay time.Duration) func() {
	if delay <= 0 {
		return func() {}
	}
	return startDownstreamKeepalive(ctx, c, delay, nil, nil)
}

// startDownstreamKeepalive is the ONE heartbeat loop. delay==0 means "write the first beat
// now" (the rescue-commit contract); delay>0 waits that long first (first-byte / hold).
// interval<=0 disables it entirely. skip, when non-nil, vetoes the write while it reports
// true (legacy pre-content veto; kept nil on every current path). committed records that a
// beat really reached the downstream writer.
//
// Only one writer: stop() joins the goroutine before returning, so the caller's later
// business/error writes to c.Writer can never interleave with a heartbeat frame.
func startDownstreamKeepalive(ctx context.Context, c *gin.Context, delay time.Duration, skip func() bool, committed *atomic.Bool) func() {
	interval := currentStreamKeepaliveInterval()
	if interval <= 0 || c == nil || c.Writer == nil {
		return func() {}
	}
	// request id 在启动方（主 goroutine）算好：心跳协程不再读 gin 上下文。
	requestID := relayRequestIDString(c)
	done := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	stopped := false
	wg.Add(1)
	safe.SafeGo("downstream-keepalive", func() {
		defer wg.Done()
		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-timer.C:
			}
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		headersSet := false
		for {
			mu.Lock()
			if stopped {
				mu.Unlock()
				return
			}
			if skip != nil && skip() {
				// Vetoed: withhold the write (and with it the header commit); keep looping in
				// case the veto lifts.
				mu.Unlock()
			} else {
				if !headersSet {
					// Commit the anti-buffering headers before the first heartbeat byte so a
					// front proxy (nginx/OpenResty) forwards the pre-content heartbeats instead
					// of buffering them. Every first beat goes through the same decision.
					prepareFirstResponseHeaders(c, responseHeadSSE, requestID)
					headersSet = true
				}
				_, werr := c.Writer.Write([]byte(":\n\n"))
				c.Writer.Flush()
				mu.Unlock()
				if werr == nil && committed != nil {
					committed.Store(true)
				}
				if werr != nil {
					return
				}
			}
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			stopped = true
			mu.Unlock()
			close(done)
			wg.Wait()
		})
	}
}

// startFirstByteKeepalive 在等待上游首字节期间，向下游注入心跳防前置反代空闲掐断。
// 返回的 stop 函数会停止注入并等待注入 goroutine 完全退出（保证之后主写入不与它并发）。
// delay<=0 或 interval<=0 时为 no-op。
func (ra *relayAttempt) startFirstByteKeepalive(ctx context.Context) func() {
	delay := currentFirstByteKeepaliveDelay()
	if delay <= 0 {
		return func() {}
	}
	interval := currentStreamKeepaliveInterval()
	if interval <= 0 {
		return func() {}
	}
	// Reset the stop flag so a second call within the same relayAttempt re-arms the
	// heartbeat — a goto retryWithAdapter fallback (Responses→Chat, cursor/encrypted
	// -content recovery, Anthropic stream→non-stream) re-sends upstream and its slow
	// first byte should be covered too. The prior stop() already joined its goroutine
	// via wg.Wait(), so nothing races this reset.
	ra.prewarmMu.Lock()
	ra.prewarmStopped = false
	ra.prewarmMu.Unlock()
	// request id 在启动方（主 goroutine）算好：心跳协程不再读 gin 上下文。
	requestID := relayRequestIDString(ra.c)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	safe.SafeGo("first-byte-keepalive", func() {
		defer wg.Done()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		// Commit the SSE / anti-buffering headers before the first heartbeat byte: the
		// first Write flushes the response head, and without X-Accel-Buffering:no a front
		// proxy (nginx/OpenResty) would buffer these pre-content heartbeats so the client
		// still sees nothing. handleStreamResponse re-sets the same headers (idempotent)
		// once the upstream response arrives. Guarded by prewarmMu so it is ordered before
		// the writes and never races the main goroutine (which only runs after stop()).
		ra.prewarmMu.Lock()
		if ra.prewarmStopped {
			ra.prewarmMu.Unlock()
			return
		}
		werr := writeFirstResponseBeat(ra.c, responseHeadSSE, ra.streamKeepaliveData(), requestID, &ra.precontentHeartbeatCommitted)
		ra.prewarmMu.Unlock()
		if werr != nil {
			return
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			ra.prewarmMu.Lock()
			if ra.prewarmStopped {
				ra.prewarmMu.Unlock()
				return
			}
			_, werr := ra.c.Writer.Write(ra.streamKeepaliveData())
			ra.c.Writer.Flush()
			ra.prewarmMu.Unlock()
			if werr == nil && ra.relayRequest != nil {
				// 预内容心跳真的写出去了：响应头已提交，最终失败只能走流内错误帧。
				// 记下这个事实，管理员日志才能标记「已保活后流内报错」。
				ra.precontentHeartbeatCommitted.Store(true)
			}
			if werr != nil {
				return
			}
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			ra.prewarmMu.Lock()
			ra.prewarmStopped = true
			ra.prewarmMu.Unlock()
			close(done)
			wg.Wait()
		})
	}
}
