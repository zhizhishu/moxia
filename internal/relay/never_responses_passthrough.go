package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/client"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/requestctx"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// neverResponsesPassthroughCombination is the exact scope of the raw-forwarding
// contract: a Responses channel whose Codex cloak switch is off (never/off and
// aliases) receiving a Responses client. Every other combination keeps its
// existing protocol conversion and header/body shaping byte-for-byte.
func neverResponsesPassthroughCombination(channel *dbmodel.Channel, inboundType inbound.InboundType) bool {
	if channel == nil || channel.Type != outbound.OutboundTypeOpenAIResponse {
		return false
	}
	if inboundType != inbound.InboundTypeOpenAIResponse {
		return false
	}
	return !shouldApplyChannelCloak(channel.Cloak)
}

func rawResponsesChannelAllowsPassthrough(channel *dbmodel.Channel) bool {
	if channel == nil {
		return false
	}
	if len(channel.ModelMapping) > 0 {
		return false
	}
	if channel.ParamOverride != nil && strings.TrimSpace(*channel.ParamOverride) != "" {
		return false
	}
	if channel.RedactEnabled {
		return false
	}
	if len(channel.CustomHeader) > 0 {
		return false
	}
	if strings.TrimSpace(channel.SystemPromptOverride) != "" || channel.PromptOverrideEnabled {
		return false
	}
	return true
}

// rawResponsesPassthroughEligible reports whether this attempt matches the raw
// passthrough channel/request contract, ignoring session ownership. Callers that
// only need the final decision use rawResponsesPassthroughActive.
func (ra *relayAttempt) rawResponsesPassthroughEligible() bool {
	if ra == nil || ra.channel == nil || ra.internalRequest == nil {
		return false
	}
	if len(ra.internalRequest.RawRequest) == 0 {
		return false
	}
	if !neverResponsesPassthroughCombination(ra.channel, ra.inboundType) {
		return false
	}
	if !rawResponsesChannelAllowsPassthrough(ra.channel) {
		return false
	}
	if ra.internalRequest.PromptOverridesApplied {
		return false
	}
	if ra.metrics != nil {
		if len(ra.metrics.PromptSnapshot.Sources) > 0 {
			return false
		}
		if plan := ra.metrics.AccessPlan; plan != nil &&
			(strings.TrimSpace(plan.SystemPromptOverride) != "" || plan.PromptOverrideEnabled) {
			return false
		}
		if rule := ra.metrics.AccessRouteRule; rule != nil &&
			(strings.TrimSpace(rule.SystemPromptOverride) != "" || rule.PromptOverrideEnabled) {
			return false
		}
	}
	if ra.inboundRedactActive() {
		return false
	}
	return true
}

func (ra *relayAttempt) rawResponsesPassthroughActive() bool {
	if !ra.rawResponsesPassthroughEligible() {
		return false
	}
	reason, _ := ra.rawPassthroughOwnershipFallbackReason()
	return reason == ""
}

// rawPassthroughSessionProbe reads the session-ownership inputs from the untouched
// raw client body. Reading RawRequest keeps the decision stable after the regular
// conversion path strips or rewrites the mutable internal request fields.
func rawPassthroughSessionProbe(raw []byte) (previous string, storeDisabled, hasEncrypted bool) {
	if len(raw) == 0 {
		return "", false, false
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return "", false, false
	}
	if value, ok := payload["previous_response_id"].(string); ok {
		previous = strings.TrimSpace(value)
	}
	if value, ok := payload["store"].(bool); ok {
		storeDisabled = !value
	}
	hasEncrypted = rawJSONHasEncryptedContent(payload)
	return previous, storeDisabled, hasEncrypted
}

// rawJSONHasEncryptedContent walks the decoded request body so only real JSON
// fields count as opaque content; prompt text that merely spells the key does not.
func rawJSONHasEncryptedContent(value any) bool {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if rawJSONHasEncryptedContent(item) {
				return true
			}
		}
	case map[string]any:
		if raw, ok := typed["encrypted_content"]; ok && raw != nil {
			if text, isString := raw.(string); !isString || strings.TrimSpace(text) != "" {
				return true
			}
		}
		for _, item := range typed {
			if rawJSONHasEncryptedContent(item) {
				return true
			}
		}
	}
	return false
}

func responsesItemCarriesEncryptedContent(itemType string) bool {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "reasoning", "compaction", "compaction_summary":
		return true
	default:
		return false
	}
}

