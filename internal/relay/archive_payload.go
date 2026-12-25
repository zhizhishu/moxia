package relay

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/logimage"
)

const (
	archiveMaxDataURLHeaderBytes = 512
	archiveMaxRawPayloadBytes    = (logimage.MaxImageBytes*4)/3 + 4096
)

func archiveCleanBase64Payload(payload string, maxPayload int) (string, bool, bool) {
	if strings.ContainsAny(payload, "\r\n\t ") {
		n := 0
		for i := 0; i < len(payload); i++ {
			switch payload[i] {
			case '\r', '\n', '\t', ' ':
			default:
				n++
			}
		}
		if n > maxPayload {
			return "", false, true
		}
		if n == 0 {
			return "", false, false
		}
		var b strings.Builder
		b.Grow(n)
		for i := 0; i < len(payload); i++ {
			switch payload[i] {
			case '\r', '\n', '\t', ' ':
			default:
				b.WriteByte(payload[i])
			}
		}
		return b.String(), true, false
	}
	if len(payload) > maxPayload {
		return "", false, true
	}
	if payload == "" {
		return "", false, false
	}
	return payload, true, false
}

// archiveInlineBase64Payload 是 inlineBase64Payload 的有界版本：在复制/清洗大段
// data URL 前先按长度预算拒绝，避免前台为超限载荷分配整串副本。
func archiveInlineBase64Payload(raw string, maxPayload int) (string, bool, bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false, false
	}
	var s string
	if strings.IndexByte(raw, '\\') >= 0 {
		if len(raw) > maxPayload*6+2048 {
			return "", false, true
		}
		decoded, ok := unquoteSimple(raw)
		if !ok {
			return "", false, false
		}
		s = decoded
	} else {
		s = raw[1 : len(raw)-1]
	}
	if strings.HasPrefix(s, "data:") {
		comma := strings.IndexByte(s, ',')
		if comma < 0 {
			if len(s) > maxPayload+archiveMaxDataURLHeaderBytes+2 {
				return "", false, true
			}
			return "", false, false
		}
		if comma > archiveMaxDataURLHeaderBytes {
			return "", false, true
		}
		isB64 := false
		for _, part := range strings.Split(s[len("data:"):comma], ";") {
			if strings.TrimSpace(part) == "base64" {
				isB64 = true
				break
			}
		}
		if !isB64 {
			return "", false, false
		}
		s = s[comma+1:]
	}
	return archiveCleanBase64Payload(s, maxPayload)
}

func archiveParseDataURLString(u string, maxPayload int) (payload, mime string, ok, tooLarge bool) {
	if !strings.HasPrefix(u, "data:") {
		return "", "", false, false
	}
	comma := strings.IndexByte(u, ',')
	if comma < 0 {
		if len(u) > maxPayload+archiveMaxDataURLHeaderBytes+2 {
			return "", "", false, true
		}
		return "", "", false, false
	}
	if comma-len("data:") > archiveMaxDataURLHeaderBytes {
		return "", "", false, true
	}
	header := u[len("data:"):comma]
	isB64 := false
	for _, part := range strings.Split(header, ";") {
		if strings.TrimSpace(part) == "base64" {
			isB64 = true
			break
		}
	}
	if !isB64 {
		return "", "", false, false
	}
	mimePart := header
	if semi := strings.IndexByte(header, ';'); semi >= 0 {
		mimePart = header[:semi]
	}
	mimePart = strings.TrimSpace(mimePart)
	cleaned, ok, tooLarge := archiveCleanBase64Payload(u[comma+1:], maxPayload)
	return cleaned, mimePart, ok, tooLarge
}
