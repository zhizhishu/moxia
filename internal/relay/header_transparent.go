package relay

import (
	"net/http"
	"strings"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// isTransparentForwardMode reports whether the operator explicitly opted into
// transparent request-header forwarding for a Responses/Codex channel. The mode
// is intentionally header-only: body shaping and the channel TLS face keep their
// existing decision points.
func isTransparentForwardMode(cloak dbmodel.ChannelCloak) bool {
	switch strings.ToLower(strings.TrimSpace(cloak.Mode)) {
	case "transparent", "passthrough", "pass-through", "pass_through", "native", "preserve", "client":
		return true
	default:
		return false
	}
}

func responsesCodexHeaderChannel(channel *dbmodel.Channel) bool {
	return channel != nil && codexIdentityActive(channel)
}

func transparentResponsesHeaderMode(channel *dbmodel.Channel) bool {
	return responsesCodexHeaderChannel(channel) && isTransparentForwardMode(channel.Cloak)
}

func codexPairedToken(ua, originator string) (string, bool) {
	ua = strings.TrimSpace(ua)
	originator = strings.TrimSpace(originator)
	if ua == "" || originator == "" {
		return "", false
	}
	token, _, _ := strings.Cut(strings.ToLower(ua), "/")
	token = strings.TrimSpace(token)
	if token == "" || !strings.EqualFold(originator, token) {
		return "", false
	}
	return token, true
}

// hasPairedCodexClientIdentity recognizes a client-declared Codex UA/Originator
// shape (for example 0.180.0 app-server's codex_app_server pair). It is a shape
// hint only, never a credential or an authorization gate for sensitive headers.
func hasPairedCodexClientIdentity(ua, originator string) bool {
	token, ok := codexPairedToken(ua, originator)
	if !ok || strings.HasPrefix(token, "codex-tui") {
		return false
	}
	return token == "codex" || strings.HasPrefix(token, "codex_") ||
		strings.HasPrefix(token, "codex-") || strings.HasPrefix(token, "codex ")
}

func codexIdentityPairForChannel(channel *dbmodel.Channel, inboundUserAgent, inboundOriginator string, fp resolvedFingerprint) (string, string) {
	if responsesCodexHeaderChannel(channel) && hasPairedCodexClientIdentity(inboundUserAgent, inboundOriginator) {
		return strings.TrimSpace(inboundUserAgent), strings.TrimSpace(inboundOriginator)
	}
	return codexIdentityPair(inboundUserAgent, fp)
}

// sensitiveClientHeader is an unconditional deny list, independent of channel
// mode or any client-reported identity. Authentication headers stay on the
// original hop-by-hop path; cookie/admin/plan headers are always stripped too.
func sensitiveClientHeader(lower string) bool {
	switch lower {
	case "authorization", "proxy-authorization", "authentication",
		"x-api-key", "api-key", "apikey", "x-goog-api-key",
		"cookie", "cookie2", "set-cookie", "x-admin-auth", "x-auth-token":
		return true
	}
	return strings.HasPrefix(lower, "x-moxia-") || strings.HasPrefix(lower, "x-octopus-")
}

// shouldForwardClientHeaderForRequest is the copy-path filter. Sensitive
// headers are filtered before any identity/business-header decision so a
// self-reported Codex pair can never change their handling.
func shouldForwardClientHeaderForRequest(key string, cliShapedCaller, allowCodexBusiness, transparent bool) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" || sensitiveClientHeader(lower) {
		return false
	}
	if allowCodexBusiness && (lower == "session-id" || lower == "x-client-request-id") {
		return true
	}
	return shouldForwardClientHeaderForCaller(key, cliShapedCaller)
}

func channelHasCustomHeader(channel *dbmodel.Channel, name string) bool {
	if channel == nil {
		return false
	}
	for _, header := range channel.CustomHeader {
		if strings.EqualFold(strings.TrimSpace(header.HeaderKey), name) {
			return true
		}
	}
	return false
}

func deprecatedCodexTUIIdentity(ua string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ua)), "codex-tui")
}

