package relay

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// encodedResponsesPassthrough forwards a compressed Codex Responses SSE body to
// the client byte-for-byte while a decoded copy feeds the existing relay parser
// for usage/terminal/error accounting. It is only attached to the native
// Responses->Responses passthrough path.
const encodedResponsesStreamKey = "moxia_encoded_responses_stream"

var errEncodedResponsesStopped = errors.New("encoded responses stream stopped")

type encodedResponsesPassthrough struct {
	mu             sync.Mutex
	w              gin.ResponseWriter
	encoding       string
	headerValue    string
	enabled        bool
	armed          bool
	stopped        bool
	failureWritten bool
	wroteRaw       bool
	writeErr       error
	buffered       bytes.Buffer
}

type encodedPassthroughRawReader struct {
	raw io.Reader
	p   *encodedResponsesPassthrough
}

func (r *encodedPassthroughRawReader) Read(b []byte) (int, error) {
	n, err := r.raw.Read(b)
	if n > 0 {
		if werr := r.p.writeRaw(b[:n]); werr != nil {
			return n, werr
		}
	}
	return n, err
}

type encodedPassthroughBody struct {
	dec  io.ReadCloser
	raw  io.Closer
	once sync.Once
}

func (b *encodedPassthroughBody) Read(p []byte) (int, error) { return b.dec.Read(p) }

func (b *encodedPassthroughBody) Close() error {
	var closeErr error
	b.once.Do(func() {
		if b.dec != nil {
			closeErr = b.dec.Close()
		}
		if b.raw != nil {
			if err := b.raw.Close(); closeErr == nil {
				closeErr = err
			}
		}
	})
	return closeErr
}

func encodedResponsesEncodingSupported(encoding string) bool {
	switch encoding {
	case "gzip", "deflate", "br", "zstd":
		return true
	default:
		return false
	}
}

func newEncodedResponseDecoder(raw io.Reader, encoding string) (io.ReadCloser, error) {
	switch encoding {
	case "gzip":
		gr, err := gzip.NewReader(raw)
		if err != nil {
			return nil, err
		}
		return gr, nil
	case "deflate":
		return flate.NewReader(raw), nil
	case "br":
		return io.NopCloser(brotli.NewReader(raw)), nil
	case "zstd":
		zr, err := zstd.NewReader(raw)
		if err != nil {
			return nil, err
		}
		return zr.IOReadCloser(), nil
	default:
		return nil, fmt.Errorf("unsupported response encoding %q", encoding)
	}
}

func (ra *relayAttempt) newEncodedResponsesPassthrough(response *http.Response, outAdapter model.Outbound) (*encodedResponsesPassthrough, error) {
	if ra == nil || response == nil || response.Body == nil || ra.c == nil || ra.c.Writer == nil {
		return nil, nil
	}
	if !ra.nativeResponsesStreamPassthroughEligible(outAdapter) {
		return nil, nil
	}
	if ra.precontentHeartbeatCommitted.Load() || ra.c.Writer.Written() {
		return nil, nil
	}
	headerValue := response.Header.Get("Content-Encoding")
	encoding := strings.ToLower(strings.TrimSpace(headerValue))
	if !encodedResponsesEncodingSupported(encoding) {
		return nil, nil
	}
	p := &encodedResponsesPassthrough{
		w:           ra.c.Writer,
		encoding:    encoding,
		headerValue: headerValue,
	}
	raw := response.Body
	dec, err := newEncodedResponseDecoder(&encodedPassthroughRawReader{raw: raw, p: p}, encoding)
	if err != nil {
		return nil, err
	}
	response.Body = &encodedPassthroughBody{dec: dec, raw: raw}
	return p, nil
}

func (p *encodedResponsesPassthrough) writeRaw(b []byte) error {
	if p == nil || len(b) == 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return errEncodedResponsesStopped
	}
	if p.writeErr != nil {
		return p.writeErr
	}
	if !p.enabled {
		_, _ = p.buffered.Write(b)
		return nil
	}
	return p.writeLocked(b)
}

func (p *encodedResponsesPassthrough) writeLocked(b []byte) error {
	if _, err := p.w.Write(b); err != nil {
		p.writeErr = fmt.Errorf("client disconnected during encoded stream write: %w", err)
		return p.writeErr
	}
	p.w.Flush()
	p.wroteRaw = true
	return nil
}

