package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// mcpStatusClientClosedRequest mirrors the relay's 499 "client canceled"
	// status without importing relay internals into the MCP surface.
	mcpStatusClientClosedRequest = 499
	// maxToolMessageRunes bounds the human-readable part of a tool error. Tool
	// results are model input, not logs: a huge or multi-line upstream body must
	// never crowd out the caller's context.
	maxToolMessageRunes = 600
	// maxUpstreamCodeRunes bounds a structured upstream error code.
	maxUpstreamCodeRunes = 64
)

// toolError is the shared constructor for local (pre-relay) tool failures.
// Every tool error carries a stable machine-readable shape:
//
//	[status=<http-like status> code=<stable code>] <safe one-line message>
//
// The status is an HTTP-style status so a model/client can distinguish a
// caller mistake (400/413), an auth problem (401/403) and a transient gateway
// failure (502/503/504). The code is derived only from the status, never from
// upstream text, so it is stable across providers.
func toolError(status int, message string) *mcp.CallToolResult {
	status = normalizeToolStatus(status)
	code := errorCodeForStatus(status)
	message = sanitizeToolMessage(message)
	if message == "" {
		message = defaultErrorMessage(code)
	}
	return toolErrorText(fmt.Sprintf("[status=%d code=%s] %s", status, code, message))
}

// upstreamToolError shapes a non-2xx response captured from the internal
// loopback as a tool error. It preserves a useful structured upstream code
// (for example invalid_api_key) alongside the stable status-derived code, and
// carries only a sanitized, length-limited upstream message.
func upstreamToolError(status int, payload []byte) *mcp.CallToolResult {
	status = normalizeToolStatus(status)
	code := errorCodeForStatus(status)
	message, upstreamCode := upstreamErrorSummary(payload, status)
	if message == "" {
		message = defaultErrorMessage(code)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[status=%d code=%s", status, code)
	if upstreamCode != "" && upstreamCode != code {
		fmt.Fprintf(&b, " upstream_code=%s", upstreamCode)
	}
	b.WriteString("] ")
	b.WriteString(sanitizeToolMessage(message))
	return toolErrorText(b.String())
}

func toolErrorText(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}
}

// normalizeToolStatus keeps statuses usable as a tool-error discriminator. Any
// non-error (1xx/2xx/3xx) or out-of-range status means the loopback failed
// locally, so it is reported as 502 rather than leaking a misleading success
// code into an error result.
func normalizeToolStatus(status int) int {
	if status >= 400 && status <= 599 {
		return status
	}
	return http.StatusBadGateway
}

func errorCodeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusPaymentRequired:
		return "payment_required"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestTimeout:
		return "timeout"
	case http.StatusRequestEntityTooLarge:
		return "payload_too_large"
	case http.StatusUnsupportedMediaType:
		return "unsupported_media_type"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case mcpStatusClientClosedRequest:
		return "canceled"
	case http.StatusInternalServerError:
		return "internal_error"
	case http.StatusBadGateway:
		return "bad_gateway"
	case http.StatusServiceUnavailable:
		return "unavailable"
	case http.StatusGatewayTimeout:
		return "gateway_timeout"
	}
	if status >= 500 {
		return "upstream_error"
	}
	if status >= 400 {
		return "request_error"
	}
	return "bad_gateway"
}

func defaultErrorMessage(code string) string {
	switch code {
	case "invalid_request":
		return "invalid request"
	case "unauthorized":
		return "authentication failed"
	case "payment_required":
		return "payment required"
	case "forbidden":
		return "request forbidden"
	case "not_found":
		return "resource not found"
	case "method_not_allowed":
		return "method not allowed"
	case "conflict":
		return "request conflict"
	case "timeout":
		return "request timed out"
	case "payload_too_large":
		return "request payload is too large"
	case "unsupported_media_type":
		return "unsupported media type"
	case "rate_limited":
		return "rate limited"
	case "canceled":
		return "request canceled by client"
	case "internal_error":
		return "internal error"
	case "bad_gateway":
		return "upstream returned an invalid response"
	case "unavailable":
		return "service temporarily unavailable"
	case "gateway_timeout":
		return "upstream request timed out"
	case "upstream_error":
		return "upstream request failed"
	case "request_error":
		return "request was rejected"
	default:
		return "request failed"
	}
}