func applyTransparentChannelWireHeaders(req *http.Request, options ChannelWireHeaderOptions) {
	channel := options.Channel
	setHeaderIfMissing(req.Header, "Content-Type", "application/json")
	inboundUserAgent := strings.TrimSpace(options.InboundUserAgent)
	if inboundUserAgent == "" {
		inboundUserAgent = strings.TrimSpace(req.Header.Get("User-Agent"))
	}
	inboundOriginator := strings.TrimSpace(options.InboundOriginator)
	if inboundOriginator == "" {
		inboundOriginator = strings.TrimSpace(req.Header.Get("Originator"))
	}
	if deprecatedCodexTUIIdentity(inboundUserAgent) {
		fp := resolveFingerprintForChannel(channel)
		inboundUserAgent, inboundOriginator = fp.CodexUserAgent(), fp.CodexOriginator()
	}
	if inboundUserAgent != "" {
		req.Header.Set("User-Agent", inboundUserAgent)
	}
	if inboundOriginator != "" {
		req.Header.Set("Originator", inboundOriginator)
	}
	for _, customHeader := range channel.CustomHeader {
		headerName := strings.TrimSpace(customHeader.HeaderKey)
		if headerName == "" {
			continue
		}
		req.Header.Set(headerName, customHeader.HeaderValue)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", genericUAForChannel(channel))
	}
	enforceCodexNoAcceptEncoding(channel, req.Header)
}

func applyTransparentCodexHeaders(req *http.Request, channel *dbmodel.Channel, inboundUserAgent, inboundOriginator string) {
	setHeaderIfMissing(req.Header, "Content-Type", "application/json")
	if deprecatedCodexTUIIdentity(inboundUserAgent) {
		fp := resolveFingerprintForChannel(channel)
		inboundUserAgent, inboundOriginator = fp.CodexUserAgent(), fp.CodexOriginator()
	}
	if !channelHasCustomHeader(channel, "User-Agent") {
		if ua := strings.TrimSpace(inboundUserAgent); ua != "" {
			req.Header.Set("User-Agent", ua)
		}
	}
	if !channelHasCustomHeader(channel, "Originator") {
		if originator := strings.TrimSpace(inboundOriginator); originator != "" {
			req.Header.Set("Originator", originator)
		}
	}
	enforceCodexNoAcceptEncoding(channel, req.Header)
}

func applyCodexHeaderDefaultsForChannel(req *http.Request, internalRequest *transformermodel.InternalLLMRequest, fp resolvedFingerprint, channel *dbmodel.Channel, inboundUserAgent, inboundOriginator string) {
	if transparentResponsesHeaderMode(channel) {
		applyTransparentCodexHeaders(req, channel, inboundUserAgent, inboundOriginator)
		return
	}
	codexUserAgent, codexOriginator := codexIdentityPairForChannel(channel, inboundUserAgent, inboundOriginator, fp)
	applyCodexHeaderDefaultsWithPair(req, internalRequest, fp, codexUserAgent, codexOriginator)
}

func applyCodexHeaderDefaultsWithPair(req *http.Request, internalRequest *transformermodel.InternalLLMRequest, fp resolvedFingerprint, codexUserAgent, codexOriginator string) {
	setHeaderIfMissing(req.Header, "Content-Type", "application/json")
	setHeaderForce(req.Header, "Originator", codexOriginator)
	setHeaderForce(req.Header, "User-Agent", codexUserAgent)
	setHeaderIfMissing(req.Header, "X-Codex-Beta-Features", fp.CodexBetaFeatures())
	applyCodexResponsesLiteHeader(req.Header, internalRequest)
	applyCodexSessionHeaders(req.Header, internalRequest, fp.CodexInstallationID())
}

// responsesPassthroughAcceptEncoding scopes client Accept-Encoding forwarding to
// the Codex Responses same-protocol passthrough path; all other protocols keep
// their existing header policy.
func responsesPassthroughAcceptEncoding(channel *dbmodel.Channel, inboundType inbound.InboundType) bool {
	return channel != nil && channel.Type == outbound.OutboundTypeOpenAIResponse &&
		inboundType == inbound.InboundTypeOpenAIResponse
}

func responsesPassthroughAcceptEncodingValues(req *http.Request, options ChannelWireHeaderOptions) []string {
	if len(options.InboundAcceptEncoding) > 0 {
		return append([]string(nil), options.InboundAcceptEncoding...)
	}
	if req == nil || !responsesPassthroughAcceptEncoding(options.Channel, options.InboundType) {
		return nil
	}
	return append([]string(nil), req.Header.Values("Accept-Encoding")...)
}

func restoreResponsesAcceptEncoding(req *http.Request, channel *dbmodel.Channel, inboundType inbound.InboundType, values []string) {
	if req == nil || !responsesPassthroughAcceptEncoding(channel, inboundType) {
		return
	}
	trimmed := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			trimmed = append(trimmed, value)
		}
	}
	if len(trimmed) == 0 {
		return
	}
	req.Header.Del("Accept-Encoding")
	for _, value := range trimmed {
		req.Header.Add("Accept-Encoding", value)
	}
}
