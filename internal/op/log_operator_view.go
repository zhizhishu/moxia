package op

import (
	"slices"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
)

func projectOperatorLogText(s string) string { return snapshot.OperatorLogText(s) }

// ProjectOperatorLogContent operates on the authorized reader's copy only.
// The normal list/SSE and unprivileged summaries never receive these columns.
func ProjectOperatorLogContent(row *model.RelayLog) {
	for _, p := range relayBodyFields(row) {
		*p = projectOperatorLogText(*p)
	}
	row.Error = projectOperatorLogText(row.Error)
	for i, a := range row.Attempts {
		if v := projectOperatorLogText(a.Msg); v != a.Msg {
			row.Attempts = slices.Clone(row.Attempts)
			for j := i; j < len(row.Attempts); j++ {
				row.Attempts[j].Msg = projectOperatorLogText(row.Attempts[j].Msg)
			}
			break
		}
	}
	if row.DebugInfo != nil {
		info := *row.DebugInfo
		info.InboundHeaders = slices.Clone(info.InboundHeaders)
		for i := range info.InboundHeaders {
			info.InboundHeaders[i].Value = projectOperatorLogText(info.InboundHeaders[i].Value)
		}
		info.InboundHeaders = model.DedupeRelayLogDebugHeaders(info.InboundHeaders)
		info.Calls = slices.Clone(info.Calls)
		for i := range info.Calls {
			call := &info.Calls[i]
			call.URL = projectOperatorLogText(call.URL)
			call.Error = projectOperatorLogText(call.Error)
			call.ErrorBody = projectOperatorLogText(call.ErrorBody)
			call.RequestHeaders = projectOperatorHeaders(call.RequestHeaders)
			call.ResponseHeaders = projectOperatorHeaders(call.ResponseHeaders)
		}
		row.DebugInfo = &info
	}
}

// Outbound authentication headers remain fully hidden even on historical rows
// whose key has rotated out of the current channel snapshot.
func projectOperatorHeaders(headers []model.RelayLogDebugHeader) []model.RelayLogDebugHeader {
	headers = slices.Clone(headers)
	for i, h := range headers {
		name := strings.ToLower(strings.TrimSpace(h.Name))
		hidden := false
		switch name {
		case "authorization", "proxy-authorization", "cookie", "set-cookie", "api-key", "apikey", "key":
			hidden = true
		}
		for _, suffix := range []string{"-authorization", "-api-key", "-apikey", "-auth", "-token", "-secret", "-password", "-credential", "-credentials"} {
			hidden = hidden || strings.HasSuffix(name, suffix)
		}
		if hidden {
			headers[i].Value = model.RelayLogDebugHeaderHiddenTag
		} else {
			headers[i].Value = projectOperatorLogText(h.Value)
		}
	}
	return model.DedupeRelayLogDebugHeaders(headers)
}
