package relay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

// responseIsEventStream reports whether the upstream response carries an SSE
// content-type. Some upstreams (web-chat bridges) ignore "stream": false and reply
// with text/event-stream anyway; handleResponse hands such responses to the
// forced-stream aggregation path so a non-stream client still receives one complete
// JSON response instead of an unmarshal error on the leading 'd' of "data:".
func responseIsEventStream(response *http.Response) bool {
	return strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream")
}

// peekedBody replays a bufio.Reader that was used to Peek a response body.
// bufio.Reader.Peek consumes the underlying stream's error state (its readErr is
// one-shot), so a non-EOF error hit during the peek — e.g. the upstream
// body-size limit error, whose probe read may also swallow the overflow byte —
// would otherwise vanish and the body would end in a clean EOF. peekedBody
// re-injects that error after the replayed bytes are drained.
type peekedBody struct {
	br      *bufio.Reader
	orig    io.Closer
	pending error
}

func (p *peekedBody) Read(b []byte) (int, error) {
	// 缓冲已耗尽且已有暂存错误: 先回放该错误, 绝不再碰底层。Peek 已把 bufio 的
	// readErr 一次性消费掉, 此时 br.Read 会重新读底层——底层若停住会无限延迟
	// 这个已知错误, 若返回别的错误会覆盖首个关键错误(F9)。
	if p.pending != nil && p.br.Buffered() == 0 {
		err := p.pending
		p.pending = nil
		return 0, err
	}
	n, err := p.br.Read(b)
	if n > 0 {
		if err != nil && !errors.Is(err, io.EOF) && p.pending == nil {
			p.pending = err
		}
		return n, nil
	}
	if p.pending != nil && (err == nil || errors.Is(err, io.EOF)) {
		err = p.pending
		p.pending = nil
	}
	return n, err
}

func (p *peekedBody) Close() error { return p.orig.Close() }

// sseFramingPeekWindow is the identification window for the content-type
// fallback: enough bytes to see a physical SSE field line, small enough that
// the probe read stays a bounded prefix of the body.
const sseFramingPeekWindow = 512

// sseFieldLinePresent reports whether any physical line in the peek window
// starts with an SSE field name ("data:"/"event:"). Line-level matching cannot
// misfire on ordinary JSON: in a valid JSON encoding a physical line never
// starts with "data:" or "event:", so string values that merely contain those
// prefixes are not matched.
func sseFieldLinePresent(peek []byte) bool {
	for _, line := range bytes.Split(peek, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(line, []byte("data:")) || bytes.HasPrefix(line, []byte("event:")) {
			return true
		}
	}
	return false
}

