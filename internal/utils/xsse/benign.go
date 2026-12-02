// Package xsse contains shared SSE stream helpers.
package xsse

import (
	"errors"
	"io"
	"strings"
)

// IsBenignUpstreamStreamEnd preserves the upstream stream-end classification:
// EOF, unexpected EOF, and errors containing "unexpected end of input" or "eof"
// (case-insensitive) are treated as natural stream endings.
func IsBenignUpstreamStreamEnd(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	normalized := strings.ToLower(err.Error())
	return strings.Contains(normalized, "unexpected end of input") || strings.Contains(normalized, "eof")
}
