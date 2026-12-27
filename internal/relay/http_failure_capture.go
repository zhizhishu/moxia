package relay

import (
	"bytes"
	"encoding/json"
	"net/http"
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
	state, text := "complete", ""
	enc := strings.TrimSpace(c.failureHeaders.Get("Content-Encoding"))
	switch {
	case len(readErr) != 0 && readErr[0] != nil:
		state = "read_error"
	case enc != "" && !strings.EqualFold(enc, "identity"):
		state = "unsupported_encoding"
	case len(b) > upstreamErrorBodyLimit || (len(b) == upstreamErrorBodyLimit && c.failureHeaders.Get("Content-Length") != strconv.Itoa(len(b))):
		// Some adapters already read a larger body. Bound the stored prefix before
		// converting to a string; never read another byte just to detect EOF.
		state = "size_limit"
		prefix := b[:upstreamErrorBodyLimit]
		for n := 0; n < utf8.UTFMax-1 && len(prefix) > 0; n++ {
			_, size := utf8.DecodeLastRune(prefix)
			if size != 1 || prefix[len(prefix)-1] < utf8.RuneSelf {
				break
			}
			prefix = prefix[:len(prefix)-1]
		}
		if utf8.Valid(prefix) && bytes.IndexByte(prefix, 0) < 0 {
			text = string(prefix)
		}
	case !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0:
		state = "non_text"
	default:
		// Admin-only relay_logs.debug_info keeps the raw upstream error body
		// verbatim (owner rule: no masking on the administrator's behalf).
		text = string(b)
	}
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.failureHeaders = nil
	if text != "" {
		wire, _ := json.Marshal(text)
		if c.d.bodyBytes+len(wire) > dbmodel.RelayLogDebugMaxTotalBytes-12*1024 {
			text, state = "", "row_limit"
		} else {
			c.d.bodyBytes += len(wire)
		}
	}
	c.rec.ErrorBody, c.rec.ErrorBodyState = text, state
}

// capDebugInfo 把整份详情压到 RelayLogDebugMaxTotalBytes 以内：先砍响应头，
// 再砍错误原文，再砍入站头，最后只留最近的几次调用。每砍一步都标 Truncated。
func capDebugInfo(info *dbmodel.RelayLogDebugInfo) {
	size := func() int {
		b, err := json.Marshal(info)
		if err != nil {
			return 0
		}
		return len(b)
	}
	if size() <= dbmodel.RelayLogDebugMaxTotalBytes {
		return
	}
	info.Truncated = true
	for i := range info.Calls {
		info.Calls[i].ResponseHeaders = nil
	}
	if size() <= dbmodel.RelayLogDebugMaxTotalBytes {
		return
	}
	for i := range info.Calls {
		if len(info.Calls[i].ErrorBody) > 1024 {
			info.Calls[i].ErrorBody = ""
			info.Calls[i].ErrorBodyState = "row_limit"
		}
	}
	if size() <= dbmodel.RelayLogDebugMaxTotalBytes {
		return
	}
	info.InboundHeaders = nil
	for size() > dbmodel.RelayLogDebugMaxTotalBytes && len(info.Calls) > 1 {
		info.Calls = info.Calls[1:]
		info.DroppedCalls++
	}
	if size() > dbmodel.RelayLogDebugMaxTotalBytes && len(info.Calls) == 1 {
		info.Calls[0].RequestHeaders = nil
		if info.Calls[0].ErrorBody != "" {
			info.Calls[0].ErrorBody = ""
			info.Calls[0].ErrorBodyState = "row_limit"
		}
	}
	for i := range info.Routes {
		if size() <= dbmodel.RelayLogDebugMaxTotalBytes {
			break
		}
		info.Routes[i].Trace = truncateUTF8(info.Routes[i].Trace, 512)
	}
}
