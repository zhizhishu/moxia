package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/zhizhishu/moxia/internal/requestsource"
)

// errResponseTooLarge is the sentinel returned when a loopback handler writes a
// response body larger than the caller's capture budget. Callers should map it
// to an actionable tool error instead of exposing partial bytes.
var errResponseTooLarge = errors.New("loopback response exceeds the capture limit")

const (
	// defaultLoopbackCaptureBytes is only a safety net for a caller that passes a
	// non-positive maxBytes. Real callers should always pass an explicit budget.
	defaultLoopbackCaptureBytes = 8 << 20
	mcpUserAgentPrefix          = "moxia-mcp/1.0"
)

// loopbackHeaderWhitelist is the complete set of caller headers copied into an
// internal loopback request. The plan/group headers are forwarded verbatim so
// relay routing, API-key plan limits and model listings see exactly the same
// selection the MCP client made. X-Octopus-* legacy names are deliberately not
// in this list: they never route and must not be revived by the MCP surface.
var loopbackHeaderWhitelist = []string{
	"Authorization",
	"CF-Connecting-IP",
	"X-Forwarded-For",
	"X-Real-IP",
	"X-Access-Plan",
	"X-Session-ID",
	"X-Conversation-ID",
	"X-Moxia-Plan",
	"X-Moxia-Group",
}

// callLoopback performs one in-process request against the application's fixed
// HTTP handler. It never opens a network connection: the handler is invoked
// directly, the path must be a clean absolute local route, and the response is
// captured through a bounded writer so an oversized body is rejected while it
// is being produced instead of after an unbounded allocation.
//
// The returned status is the handler's status (200 when it wrote a body without
// calling WriteHeader). payload aliases the internal capture buffer and is nil
// on errResponseTooLarge. The request context is coupled to both ctx and the
// caller request context, preserving the SDK cancellation path and the HTTP
// caller lifetime.
func callLoopback(ctx context.Context, loopback http.Handler, caller *http.Request, method, path, contentType string, body io.Reader, maxBytes int) (status int, payload []byte, err error) {
	if loopback == nil {
		return 0, nil, errors.New("loopback handler is unavailable")
	}
	if err := validateLoopbackMethod(method); err != nil {
		return 0, nil, err
	}
	if err := validateLoopbackPath(path); err != nil {
		return 0, nil, err
	}
	if maxBytes <= 0 {
		maxBytes = defaultLoopbackCaptureBytes
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// SDK sessions outlive initialization, so each call is coupled to its own
	// HTTP request lifetime as well as to the SDK cancellation notification.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if caller != nil {
		stop := context.AfterFunc(caller.Context(), cancel)
		defer stop()
	}
	inner, err := http.NewRequestWithContext(requestsource.WithMCP(ctx), method, path, body)
	if err != nil {
		return 0, nil, fmt.Errorf("cannot create loopback request: %w", err)
	}
	inner.Header.Set("User-Agent", mcpUserAgent(""))
	if contentType != "" {
		inner.Header.Set("Content-Type", contentType)
	}
	if caller != nil {
		inner.RemoteAddr = caller.RemoteAddr
		for _, name := range loopbackHeaderWhitelist {
			for _, value := range caller.Header.Values(name) {
				inner.Header.Add(name, value)
			}
		}
		inner.Header.Set("User-Agent", mcpUserAgent(caller.UserAgent()))
	}
	capture := newBoundedResponseWriter(maxBytes)
	if slot := requestsource.MCPLogSlotFromContext(ctx); slot != nil {
		slot.MarkLoopback(path)
	}
	loopback.ServeHTTP(capture, inner)
	status = capture.statusCode()
	if capture.overflow {
		return status, nil, errResponseTooLarge
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		switch {
		case capture.status == 0:
			return 0, nil, ctxErr
		case capture.buffer.Len() == 0 && status < http.StatusMultipleChoices:
			return status, nil, ctxErr
		case capture.buffer.Len() == 0 && status >= http.StatusInternalServerError:
			return status, nil, ctxErr
		}
	}
	return status, capture.buffer.Bytes(), nil
}

func mcpUserAgent(callerUA string) string {
	callerUA = strings.TrimSpace(callerUA)
	if callerUA == "" {
		return mcpUserAgentPrefix
	}
	return mcpUserAgentPrefix + " " + callerUA
}

func validateLoopbackMethod(method string) error {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost:
		return nil
	default:
		return fmt.Errorf("unsupported loopback method %q", method)
	}
}

// validateLoopbackPath rejects absolute URLs, protocol-relative URLs, encoded
// hosts, traversal segments and control characters. Only a local route that the
// application's own router can serve is accepted.
func validateLoopbackPath(path string) error {
	if path == "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return errors.New("loopback path must be an absolute local route")
	}
	if strings.ContainsAny(path, "\\\r\n") || strings.Contains(path, "://") {
		return errors.New("loopback path must be an absolute local route")
	}
	parsed, err := url.Parse(path)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil || parsed.Opaque != "" {
		return errors.New("loopback path must be an absolute local route")
	}
	if parsed.Path == "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return errors.New("loopback path must be an absolute local route")
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if segment == ".." {
			return errors.New("loopback path must be an absolute local route")
		}
	}
	return nil
}

// boundedResponseWriter captures a loopback response up to limit bytes. A
// write that would cross the limit fails immediately and marks the capture as
// overflowed; later writes keep failing. This is deliberately not an unbounded
// recorder followed by a length check.
type boundedResponseWriter struct {
	header      http.Header
	buffer      bytes.Buffer
	limit       int
	status      int
	wroteHeader bool
	overflow    bool
}

func newBoundedResponseWriter(limit int) *boundedResponseWriter {
	if limit < 0 {
		limit = 0
	}
	return &boundedResponseWriter{header: make(http.Header), limit: limit}
}

func (w *boundedResponseWriter) Header() http.Header {
	return w.header
}

func (w *boundedResponseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = status
}

func (w *boundedResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.overflow {
		return 0, errResponseTooLarge
	}
	if len(p) > w.limit-w.buffer.Len() {
		w.overflow = true
		w.buffer.Reset()
		return 0, errResponseTooLarge
	}
	return w.buffer.Write(p)
}

func (w *boundedResponseWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// Flush satisfies http.Flusher, which gin's response writer feature-detects.
// The capture is in-memory; there is nothing to flush to a client.
func (w *boundedResponseWriter) Flush() {}
