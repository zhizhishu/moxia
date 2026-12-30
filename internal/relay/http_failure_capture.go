package relay

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

const maxHTTPFailureCalls = 64

func debugGroupModeName(mode dbmodel.GroupMode) string {
	switch mode {
	case dbmodel.GroupModeFillFirst:
		return "fill_first"
	case dbmodel.GroupModeSpread:
		return "spread"
	case dbmodel.GroupModeSpreadTiered:
		return "spread_tiered"
	default:
		return "mode_" + strconv.Itoa(int(mode))
	}
}

// An ordinary successful send does not retain headers, timing or a debug row.
// A rich debug request past its normal call budget can still record failed statuses.
func (c *debugCall) endFailureOnly(resp *http.Response) {
	if resp == nil || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		if !c.d.failuresOnly {
			c.d.mu.Lock()
			c.d.dropped++
			c.d.mu.Unlock()
		}
		return
	}
	c.d.mu.Lock()
	c.rec.ChannelName = "" // IDs suffice; avoid copying unbounded operator-supplied names
	c.rec.HeaderMs = time.Since(c.sentAt).Milliseconds()
	c.recordResponseLocked(resp)
	c.d.mu.Unlock()
}

// All modes share the same failure slots, independent of protocol metadata.
// Record the encoding before any decoder touches the headers. A body not read
// by the relay is different from a complete response containing zero bytes.
func (c *debugCall) recordResponseLocked(resp *http.Response) {
	if resp == nil {
		return
	}
	c.rec.Status = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return
	}
	if c.d.failureCalls >= maxHTTPFailureCalls {
		c.d.dropped++
		if !c.minimal {
			// A racing rich call can finish after the minimal calls filled the row.
			c.d.calls = slices.DeleteFunc(c.d.calls, func(other *debugCall) bool { return other == c })
		}
		return
	}
	c.d.failureCalls++
	c.rec.ErrorBodyState = "not_read"
	c.failureEncoding = resp.Header.Get("Content-Encoding")
	if c.minimal {
		c.d.calls = append(c.d.calls, c)
	}
}

// Work on the bytes the relay already needed. Never drain the body again, wait
// for DB I/O, or rewrite the slice handed to routing/classification/downstream.
func (c *debugCall) captureFailureBody(b []byte, readErr ...error) {
	// A direct error document may have no HTTP snapshot. For observed sends
	// only an admitted, unread failure can consume the shared byte budget.
	if c == nil || ((c.minimal || c.rec.Status != 0) && c.rec.ErrorBodyState != "not_read") {
		return
	}
	state := "complete"
	enc := strings.ToLower(strings.TrimSpace(c.failureEncoding))
	switch {
	case len(readErr) != 0 && readErr[0] != nil && len(b) >= upstreamErrorBodyLimit:
		state = "incomplete"
	case len(readErr) != 0 && readErr[0] != nil:
		state = "read_error"
	case enc != "" && enc != "identity" && enc != "gzip" && enc != "deflate" && enc != "br" && enc != "zstd":
		state = "unsupported_encoding"
	case len(b) > maxFailureDocumentBytes:
		state = "size_limit"
	}
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	var text string
	if state == "complete" || state == "size_limit" || state == "incomplete" {
		remaining := maxFailureDocumentBytes - c.d.bodyBytes
		if len(b) > remaining {
			if state == "complete" {
				state = "row_limit"
			}
			for remaining > 0 && !utf8.RuneStart(b[remaining]) {
				remaining--
			}
			b = b[:remaining]
		}
		// A failed tail read can also stop mid-rune, without a look-ahead
		// byte. Keep the valid prefix, but never repair malformed text.
		if state == "incomplete" && len(b) > 0 {
			start := len(b) - 1
			for start > 0 && len(b)-start < utf8.UTFMax && !utf8.RuneStart(b[start]) {
				start--
			}
			if !utf8.FullRune(b[start:]) {
				b = b[:start]
			}
		}
		// Validate the retained prefix, never the discarded probe byte.
		if utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 {
			text = string(b)
			c.d.bodyBytes += len(b)
		} else if state == "complete" {
			state = "non_text"
		}
	}
	c.rec.ErrorBody, c.rec.ErrorBodyState = text, state
}

// Budget headers and route metadata independently from the error documents.
// The latter are already charged on admission. Don't marshal their text again
// on the request path or drop a complete document to make space for headers.
func capDebugInfo(info *dbmodel.RelayLogDebugInfo) {
	metadata := *info
	metadata.Calls = slices.Clone(info.Calls)
	for i := range metadata.Calls {
		metadata.Calls[i].ErrorBody = ""
	}
	fits := func() bool {
		b, err := json.Marshal(metadata)
		return err == nil && len(b) <= dbmodel.RelayLogDebugMaxTotalBytes
	}
	if fits() {
		return
	}
	metadata.Truncated = true
	for i := range metadata.Calls {
		metadata.Calls[i].ResponseHeaders = nil
	}
	if !fits() {
		metadata.InboundHeaders = nil
		for i := range metadata.Calls {
			metadata.Calls[i].RequestHeaders = nil
		}
	}
	if !fits() {
		for i := range metadata.Routes {
			metadata.Routes[i].Trace = truncateUTF8(metadata.Routes[i].Trace, 512)
		}
	}
	if !fits() {
		for i := range metadata.Calls {
			metadata.Calls[i].Notes = nil
			metadata.Calls[i].URL = ""
			metadata.Calls[i].Error = ""
		}
	}
	for i := range metadata.Calls {
		metadata.Calls[i].ErrorBody = info.Calls[i].ErrorBody
	}
	*info = metadata
}