func (p *encodedResponsesPassthrough) armFlush() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.armed = true
	p.mu.Unlock()
}

func (p *encodedResponsesPassthrough) flushArmed() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.armed {
		return nil
	}
	p.armed = false
	if p.stopped {
		return errEncodedResponsesStopped
	}
	if p.writeErr != nil {
		return p.writeErr
	}
	if p.buffered.Len() > 0 {
		if err := p.writeLocked(p.buffered.Bytes()); err != nil {
			return err
		}
		p.buffered.Reset()
	}
	p.enabled = true
	return nil
}

func (p *encodedResponsesPassthrough) flushBuffered() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return errEncodedResponsesStopped
	}
	if p.writeErr != nil {
		return p.writeErr
	}
	if p.buffered.Len() > 0 {
		if err := p.writeLocked(p.buffered.Bytes()); err != nil {
			return err
		}
		p.buffered.Reset()
	}
	p.enabled = true
	return nil
}

func (p *encodedResponsesPassthrough) stopRaw() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.stopped = true
	p.buffered.Reset()
	p.mu.Unlock()
}

func (p *encodedResponsesPassthrough) wroteAnyRaw() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wroteRaw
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
	defer p.mu.Unlock()
	if p.failureWritten {
		return true
	}
	if p.writeErr != nil {
		return false
	}
	p.stopped = true
	if p.wroteRaw && p.encoding != "gzip" && p.encoding != "zstd" {
		// deflate/brotli cannot be safely appended as a second member after raw
		// upstream bytes; avoid corrupting the stream with plaintext or garbage.
		return false
	}
	if !p.wroteRaw {
		p.buffered.Reset()
		p.enabled = false
	}
	encoded, err := compressEncodedResponsesFrame(p.encoding, frame)
	if err != nil {
		return false
	}
	p.failureWritten = true
	if _, err := p.w.Write(encoded); err != nil {
		p.writeErr = err
		return false
	}
	p.w.Flush()
	p.wroteRaw = true
	return true
}

func (ra *relayAttempt) setEncodedResponsesPassthrough(p *encodedResponsesPassthrough) {
	if ra != nil && ra.c != nil {
		ra.c.Set(encodedResponsesStreamKey, p)
	}
}

func (ra *relayAttempt) clearEncodedResponsesPassthrough() {
	if ra != nil && ra.c != nil {
		ra.c.Set(encodedResponsesStreamKey, nil)
	}
}

func encodedResponsesPassthroughFromGin(c *gin.Context) *encodedResponsesPassthrough {
	if c == nil {
		return nil
	}
	v, ok := c.Get(encodedResponsesStreamKey)
	if !ok || v == nil {
		return nil
	}
	p, _ := v.(*encodedResponsesPassthrough)
	return p
}

func (ra *relayAttempt) attachEncodedResponsesStream(response *http.Response, outAdapter model.Outbound) (*encodedResponsesPassthrough, error) {
	p, err := ra.newEncodedResponsesPassthrough(response, outAdapter)
	if err != nil || p == nil {
		return p, err
	}
	ra.c.Header("Content-Encoding", p.headerValue)
	ra.setEncodedResponsesPassthrough(p)
	return p, nil
}

func commitStreamPrelude(encoded *encodedResponsesPassthrough, prelude *streamPreludeBuffer) ([]byte, error) {
	pending := prelude.commit()
	if encoded != nil {
		encoded.armFlush()
		return nil, nil
	}
	return pending, nil
}

func flushEncodedArmed(encoded *encodedResponsesPassthrough) error {
	if encoded == nil {
		return nil
	}
	return encoded.flushArmed()
}

func (p *encodedResponsesPassthrough) failBeforeRaw(c *gin.Context, requestModel string) {
	if p == nil || p.wroteAnyRaw() {
		return
	}
	p.writeResponsesFailure(c, requestModel, "upstream_error", "upstream stream failed")
}

func (p *encodedResponsesPassthrough) flushArmedBeforeFinish() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.armed || p.failureWritten || p.stopped || p.writeErr != nil {
		return
	}
	p.armed = false
	if p.buffered.Len() > 0 {
		_ = p.writeLocked(p.buffered.Bytes())
		p.buffered.Reset()
	}
	p.enabled = true
}

func (ra *relayAttempt) finishEncodedResponsesStream(p *encodedResponsesPassthrough) {
	if p == nil {
		return
	}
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
