package relay

import (
	"net/http"
	"strings"
)

// shouldForwardClientHeaderForCaller is shouldForwardClientHeader with one scoped
// exception: a CLI-shaped caller's own SDK timeout declarations are forwarded verbatim,
// because that is the one wire shape Octopus imitates (2026-10 probes: the caller sent
// `x-stainless-timeout: 111`, the direct leg reached the upstream as 111, the leg through
// Octopus arrived as 600 — the value was dropped and refilled from the fingerprint).
// Telling an upstream "this caller will wait 600s" when the caller said 111 is both a shape
// deviation and a plausible invitation to think longer and dribble slower.
//
// Everyone else is unchanged: a plain/non-CLI caller still has these headers stripped, so
// nothing about non-CLI traffic gains a caller-declared timeout upstream.
func shouldForwardClientHeaderForCaller(key string, cliShapedCaller bool) bool {
	if cliShapedCaller {
		if lower := strings.ToLower(strings.TrimSpace(key)); clientTimeoutHeaders[lower] {
			return true
		}
	}
	return shouldForwardClientHeader(key)
}

// clientIsCLIShaped reports whether the downstream caller presents itself as the Claude
// Code CLI. Two signals, both already used elsewhere for CLI-shape decisions: the
// claude-code Anthropic-Beta flag, and the claude-cli/<version> User-Agent that the
// captured clients send (the 2026-10 probes sent exactly that UA plus x-api-key).
func clientIsCLIShaped(req *http.Request) bool {
	if req == nil {
		return false
	}
	if strings.HasPrefix(strings.TrimSpace(req.Header.Get("User-Agent")), "claude-cli/") {
		return true
	}
	return strings.Contains(req.Header.Get("Anthropic-Beta"), "claude-code")
}
