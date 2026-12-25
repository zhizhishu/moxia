package relay

import (
	"compress/flate"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// encodedResponsesPassthrough forwards a compressed Codex Responses SSE body to
// the client byte-for-byte while a decoded copy feeds the existing relay parser
// for usage/terminal/error accounting. It is only attached to the native
// Responses->Responses passthrough path.
const encodedResponsesStreamKey = "moxia_encoded_responses_stream"

var errEncodedResponsesStopped = errors.New("encoded responses stream stopped")

type encodedResponsesPassthrough struct {
	mu               sync.Mutex
	w                gin.ResponseWriter
	encoding         string
	headerValue      string
	holdback         int
	stream           bool
	enabled          bool
	armed            bool
	stopped          bool
	failureWritten   bool
	aborted          bool
	midStreamError   bool
	wroteRaw         bool
	writeErr         error
	pending          []byte
	pendingHead      int
	decoded          []byte
	decodedOverflow  bool
	projectionNeeded bool
}

type encodedPassthroughRawReader struct {
	src io.Reader
	p   *encodedResponsesPassthrough
	buf [4096]byte
	off int
	n   int
	err error
}

func (r *encodedPassthroughRawReader) fill() error {
	for r.off >= r.n {
		if r.err != nil {
			return r.err
		}
		n, err := r.src.Read(r.buf[:])
		r.off, r.n, r.err = 0, n, err
		if n > 0 {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *encodedPassthroughRawReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.fill(); err != nil {
		return 0, err
	}
	limit := len(p)
	if r.p != nil && r.p.stream && limit > encodedRawReadChunk {
		limit = encodedRawReadChunk
	}
	if avail := r.n - r.off; limit > avail {
		limit = avail
	}
	copy(p, r.buf[r.off:r.off+limit])
	r.off += limit
	if r.p != nil {
		if err := r.p.writeRaw(p[:limit]); err != nil {
			return 0, err
		}
	}
	return limit, nil
}

func (r *encodedPassthroughRawReader) ReadByte() (byte, error) {
	if err := r.fill(); err != nil {
		return 0, err
	}
	b := r.buf[r.off]
	r.off++
	if r.p != nil {
		if err := r.p.writeRawByte(b); err != nil {
			return 0, err
		}
	}
	return b, nil
}

type encodedPassthroughBody struct {
	dec  io.ReadCloser
	raw  io.Closer
	p    *encodedResponsesPassthrough
	once sync.Once
}

func (b *encodedPassthroughBody) Read(p []byte) (int, error) {
	if b.p != nil && b.p.stream && len(p) > encodedDecodedReadChunk {
		p = p[:encodedDecodedReadChunk]
	}
	return b.dec.Read(p)
}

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
		zr, err := zstd.NewReader(raw, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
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
	// Raw compressed bytes cannot carry a model rewrite; mapped requests stay on
	// the decoded/projected path so the public client model is still projected.
	if ra.modelMapped || (ra.requestModel != "" && ra.wireModel != "" && ra.requestModel != ra.wireModel) {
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
		holdback:    encodedResponsesHoldback(encoding),
	}
	raw := response.Body
	dec, err := newEncodedResponseDecoder(&encodedPassthroughRawReader{src: raw, p: p}, encoding)
	if err != nil {
		return nil, err
	}
	response.Body = &encodedPassthroughBody{dec: dec, raw: raw, p: p}
	return p, nil
}

func (p *encodedResponsesPassthrough) writeRaw(b []byte) error {
	if p == nil || len(b) == 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.appendRawLocked(b)
}

func (p *encodedResponsesPassthrough) writeRawByte(b byte) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.appendRawByteLocked(b)
}

func (p *encodedResponsesPassthrough) appendRawLocked(b []byte) error {
	if p.stopped {
		return errEncodedResponsesStopped
	}
	if p.writeErr != nil {
		return p.writeErr
	}
	if p.projectionNeeded {
		return nil
	}
	p.pending = append(p.pending, b...)
	if p.enabled {
		return p.flushLocked(false)
	}
	return nil
}

func (p *encodedResponsesPassthrough) appendRawByteLocked(b byte) error {
	if p.stopped {
		return errEncodedResponsesStopped
	}
	if p.writeErr != nil {
		return p.writeErr
	}
	if p.projectionNeeded {
		return nil
	}
	p.pending = append(p.pending, b)
	if p.enabled {
		return p.flushLocked(false)
	}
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
	p.enabled = true
	return p.flushLocked(false)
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
	p.enabled = true
	return p.flushLocked(true)
}

func (p *encodedResponsesPassthrough) stopRaw() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.stopped = true
	p.pending = nil
	p.pendingHead = 0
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
	p.mu.Lock()
	p.stream = true
	p.mu.Unlock()
	ra.c.Header("Content-Encoding", p.headerValue)
	ra.setEncodedResponsesPassthrough(p)
	return p, nil
}

func commitStreamPrelude(encoded *encodedResponsesPassthrough, prelude *streamPreludeBuffer) ([]byte, error) {
	pending := prelude.commit()
	if encoded != nil {
		if err := encoded.bufferDecoded(pending); err != nil {
			return nil, err
		}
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