// responseBodyLooksLikeSSE is the fallback for upstreams that omit (or mislabel)
// the Content-Type header while still sending SSE: it peeks the first bytes of
// the (already unwrapped) body and reports whether the framing is SSE. The peek
// does not consume the body — peeked bytes are replayed via peekedBody, which
// also preserves any error the peek consumed.
//
// 识别读取被请求取消与首 token 超时预算覆盖(F8): Peek 会一直等满窗口或等错误,
// 一个只发了不足 512 字节前奏就停住的上游会把非流式识别无限挂住——那时聚合器
// 的首 token/间隔超时和心跳都还没启动。超时/取消时关闭真实 body 让停在探测读
// 里的协程返回(带缓冲通道保证它退出), 并返回错误, 上层按普通尝试失败处理,
// 保留既有换渠道行为。探测协程受控: 生命周期就是这一次识别, 识别结束(含超时
// 关闭)即结束, 不留后台读取。
//
// 一旦足以判定帧型(见到 data:/event: 行, 或窗口读满/EOF/错误)立即返回, 不无
// 条件等满窗口。返回的探测耗时由调用方计入聚合器的首 token 预算, 不重新赠送
// 完整窗口。单读者所有权: 探测读完成后才把同一个 body 交给聚合器读。
func (ra *relayAttempt) responseBodyLooksLikeSSE(ctx context.Context, response *http.Response) (bool, time.Duration, error) {
	if response == nil || response.Body == nil {
		return false, 0, nil
	}
	br := bufio.NewReaderSize(response.Body, sseFramingPeekWindow)
	orig := response.Body
	pb := &peekedBody{br: br, orig: orig}
	response.Body = pb

	type probeResult struct {
		peek []byte
		err  error
	}
	resCh := make(chan probeResult, 1)
	safe.SafeGo("relay-sse-framing-probe", func() {
		// 增量 Peek: 每多到一个字节就检查一次是否已可判定, 不等满窗口。
		var (
			peek []byte
			err  error
		)
		for want := 1; want <= sseFramingPeekWindow; want++ {
			peek, err = br.Peek(want)
			if err != nil || sseFieldLinePresent(peek) {
				break
			}
		}
		resCh <- probeResult{peek: peek, err: err}
	})

	startedAt := time.Now()
	var timerC <-chan time.Time
	if ra.firstTokenTimeOutSec > 0 {
		timer := time.NewTimer(time.Duration(ra.firstTokenTimeOutSec) * time.Second)
		defer timer.Stop()
		timerC = timer.C
	}

	select {
	case res := <-resCh:
		elapsed := time.Since(startedAt)
		// 探测协程已结束, 此时回填 pending 才不会与探测读并发。
		pb.pending = res.err
		return sseFieldLinePresent(res.peek), elapsed, nil
	case <-timerC:
		// 关闭真实 body: 停在 Peek 里的探测读随之返回, 协程经带缓冲通道退出。
		// 之后无人再读该 body(本次尝试失败), 不存在并发读。
		_ = orig.Close()
		return false, time.Since(startedAt), fmt.Errorf(
			"upstream response framing not decidable within first-token timeout (%ds)", ra.firstTokenTimeOutSec)
	case <-ctx.Done():
		_ = orig.Close()
		return false, time.Since(startedAt), fmt.Errorf(
			"upstream response identification canceled: %w", ctx.Err())
	}
}