// rawPassthroughOwnershipFallbackReason runs the existing session-cursor and
// encrypted-content ownership rules as a READ-ONLY check. An empty reason means
// the raw passthrough may forward the original bytes untouched; a non-empty reason
// means this attempt must take the regular conversion path so the existing
// protection strips/rewrites the request exactly as before. The bool reports
// whether foreign-owner encrypted content must be stripped explicitly: the
// conversion path drops the cursor first, which would otherwise hide the owner
// from its own encrypted-content check.
func (ra *relayAttempt) rawPassthroughOwnershipFallbackReason() (string, bool) {
	if ra == nil || ra.internalRequest == nil || ra.channel == nil {
		return "", false
	}
	previous, storeDisabled, hasEncrypted := rawPassthroughSessionProbe(ra.internalRequest.RawRequest)
	if previous == "" && !hasEncrypted {
		return "", false
	}
	var (
		owner responsesSessionEntry
		ok    bool
	)
	if previous != "" {
		owner, ok = responsesSessionOwnerWithContext(ra.context(), previous)
	}
	tenantMatches := ok && responsesSessionOwnerMatches(owner, ra.apiKeyID, ra.userID)
	attemptMatches := tenantMatches && ra.channel.ID == owner.channelID && ra.usedKey.ID == owner.channelKeyID
	if previous != "" {
		switch {
		case ok && responsesSessionEntryRetired(owner):
			return "retired_session_cursor", hasEncrypted
		case ok && !tenantMatches:
			return "foreign_session_cursor_owner", hasEncrypted
		case tenantMatches:
			source := strings.TrimSpace(owner.source)
			if strings.EqualFold(source, responseSessionSourceChat) ||
				(source == "" && looksLikeChatCompletionID(previous)) {
				return "chat_sourced_session_cursor", false
			}
			if !attemptMatches {
				return "session_cursor_channel_key_mismatch", hasEncrypted
			}
		case storeDisabled || !ra.canTrustStickyForUnknownResponsesCursor():
			return "unknown_session_cursor", false
		}
	}
	return "", false
}

// rawCompactSessionOwnershipFallbackReason is the read-only ownership check for
// the /responses/compact raw passthrough. Only a recorded owner that belongs to a
// different tenant or another channel/key triggers the conversion fallback; an
// unknown cursor is left on the raw path (round-6 compact contract).
func rawCompactSessionOwnershipFallbackReason(ctx context.Context, payload map[string]any, channel *dbmodel.Channel, channelKeyID, reqTokenID, reqUserID int) string {
	if channel == nil {
		return ""
	}
	previous := rawProtocolPreviousResponseID(payload)
	if previous == "" {
		return ""
	}
	owner, ok := responsesSessionOwnerWithContext(ctx, previous)
	if !ok {
		return ""
	}
	if !responsesSessionOwnerMatches(owner, reqTokenID, reqUserID) {
		return "foreign_session_cursor_owner"
	}
	if responsesSessionEntryRetired(owner) {
		return "retired_session_cursor"
	}
	if channel.ID != owner.channelID {
		return "session_cursor_channel_mismatch"
	}
	if channelKeyID != 0 && channelKeyID != owner.channelKeyID {
		return "session_cursor_key_mismatch"
	}
	return ""
}

// keepNeverResponsesResponseIdentity reports whether the client projection must
// leave service_tier and system_fingerprint untouched. The scope is the channel
// combination itself (not just the raw-body fast path), so a never Responses
// channel never strips these upstream fields on the way back to the client.
func (ra *relayAttempt) keepNeverResponsesResponseIdentity() bool {
	if ra == nil {
		return false
	}
	return neverResponsesPassthroughCombination(ra.channel, ra.inboundType)
}

func rawPassthroughIngressProxyHeader(lower string) bool {
	if reverseProxyHeaders[lower] || cdnInfraHeaders[lower] {
		return true
	}
	if strings.HasPrefix(lower, "x-forwarded-") || strings.HasPrefix(lower, "cf-") {
		return true
	}
	switch lower {
	case "x-forwarded-for", "x-forwarded-host", "x-forwarded-proto", "x-forwarded-port",
		"x-real-ip", "forwarded", "cf-connecting-ip", "true-client-ip", "x-client-ip",
		"x-cluster-client-ip", "via":
		return true
	}
	return false
}

