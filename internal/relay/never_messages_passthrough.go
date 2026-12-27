package relay

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/zhizhishu/moxia/internal/client"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	authropicOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/authropic"
)

// The generic cloak-off filter drops SDK metadata and beta capabilities.
// Restore only client-declared protocol headers for a byte-preserved Messages
// request. Authentication, cookies, proxy and internal headers stay filtered.
func (ra *relayAttempt) restoreNativeMessagesHeaders(out *http.Request) {
	in := ra.c.Request
	if ua := in.UserAgent(); ua != "" {
		out.Header.Set("User-Agent", ua)
	}
	for _, name := range []string{
		"X-Stainless-Arch", "X-Stainless-Lang", "X-Stainless-OS", "X-Stainless-Package-Version",
		"X-Stainless-Retry-Count", "X-Stainless-Runtime", "X-Stainless-Runtime-Version",
	} {
		if values := in.Header.Values(name); len(values) > 0 {
			out.Header[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
		}
	}
	if values := in.Header.Values("Anthropic-Beta"); len(values) > 0 {
		// Preserve the original field values unless a channel or administrator
		// explicitly changes the capability set. Avoid quadratic per-flag appends.
		oneMillion := out.Header.Get("Anthropic-Beta") == model.AnthropicOneMillionBeta
		strip := settingString(dbmodel.SettingKeyClaudeBetaStripFlags, "")
		out.Header["Anthropic-Beta"] = append([]string(nil), values...)
		if oneMillion || strip != "" {
			flags := strings.Split(strings.Join(values, ","), ",")
			out.Header.Del("Anthropic-Beta")
			if kept := model.StripClaudeBetaFlags(flags, strip); len(kept) > 0 {
				out.Header.Set("Anthropic-Beta", strings.Join(kept, ","))
			}
			if oneMillion {
				addAnthropicBetaHeader(out.Header, model.AnthropicOneMillionBeta)
			}
		}
	}
	if names := rawInboundHeaderNames(ra.c); len(names) > 0 {
		*out = *out.WithContext(client.WithClientHeaderOrder(out.Context(), names))
	}
}

// nativeMessagesPlan is the decision for a same-protocol Claude Messages
// request under cloak=never. Active means the original client body can be sent
// byte-for-byte; fallback reasons keep the normal conversion path.
type nativeMessagesPlan struct {
	Active         bool
	Body           []byte
	FallbackReason string
	StripOwnership bool
}

// neverMessagesPassthroughCombination is the exact scope of the raw-forwarding
// contract: an Anthropic channel whose cloak switch is off receiving a native
// Anthropic Messages client.
func neverMessagesPassthroughCombination(channel *dbmodel.Channel, inboundType inbound.InboundType) bool {
	if channel == nil || channel.Type != outbound.OutboundTypeAnthropic {
		return false
	}
	if inboundType != inbound.InboundTypeAnthropic {
		return false
	}
	return !shouldApplyChannelCloak(channel.Cloak)
}

// nativeMessagesChannelAllowsPassthrough rejects any channel feature that needs
// to rewrite the request body (mapping, param override, redaction, prompt layer,
// custom headers).
func nativeMessagesChannelAllowsPassthrough(channel *dbmodel.Channel) bool {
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

func buildNativeMessagesBody(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	return append([]byte(nil), raw...)
}

func (ra *relayAttempt) nativeMessagesPassthroughEligible(outAdapter model.Outbound) bool {
	if ra == nil || ra.channel == nil || ra.internalRequest == nil {
		return false
	}
	if len(ra.internalRequest.RawRequest) == 0 || ra.internalRequest.IsEmbeddingRequest() {
		return false
	}
	if _, ok := outAdapter.(*authropicOutbound.MessageOutbound); !ok {
		return false
	}
	if !neverMessagesPassthroughCombination(ra.channel, ra.inboundType) {
		return false
	}
	if !nativeMessagesChannelAllowsPassthrough(ra.channel) {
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

func (ra *relayAttempt) nativeMessagesAuditFallbackReason() string {
	if ra == nil {
		return ""
	}
	if ra.inboundRedactActive() {
		return "inbound_redaction_required"
	}
	if ra.activeReplyGuard() != nil {
		return "output_reply_guard_required"
	}
	if ra.requestAudit != nil && ra.channel != nil && ra.requestAudit.auditsChannel(ra.channel.ID) {
		return "request_audit_required"
	}
	return ""
}

// nativeMessagesOwnershipFallbackReason keeps raw forwarding off whenever the
// raw body's model or opaque ownership fields conflict with the routed attempt.
func (ra *relayAttempt) nativeMessagesOwnershipFallbackReason() (string, bool) {
	if ra == nil || ra.internalRequest == nil {
		return "", false
	}
	if modelName, ok := nativeMessagesRawModel(ra.internalRequest.RawRequest); ok &&
		strings.TrimSpace(modelName) != strings.TrimSpace(ra.internalRequest.Model) {
		return "native_messages_model_ownership_conflict", false
	}
	if reason, strip := ra.rawPassthroughOwnershipFallbackReason(); reason != "" {
		return reason, strip
	}
	if ra.internalRequest.PreviousResponseID != nil {
		return "native_messages_cursor_ownership_conflict", false
	}
	return "", false
}

func nativeMessagesRawModel(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var payload struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || strings.TrimSpace(payload.Model) == "" {
		return "", false
	}
	return payload.Model, true
}

func stripNativeMessagesOwnership(req *model.InternalLLMRequest) {
	if req == nil || len(req.AnthropicExtraTopLevel) == 0 {
		return
	}
	// Candidate/racer templates can share the underlying map; never mutate a
	// shallow copy in place. Build a private copy before deleting ownership keys.
	req.AnthropicExtraTopLevel = cloneRawJSONMessageMap(req.AnthropicExtraTopLevel)
	delete(req.AnthropicExtraTopLevel, "previous_response_id")
	delete(req.AnthropicExtraTopLevel, "encrypted_content")
}

func planNativeMessages(ra *relayAttempt, outAdapter model.Outbound) nativeMessagesPlan {
	if ra == nil {
		return nativeMessagesPlan{}
	}
	return ra.planNativeMessages(outAdapter)
}

func (ra *relayAttempt) planNativeMessages(outAdapter model.Outbound) nativeMessagesPlan {
	if !ra.nativeMessagesPassthroughEligible(outAdapter) {
		return nativeMessagesPlan{}
	}
	if reason := ra.nativeMessagesAuditFallbackReason(); reason != "" {
		return nativeMessagesPlan{FallbackReason: reason}
	}
	if reason, _ := ra.nativeMessagesOwnershipFallbackReason(); reason != "" {
		return nativeMessagesPlan{FallbackReason: reason, StripOwnership: true}
	}
	return nativeMessagesPlan{
		Active: true,
		Body:   buildNativeMessagesBody(ra.internalRequest.RawRequest),
	}
}
