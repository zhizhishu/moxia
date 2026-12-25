package relay

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

// Raw compressed bytes are held back until the decoded event that produced them
// has been accepted. The retained window covers each decoder's read-ahead plus
// the SSE scanner's decoded chunk (bounded by encodedDecodedReadChunk) so a
// late upstream error event can never be flushed before its safe projection.
const (
	encodedRawReadChunk       = 512
	encodedDecodedReadChunk   = 512
	encodedDecodedBufferLimit = 1 << 20
)

func encodedResponsesHoldback(encoding string) int {
	if encoding == "zstd" {
		// The sync zstd decoder reads one compressed block (max 128 KiB) before
		// yielding decoded bytes.
		return 192 * 1024
	}
	return 8 * 1024
}

func (p *encodedResponsesPassthrough) pendingLenLocked() int {
	return len(p.pending) - p.pendingHead
}

func (p *encodedResponsesPassthrough) flushLocked(force bool) error {
	if p.projectionNeeded {
		return nil
	}
	limit := p.holdback
	if force {
		limit = 0
	}
	avail := p.pendingLenLocked()
	if avail <= limit {
		return nil
	}
	toWrite := avail - limit
	start := p.pendingHead
	end := start + toWrite
	if err := p.writeRawBytesLocked(p.pending[start:end]); err != nil {
		return err
	}
	p.pendingHead = end
	if p.pendingHead >= len(p.pending) {
		p.pending = p.pending[:0]
		p.pendingHead = 0
		return nil
	}
	compactAt := p.holdback
	if compactAt < 64*1024 {
		compactAt = 64 * 1024
	}
	if p.pendingHead >= compactAt && p.pendingHead*2 >= len(p.pending) {
		remaining := copy(p.pending, p.pending[p.pendingHead:])
		p.pending = p.pending[:remaining]
		p.pendingHead = 0
	}
	return nil
}

func (p *encodedResponsesPassthrough) writeRawBytesLocked(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if _, err := p.w.Write(b); err != nil {
		p.writeErr = fmt.Errorf("client disconnected during encoded stream write: %w", err)
		return p.writeErr
	}
	p.w.Flush()
	p.wroteRaw = true
	p.decoded = nil
	p.decodedOverflow = false
	return nil
}

func (p *encodedResponsesPassthrough) markProjectionNeeded() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.projectionNeeded = true
	p.pending = nil
	p.pendingHead = 0
	p.mu.Unlock()
}

func (p *encodedResponsesPassthrough) bufferDecoded(data []byte) error {
	if p == nil || len(data) == 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped || p.wroteRaw || p.failureWritten || p.aborted || p.decodedOverflow {
		return nil
	}
	if len(p.decoded)+len(data) > encodedDecodedBufferLimit {
		p.decoded = nil
		p.decodedOverflow = true
		return nil
	}
	p.decoded = append(p.decoded, data...)
	return nil
}

func (p *encodedResponsesPassthrough) abortConnection(c *gin.Context) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.aborted = true
	p.stopped = true
	p.pending = nil
	p.pendingHead = 0
	p.mu.Unlock()
	if c == nil || c.Writer == nil {
		return
	}
	defer func() { _ = recover() }()
	conn, _, err := http.NewResponseController(c.Writer).Hijack()
	if err == nil && conn != nil {
		_ = conn.Close()
	}
}