func rawPassthroughHeaderSkip(lower string) bool {
	if lower == "" {
		return true
	}
	if lower == "authorization" {
		return false
	}
	if lower == "host" || lower == "content-length" {
		return true
	}
	switch lower {
	case "connection", "keep-alive", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	if strings.HasPrefix(lower, "proxy-") {
		return true
	}
	if sensitiveClientHeader(lower) {
		return true
	}
	return rawPassthroughIngressProxyHeader(lower)
}

func rawClientHeaderValues(header http.Header, name string) []string {
	if header == nil {
		return nil
	}
	if values := header.Values(name); len(values) > 0 {
		return values
	}
	for key, values := range header {
		if strings.EqualFold(key, name) {
			return values
		}
	}
	return nil
}

func rawInboundHeaderNames(c *gin.Context) []string {
	if c != nil && c.Request != nil {
		if names, ok := requestctx.RawHeaderNamesFromContext(c.Request.Context()); ok {
			return names
		}
	}
	return nil
}

func sortedClientHeaderKeys(header http.Header) []string {
	keys := make([]string, 0, len(header))
	for key := range header {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		return strings.ToLower(keys[i]) < strings.ToLower(keys[j])
	})
	return keys
}

func buildRawResponsesPassthroughHeaders(outboundRequest *http.Request, c *gin.Context, channelKey string) []string {
	if outboundRequest == nil || c == nil || c.Request == nil {
		return nil
	}
	outboundRequest.Header = make(http.Header)
	order := make([]string, 0, len(c.Request.Header)+1)
	seen := make(map[string]bool, len(c.Request.Header)+1)
	add := func(rawName string) {
		name := strings.TrimSpace(rawName)
		lower := strings.ToLower(name)
		if lower == "" || seen[lower] {
			return
		}
		// Host and Content-Length are written by net/http outside Header; keep their
		// client spelling/position in the order list so the wire rewriter restores it.
		if lower == "host" || lower == "content-length" {
			order = append(order, name)
			seen[lower] = true
			return
		}
		if rawPassthroughHeaderSkip(lower) {
			return
		}
		if lower == "authorization" {
			outboundRequest.Header.Add(name, "Bearer "+channelKey)
			order = append(order, name)
			seen[lower] = true
			return
		}
		values := rawClientHeaderValues(c.Request.Header, name)
		if len(values) == 0 {
			return
		}
		for _, value := range values {
			outboundRequest.Header.Add(name, value)
		}
		order = append(order, name)
		seen[lower] = true
	}
	if names := rawInboundHeaderNames(c); len(names) > 0 {
		for _, name := range names {
			add(name)
		}
		for _, key := range sortedClientHeaderKeys(c.Request.Header) {
			add(key)
		}
	} else {
		for _, key := range sortedClientHeaderKeys(c.Request.Header) {
			add(key)
		}
	}
	if !seen["authorization"] {
		outboundRequest.Header.Add("Authorization", "Bearer "+channelKey)
		order = append(order, "Authorization")
	}
	if !seen["user-agent"] {
		// Suppress net/http's implicit Go-http-client default UA: a client that sent
		// no User-Agent must reach the upstream with no User-Agent at all.
		outboundRequest.Header["User-Agent"] = []string{""}
	}
	return order
}

func applyRawResponsesPassthroughHeaders(outboundRequest *http.Request, c *gin.Context, channelKey string) {
	order := buildRawResponsesPassthroughHeaders(outboundRequest, c, channelKey)
	if outboundRequest != nil && len(order) > 0 {
		*outboundRequest = *outboundRequest.WithContext(client.WithClientHeaderOrder(outboundRequest.Context(), order))
	}
}

func (ra *relayAttempt) applyRawResponsesPassthroughHeaders(outboundRequest *http.Request) {
	if ra == nil || ra.channel == nil {
		return
	}
	applyRawResponsesPassthroughHeaders(outboundRequest, ra.c, ra.usedKey.ChannelKey)
}

// rawCompactPassthroughActive scopes the same raw forwarding contract to the
// /responses/compact raw-protocol endpoint (still a Responses client talking to
// a type=1 Responses channel with the cloak switch off).
func rawCompactPassthroughActive(options RawProtocolOptions, channel *dbmodel.Channel) bool {
	if !isResponsesCompactRawProtocol(options) {
		return false
	}
	if channel == nil || channel.Type != outbound.OutboundTypeOpenAIResponse {
		return false
	}
	if shouldApplyChannelCloak(channel.Cloak) {
		return false
	}
	return rawResponsesChannelAllowsPassthrough(channel)
}