// handleResponse 处理非流式响应
func (ra *relayAttempt) handleResponse(ctx context.Context, response *http.Response, outAdapter model.Outbound) error {
	// 单响应路径：同 handleNonStreamResponseAsStream，清标记以防上一次尝试的流名串进来；
	// 首字时间一并清（纯非流式不盖章，所以这条路径的 ftut 保持 0）。
	ra.resetResponseObservationForNewResponse()

	limitUpstreamResponseBody(response)
	// SSE self-heal: some upstreams (web-chat bridges) ignore "stream": false and
	// reply with an SSE body. Detect it by content-type first and hand the untouched
	// response to the forced-stream aggregation path (it unwraps encoding and guards
	// non-2xx JSON bodies itself), so the non-stream client still gets one complete
	// JSON response. Mirrors the stream path's non-SSE content-type guard in the
	// opposite direction.
	if responseIsEventStream(response) {
		return ra.handleStreamResponseAsNonStream(ctx, response, outAdapter, 0)
	}
	// Codex Responses JSON passthrough keeps compressed bytes verbatim while a decoded
	// copy feeds the outbound parser for usage/identity observation.
	ra.clearEncodedResponsesPassthrough()
	var encodedPassthrough *encodedResponsesPassthrough
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "json") {
		p, err := ra.newEncodedResponsesPassthrough(response, outAdapter)
		if err != nil {
			return fmt.Errorf("failed to decode upstream response encoding: %w", err)
		}
		if p != nil {
			encodedPassthrough = p
			ra.c.Header("Content-Encoding", p.headerValue)
			ra.setEncodedResponsesPassthrough(p)
			defer ra.finishEncodedResponsesStream(p)
		}
	}
	// Decompress any upstream Content-Encoding before the outbound parses the body. The
	// claude/anthropic outbound advertises gzip,deflate,br,zstd and the shared transport has
	// DisableCompression=true, so Go does not auto-decompress here (unlike the streaming path,
	// which already calls unwrapResponseEncoding). No-ops on identity/absent/unknown encoding.
	if encodedPassthrough == nil {
		if err := unwrapResponseEncoding(response); err != nil {
			return fmt.Errorf("failed to unwrap upstream response encoding: %w", err)
		}
	}
	// SSE self-heal fallback: a few upstreams omit (or mislabel) the Content-Type
	// header while still sending SSE; line-level framing detection on the peeked
	// body prefix. Align the header with the body's real framing so the aggregation
	// path's content-type guard accepts the handoff. The identification read is
	// bounded by the request context and the first-token budget (F8): a stalled
	// upstream fails this attempt (existing channel-switch behavior) instead of
	// hanging the non-stream client.
	isSSE, identifyElapsed, identifyErr := ra.responseBodyLooksLikeSSE(ctx, response)
	if identifyErr != nil {
		return identifyErr
	}
	if isSSE {
		if encodedPassthrough != nil {
			response.Header.Del("Content-Encoding")
			ra.c.Writer.Header().Del("Content-Encoding")
			ra.clearEncodedResponsesPassthrough()
		}
		response.Header.Set("Content-Type", "text/event-stream")
		return ra.handleStreamResponseAsNonStream(ctx, response, outAdapter, identifyElapsed)
	}
	internalResponse, err := outAdapter.TransformResponse(ctx, response)
	if err != nil {
		log.Warnf("failed to transform response: %v", err)
		return fmt.Errorf("failed to transform outbound response: %w", err)
	}
	ra.captureUpstreamDeclaredModel(internalResponse)
	// Same response, capture envelope ids before the client projection.
	ra.captureUpstreamEnvelope(internalResponse)
	ra.captureUpstreamIdentity(internalResponse)
	// Project only the copy stored by the inbound adapter.
	clientResponse := ra.projectClientResponse(internalResponse)

	inResponse, err := ra.inAdapter.TransformResponse(ctx, clientResponse)
	if err != nil {
		log.Warnf("failed to transform response: %v", err)
		return fmt.Errorf("failed to transform inbound response: %w", err)
	}
	// 凭据脱敏: 调用端格式 body 在写客户端前还原占位符。失败=显式错误(尚未写客户端,
	// 可 failover), 绝不透传占位符。
	if ra.redactSession != nil && ra.redactApplied {
		restored, rerr := ra.redactAuditRestoreJSONBody(inResponse)
		if rerr != nil {
			return fmt.Errorf("redact: restored inbound response failed: %w", rerr)
		}
		inResponse = restored
	}

	if encodedPassthrough != nil {
		if encodedJSONProjectionNoop(internalResponse, clientResponse) {
			contentType := strings.TrimSpace(response.Header.Get("Content-Type"))
			if contentType == "" {
				contentType = "application/json"
			}
			ra.c.Header("Content-Type", safeDownstreamContentType(contentType))
			if err := encodedPassthrough.flushBuffered(); err != nil {
				return err
			}
			return nil
		}
		encodedPassthrough.stopRaw()
		ra.c.Writer.Header().Del("Content-Encoding")
		ra.clearEncodedResponsesPassthrough()
	}
	ra.c.Data(http.StatusOK, "application/json", inResponse)
	return nil
}

// encodedJSONProjectionNoop reports whether raw upstream JSON already equals
// the client projection; otherwise the decoded/projected body is emitted.
func encodedJSONProjectionNoop(upstream, projected *model.InternalLLMResponse) bool {
	if upstream == nil || projected == nil {
		return false
	}
	return upstream.ID == projected.ID && upstream.Created == projected.Created &&
		upstream.Model == projected.Model && upstream.ServiceTier == projected.ServiceTier &&
		upstream.SystemFingerprint == projected.SystemFingerprint
}
