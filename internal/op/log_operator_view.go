package op

import (
	"slices"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
)

func projectOperatorLogText(s string) string { return snapshot.OperatorLogText(s) }

// ProjectOperatorLogContent only normalizes diagnostic headers on an authorized
// copy. Never search stored messages, tool arguments, replies or error documents
// for substrings from the current channel configuration.
func ProjectOperatorLogContent(row *model.RelayLog) {
	if row.DebugInfo == nil {
		return
	}
	info := *row.DebugInfo
	info.InboundHeaders = model.DedupeRelayLogDebugHeaders(info.InboundHeaders)
	info.Calls = slices.Clone(info.Calls)
	for i := range info.Calls {
		call := &info.Calls[i]
		call.RequestHeaders = projectOperatorHeaders(call.RequestHeaders)
		call.ResponseHeaders = projectOperatorHeaders(call.ResponseHeaders)
	}
	row.DebugInfo = &info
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
		}
	}
	return model.DedupeRelayLogDebugHeaders(headers)
}
