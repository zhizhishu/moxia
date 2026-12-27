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
func (c *debugCall) endFailureOnly(req *http.Request, resp *http.Response) {
	if resp == nil || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		if !c.d.failuresOnly {
			c.d.mu.Lock()
			c.d.dropped++
			c.d.mu.Unlock()
		}
		return
	}
	c.d.mu.Lock()
	if len(c.d.calls) >= maxHTTPFailureCalls {
		c.d.dropped++
		c.d.mu.Unlock()
		return
	}
	c.rec.Status = resp.StatusCode
	c.rec.ChannelName = "" // IDs suffice; avoid copying unbounded operator-supplied names
	c.rec.HeaderMs = time.Since(c.sentAt).Milliseconds()
	c.rec.ErrorBodyState = "not_read"
	c.d.calls = append(c.d.calls, c)
	c.d.mu.Unlock()
	c.failureHeaders = resp.Header
	values := append([]string(nil), c.headerSecrets...)
	if req != nil {
		values = scopedHeaderCredentials(req.Header, values)
	}
	values = scopedHeaderCredentials(resp.Header, values)
	c.secrets = append(append([]string(nil), c.secrets...), values...)
}

// Work on the bytes the relay already needed. Never drain the body again, wait
// for DB I/O, or rewrite the slice handed to routing/classification/downstream.
func (c *debugCall) captureFailureBody(b []byte, readErr ...error) {
	if c == nil || c.d.scoped || (c.minimal && c.rec.Status == 0) {
		return
	}
	state := "complete"
	enc := strings.ToLower(strings.TrimSpace(c.failureHeaders.Get("Content-Encoding")))
	switch {
	case len(readErr) != 0 && readErr[0] != nil && len(b) >= upstreamErrorBodyLimit:
		state = "incomplete"
	case len(readErr) != 0 && readErr[0] != nil:
		state = "read_error"
	case enc != "" && enc != "identity" && enc != "gzip" && enc != "deflate" && enc != "br" && enc != "zstd":
		state = "unsupported_encoding"
	case len(b) > maxFailureDocumentBytes:
		state = "size_limit"
	case !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0:
		state = "non_text"
	}
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.failureHeaders = nil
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
		if utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 {
			text = string(b)
			c.d.bodyBytes += len(b)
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
