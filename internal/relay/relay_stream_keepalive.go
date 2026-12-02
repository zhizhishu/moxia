package relay

import (
	"context"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/utils/safe"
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
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
}

func (ra *relayAttempt) setDownstreamSSEHeaders() { setDownstreamSSEHeadersCtx(ra.c) }

// startDownstreamFirstByteKeepalive is the context-only sibling of
// (*relayAttempt).startFirstByteKeepalive for the raw-protocol streaming path
// (codex /responses etc.), which has no relayAttempt. It injects ignorable SSE comment
// heartbeats (":\n\n") to the downstream client while a streaming request waits for its
// first upstream byte, so a slow-first-token upstream does not trip the client's idle
// timeout. It commits the SSE / anti-buffering headers before the first heartbeat so a
// front proxy does not buffer them. The returned stop() halts injection and waits
// (WaitGroup) for the goroutine to exit, so the caller's later writes to c.Writer never
// race it. Downstream-only: it never touches the upstream request, so it cannot affect
// the codex/claude/gemini upstream fingerprint, and it only ever writes ignorable
// comments (never a committed envelope), so a pre-content upstream failure can still fail
// over. delay<=0 or interval<=0 is a no-op.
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

// startDownstreamKeepaliveWithDelay injects ignorable SSE comment heartbeats (":\n\n")
// downstream after delay, then every relay_stream_keepalive_interval_seconds, until the
// returned stop func is called. delay<=0 or interval<=0 is a no-op.
func startDownstreamKeepaliveWithDelay(ctx context.Context, c *gin.Context, delay time.Duration) func() {
	return startDownstreamKeepaliveWithDelayUnless(ctx, c, delay, nil)
}

// startDownstreamKeepaliveWithDelayUnless is startDownstreamKeepaliveWithDelay with a veto: while
// skip() reports true the loop stays alive but writes nothing, so the response is not committed and
// a failover that ends in failure can still hand back a real status code (see
// relayRequest.suppressPreContentKeepalive). Setting the headers is not a commit — only the first
// body write is, which is why the veto can withhold the response head too.
func startDownstreamKeepaliveWithDelayUnless(ctx context.Context, c *gin.Context, delay time.Duration, skip func() bool) func() {
	if delay <= 0 {
		return func() {}
	}
	interval := currentStreamKeepaliveInterval()
	if interval <= 0 {
		return func() {}
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	stopped := false
	wg.Add(1)
	safe.SafeGo("first-byte-keepalive-raw", func() {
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
				// Vetoed: withhold the write (and with it the header commit) so the response stays
				// uncommitted; keep looping in case the veto lifts.
				mu.Unlock()
			} else {
				if !headersSet {
					// Commit the anti-buffering headers before the first heartbeat byte so a
					// front proxy (nginx/OpenResty) forwards the pre-content heartbeats instead
					// of buffering them. proxySSEWithOptions re-sets the same headers later
					// (idempotent, no-op once committed).
					setDownstreamSSEHeadersCtx(c)
					headersSet = true
				}
				_, werr := c.Writer.Write([]byte(":\n\n"))
				c.Writer.Flush()
				mu.Unlock()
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
		if !ra.prewarmStopped {
			ra.setDownstreamSSEHeaders()
		}
		ra.prewarmMu.Unlock()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			ra.prewarmMu.Lock()
			if ra.prewarmStopped {
				ra.prewarmMu.Unlock()
				return
			}
			if ra.suppressPreContentKeepalive.Load() && !ra.wroteBusinessData {
				// 假成功防线 (见 relayRequest.suppressPreContentKeepalive): 救援期间一律不发预内容
				// 心跳 —— 心跳会提交 200, 让"全渠道失败"变成调用方眼里的"成功但空回答"。
				ra.prewarmMu.Unlock()
			} else {
				_, werr := ra.c.Writer.Write(ra.streamKeepaliveData())
				ra.c.Writer.Flush()
				ra.prewarmMu.Unlock()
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
			ra.prewarmMu.Lock()
			ra.prewarmStopped = true
			ra.prewarmMu.Unlock()
			close(done)
			wg.Wait()
		})
	}
}