// sanitizeToolMessage turns arbitrary local/upstream text into a bounded,
// single-line message safe to place in a tool result: control characters are
// dropped, whitespace runs collapse to one space, and the rune count is capped.
func sanitizeToolMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return ""
	}
	var b strings.Builder
	written := 0
	lastSpace := false
	for _, r := range message {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if written > 0 && !lastSpace {
				b.WriteByte(' ')
				written++
				lastSpace = true
			}
			continue
		}
		if written >= maxToolMessageRunes {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		written++
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

// upstreamErrorSummary extracts a safe message and an optional structured
// upstream code from the common error envelopes the relay emits:
//
//	{"code":403,"message":"..."}
//	{"error":{"message":"...","type":"...","code":"..."}}
//	{"error":"..."}
//	{"detail":"..."}
//
// Plain-text bodies are preserved only when they are short, single-line and
// free of markup, path and stack-trace markers; otherwise the caller receives
// the generic default message instead of echoed internal text. The returned
// code is normalized and omits redundant numeric HTTP statuses.
func upstreamErrorSummary(payload []byte, status int) (message, code string) {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 {
		return "", ""
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(payload, &root); err != nil {
		return safePlaintextUpstreamSummary(payload), ""
	}
	if root == nil {
		return "", ""
	}
	message = safeUpstreamStructuredMessage(pickNonEmpty(jsonRawString(root["message"]), jsonRawString(root["detail"])))
	codeRaw := ""
	if rawError, ok := root["error"]; ok && len(rawError) > 0 {
		if asString := jsonRawString(rawError); asString != "" {
			if message == "" {
				message = safeUpstreamStructuredMessage(asString)
			}
		} else {
			var detail map[string]json.RawMessage
			if json.Unmarshal(rawError, &detail) == nil && detail != nil {
				if message == "" {
					message = safeUpstreamStructuredMessage(pickNonEmpty(jsonRawString(detail["message"]), jsonRawString(detail["detail"])))
				}
				codeRaw = pickNonEmpty(jsonRawScalar(detail["code"]), jsonRawScalar(detail["type"]))
			}
		}
	}
	if codeRaw == "" {
		codeRaw = pickNonEmpty(jsonRawScalar(root["code"]), jsonRawScalar(root["type"]))
	}
	return message, normalizeUpstreamCode(codeRaw, status)
}

const (
	maxPlaintextUpstreamSummaryBytes  = 1024
	maxStructuredUpstreamSummaryBytes = 4096
)

// safePlaintextUpstreamSummary accepts only an ordinary short, single-line
// plain-text error. HTML/XML markup, malformed JSON-like text, controls,
// stack traces and file paths fall through to the generic default message.
func safePlaintextUpstreamSummary(payload []byte) string {
	if len(payload) == 0 || len(payload) > maxPlaintextUpstreamSummaryBytes {
		return ""
	}
	text := strings.TrimSpace(string(payload))
	if text == "" {
		return ""
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return safeUpstreamStructuredMessage(text)
}

// safeUpstreamStructuredMessage keeps useful structured JSON messages while
// rejecting the same markup/path/stack markers. Ordinary whitespace remains
// allowed here and is collapsed later by sanitizeToolMessage.
func safeUpstreamStructuredMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" || len(message) > maxStructuredUpstreamSummaryBytes {
		return ""
	}
	if upstreamSummaryHasUnsafeMarkers(message) {
		return ""
	}
	return message
}

func upstreamSummaryHasUnsafeMarkers(message string) bool {
	if strings.ContainsAny(message, "<>") {
		return true
	}
	trimmed := strings.TrimSpace(message)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return true
	}
	lower := strings.ToLower(trimmed)
	if lower == "null" || lower == "true" || lower == "false" {
		return true
	}
	for _, marker := range []string{
		"panic:", "panicked at", "goroutine ", "runtime error", "nil pointer", "stack trace", "traceback", "runtime.",
		".go:", ".js:", ".ts:", ".py:", ".java:", ".rs:", ".c:", ".cc:", ".cpp:", ".rb:", ".php:", ".cs:",
		"exception in thread", "unhandled exception",
		"/app/", "/usr/", "/home/", "/var/", "/tmp/", "/opt/", "/srv/", "/root/", "/workspace/", "/build/", "/dist/",
		`c:\`, `d:\`,
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func jsonRawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func jsonRawScalar(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case float64:
		integer := int64(typed)
		if typed == float64(integer) {
			return strconv.FormatInt(integer, 10)
		}
	}
	return ""
}

func pickNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// normalizeUpstreamCode keeps only a small, display-safe identifier. Numeric
// values are accepted only as a distinct HTTP-like status (a code that merely
// repeats the response status adds no information).
func normalizeUpstreamCode(raw string, status int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if numeric, err := strconv.Atoi(raw); err == nil {
		if numeric == status || numeric < 100 || numeric > 599 {
			return ""
		}
		return strconv.Itoa(numeric)
	}
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			b.WriteRune(unicode.ToLower(r))
		}
		if b.Len() >= maxUpstreamCodeRunes {
			break
		}
	}
	code := strings.Trim(b.String(), "._-")
	if code == strconv.Itoa(status) {
		return ""
	}
	return code
}