func compressEncodedResponsesFrame(encoding string, frame []byte) ([]byte, error) {
	var buf bytes.Buffer
	var w io.WriteCloser
	var err error
	switch encoding {
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "deflate":
		w, err = flate.NewWriter(&buf, flate.DefaultCompression)
	case "br":
		w = brotli.NewWriter(&buf)
	case "zstd":
		w, err = zstd.NewWriter(&buf)
	default:
		return nil, fmt.Errorf("unsupported response encoding %q", encoding)
	}
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(frame); err != nil {
		_ = w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodedResponsesFailureFrame(c *gin.Context, requestModel, code, message string) ([]byte, bool) {
	code = strings.TrimSpace(code)
	if code == "" {
		code = "upstream_error"
	}
	message = strings.TrimSpace(message)
	if message == "" {
		message = "upstream stream failed"
	}
	e := freezeClientEnvelope(c, inbound.InboundTypeOpenAIResponse, nil, nil)
	payload, err := json.Marshal(responsesFailedEvent{
		Type: "response.failed",
		Response: responsesFailedBody{
			ID:        e.ID,
			CreatedAt: e.Created,
			Object:    "response",
			Model:     strings.TrimSpace(requestModel),
			Status:    "failed",
			Output:    []any{},
			Error: responsesFailedError{
				Code:    code,
				Message: message,
			},
		},
	})
	if err != nil {
		_ = c.Error(err)
		return nil, false
	}
	return []byte(fmt.Sprintf("event: response.failed\ndata: %s\n\ndata: [DONE]\n\n", payload)), true
}

func (p *encodedResponsesPassthrough) writeResponsesFailure(c *gin.Context, requestModel, code, message string) bool {
	if p == nil {
		return false
	}
	frame, ok := encodedResponsesFailureFrame(c, requestModel, code, message)
	if !ok {
		return false
	}
	p.mu.Lock()
	if p.failureWritten {
		p.mu.Unlock()
		return true
	}
	if p.aborted || p.midStreamError {
		p.mu.Unlock()
		return true
	}
	if p.writeErr != nil {
		p.mu.Unlock()
		return false
	}
	if p.projectionNeeded && p.wroteRaw {
		p.mu.Unlock()
		p.abortConnection(c)
		return true
	}
	if p.wroteRaw {
		if p.encoding != "gzip" && p.encoding != "zstd" {
			p.mu.Unlock()
			// br/deflate cannot safely append another frame after raw bytes. Drop
			// the unflushed tail and abort so the client sees an incomplete stream.
			p.abortConnection(c)
			return true
		}
		if err := p.flushLocked(true); err != nil {
			p.mu.Unlock()
			return false
		}
	}
	p.stopped = true
	p.pending = nil
	p.pendingHead = 0
	if !p.wroteRaw {
		p.enabled = false
	}
	encoded, err := compressEncodedResponsesFrame(p.encoding, frame)
	if err != nil {
		p.mu.Unlock()
		return false
	}
	p.failureWritten = true
	if _, err := p.w.Write(encoded); err != nil {
		p.writeErr = err
		p.mu.Unlock()
		return false
	}
	p.w.Flush()
	p.wroteRaw = true
	p.mu.Unlock()
	return true
}

func (p *encodedResponsesPassthrough) failBeforeRaw(c *gin.Context, requestModel string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	wroteRaw := p.wroteRaw
	if wroteRaw {
		p.midStreamError = true
		p.mu.Unlock()
		p.abortConnection(c)
		return
	}
	p.mu.Unlock()
	p.writeResponsesFailure(c, requestModel, "upstream_error", "upstream stream failed")
}

func (p *encodedResponsesPassthrough) flushArmedBeforeFinish() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.aborted || p.failureWritten || p.stopped || p.writeErr != nil {
		return
	}
	if !p.armed && !p.enabled {
		return
	}
	p.armed = false
	p.enabled = true
	_ = p.flushLocked(true)
}

func (ra *relayAttempt) finishEncodedResponsesStream(p *encodedResponsesPassthrough) {
	if p == nil {
		return
	}
	p.mu.Lock()
	projectionNeeded, wroteRaw := p.projectionNeeded, p.wroteRaw
	if projectionNeeded && wroteRaw {
		p.mu.Unlock()
		p.abortConnection(ra.c)
		return
	}
	if projectionNeeded {
		decoded := append([]byte(nil), p.decoded...)
		usable := !p.decodedOverflow && len(decoded) > 0
		p.aborted, p.stopped = true, true
		p.pending, p.pendingHead = nil, 0
		p.mu.Unlock()
		if usable && ra != nil && ra.c != nil && ra.c.Writer != nil {
			ra.c.Writer.Header().Del("Content-Encoding")
			_, _ = ra.c.Writer.Write(decoded)
			ra.c.Writer.Flush()
			ra.clearEncodedResponsesPassthrough()
			return
		}
		p.abortConnection(ra.c)
		return
	}
	p.mu.Unlock()
	p.flushArmedBeforeFinish()
	p.stopRaw()
	if p.wroteAnyRaw() {
		return
	}
	if ra != nil && ra.c != nil && ra.c.Writer != nil {
		ra.c.Writer.Header().Del("Content-Encoding")
	}
	ra.clearEncodedResponsesPassthrough()
}
