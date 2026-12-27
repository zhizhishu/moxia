package relay

import (
	"net/http"
	"regexp"
	"strings"

	outbound "github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Only a leading billing system block can declare the client version.
var claudeBodyCCVersion = regexp.MustCompile(`^x-anthropic-billing-header:\s*cc_version=([0-9]+\.[0-9]+\.[0-9]+)(?:\.[a-zA-Z0-9]+)?;`)

// A genuine Claude Code CLI user-agent: claude-cli/<major.minor.patch> ...
var claudeCLIUserAgentVersion = regexp.MustCompile(`(?i)^claude-cli/([0-9]+\.[0-9]+\.[0-9]+)`)

// Any claude-cli/<version> token in the outbound User-Agent.
var claudeOutboundUAVersion = regexp.MustCompile(`(?i)(claude-cli/)[0-9]+\.[0-9]+\.[0-9]+`)

// alignShapedClaudeUserAgent keeps the shaped (cloak auto/always) Claude outbound
// User-Agent consistent with the version the request itself carries. When the
// client billing block names a cc_version (for example a genuine CLI's
// 2.1.311.00c), or otherwise when the inbound client sent a genuine
// claude-cli/<ver> User-Agent, the outbound claude-cli version is rewritten to
// that version instead of contradicting it with the configured/default
// claude-cli/2.1.358. With no client version at all, the configured setting (or
// the built-in default) stays, which is the same version the synthesized billing
// cc_version uses. The native cloak=never passthrough (nativeMessages.Active)
// and an operator-pinned custom User-Agent are left untouched.
func (ra *relayAttempt) alignShapedClaudeUserAgent(req *http.Request, nativeActive bool) {
	if req == nil || nativeActive || ra == nil || ra.channel == nil || ra.channel.Type != outbound.OutboundTypeAnthropic {
		return
	}
	if !shouldApplyChannelCloak(ra.channel.Cloak) || hasOperatorCustomUserAgent(ra.channel) {
		return
	}
	ua := req.Header.Get("User-Agent")
	if !claudeOutboundUAVersion.MatchString(ua) {
		return
	}
	// Prefer a cc_version the client itself sent. A cc_version synthesized later
	// into the outbound body must not override an explicit inbound claude-cli UA.
	version := ""
	if ra.internalRequest != nil && len(ra.internalRequest.Messages) > 0 {
		first := ra.internalRequest.Messages[0]
		if first.Role == "system" && first.Content.Content != nil {
			if m := claudeBodyCCVersion.FindStringSubmatch(strings.TrimSpace(*first.Content.Content)); m != nil {
				version = m[1]
			}
		}
	}
	if version == "" && ra.c != nil && ra.c.Request != nil {
		if m := claudeCLIUserAgentVersion.FindStringSubmatch(strings.TrimSpace(ra.c.Request.UserAgent())); m != nil {
			version = m[1]
		}
	}
	if version == "" {
		return
	}
	req.Header.Set("User-Agent", claudeOutboundUAVersion.ReplaceAllString(ua, "${1}"+version))
}
