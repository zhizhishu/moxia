package relay

import (
	"errors"
	"net/http"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func (ra *relayAttempt) shouldFallbackAnthropicStreamToNonStream(statusCode int) bool {
	if ra == nil || ra.internalRequest == nil {
		return false
	}
	if ra.channel == nil || ra.channel.Type != outbound.OutboundTypeAnthropic {
		return false
	}
	if ra.internalRequest.Stream == nil || !*ra.internalRequest.Stream {
		return false
	}
	switch statusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 520:
		return true
	default:
		return false
	}
}

func (ra *relayAttempt) shouldPreferAnthropicNonStreamUpstream() bool {
	// Prefer the real client streaming shape first. CPA/CLIProxyAPI 1M routes can
	// take longer than common 60s reverse-proxy idle limits before a non-stream
	// response returns headers, which looks like "context canceled" downstream.
	// Keep the compatibility retry in shouldFallbackAnthropicStreamToNonStream
	// for upstreams that explicitly reject stream requests.
	return false
}

func (ra *relayAttempt) shouldForceOpenAIResponsesStreamUpstream(outAdapter model.Outbound) bool {
	if ra == nil || ra.rawResponsesPassthroughActive() {
		return false
	}
	switch outAdapter.(type) {
	case *openaiOutbound.ResponseOutbound:
		return true
	default:
		return false
	}
}

// shouldForceAnthropicStreamUpstream forces a streaming upstream request for
// Claude-Code-cloaked Anthropic channels even when the client asked for a
// non-stream response. Real Claude Code always streams, and some relays (e.g.
// the relay) refuse non-stream requests on gated models (opus) outright — a
// non-stream upstream call is risk-rejected before the business layer. octopus
// streams upstream to stay claude-code-shaped, then aggregates the SSE back into a
// single non-stream JSON response for the client (handleStreamResponseAsNonStream),
// so non-CLI/non-stream clients still get served. Gated on the same cloak switch as
// the claude-code header defaults, so an explicit cloak=off opts out.
func (ra *relayAttempt) shouldForceAnthropicStreamUpstream() bool {
	if ra == nil || ra.channel == nil {
		return false
	}
	if ra.channel.Type != outbound.OutboundTypeAnthropic {
		return false
	}
	// 注意：下面用到 ra.internalRequest 之前必须先确认 ra.relayRequest 存在 ——
	// 它是嵌入指针，nil 时连 `ra.internalRequest == nil` 这种判空都会先解引用再崩。
	// 嵌入流量永不强制流式：CLI 形状是给聊天/响应类流量模拟真 CLI 的，嵌入没有
	// CLI 可言；而且 EmbeddingOutbound.TransformStream 直接报错
	// （embedding.go:122 "streaming is not supported for embedding API"）。一旦
	// 被强制流式，上游返回的 JSON 会进 handleStreamResponseAsNonStream，那里对
	// 非 SSE 内容直接判错 —— 用户看到的是一次莫名其妙的失败。
	if ra.embeddingRequest() {
		return false
	}
	return shouldApplyChannelCloak(ra.channel.Cloak)
}

func (ra *relayAttempt) shouldRecoverOpenAIResponsesInvalidEncryptedContent(statusCode int, err error) bool {
	if ra == nil || err == nil || ra.internalRequest == nil || ra.rawResponsesPassthroughActive() {
		return false
	}
	if statusCode != http.StatusBadRequest {
		return false
	}
	if ra.inboundType != inbound.InboundTypeOpenAIResponse || ra.channel == nil || ra.channel.Type != outbound.OutboundTypeOpenAIResponse {
		return false
	}
	if ra.internalRequest.IsResponsesCompactionTrigger() || !requestHasResponsesEncryptedContent(ra.internalRequest) {
		return false
	}
	var upErr *upstreamError
	if !errors.As(err, &upErr) {
		return false
	}
	return isOpenAIResponsesInvalidEncryptedContent(upErr.Body())
}

func (ra *relayAttempt) shouldRecoverOpenAIResponsesPreviousResponseNotFound(statusCode int, err error) bool {
	if ra == nil || err == nil || ra.internalRequest == nil || ra.internalRequest.PreviousResponseID == nil || ra.rawResponsesPassthroughActive() {
		return false
	}
	if ra.inboundType != inbound.InboundTypeOpenAIResponse || ra.channel == nil || ra.channel.Type != outbound.OutboundTypeOpenAIResponse {
		return false
	}
	if !ra.responsesRequestSafeForCursorRecovery() {
		return false
	}
	var upErr *upstreamError
	if !errors.As(err, &upErr) {
		return false
	}
	switch statusCode {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
		return isOpenAIResponsesPreviousResponseNotFound(upErr.Body())
	default:
		return false
	}
}

func (ra *relayAttempt) shouldRecoverSynthesizedCodexResponsesCursor(statusCode int, err error) bool {
	if ra == nil || err == nil || ra.internalRequest == nil || ra.internalRequest.PreviousResponseID == nil {
		return false
	}
	if statusCode != http.StatusBadRequest {
		return false
	}
	if ra.inboundType != inbound.InboundTypeOpenAIResponse || ra.channel == nil || ra.channel.Type != outbound.OutboundTypeOpenAIResponse {
		return false
	}
	if ra.inboundLooksLikeCodexClient() {
		return false
	}
	if !ra.shouldUseCodexFingerprint() || !ra.responsesRequestSafeForSynthesizedCursorRecovery() || requestHasResponsesEncryptedContent(ra.internalRequest) {
		return false
	}
	var upErr *upstreamError
	return errors.As(err, &upErr)
}

func (ra *relayAttempt) responsesRequestSafeForSynthesizedCursorRecovery() bool {
	if ra == nil || ra.internalRequest == nil || ra.internalRequest.IsResponsesCompactionTrigger() {
		return false
	}
	if ra.responsesRequestSafeForCursorRecovery() {
		return true
	}
	if !responsesMessagesContainToolOutput(ra.internalRequest.Messages) {
		return false
	}
	if ra.internalRequest.PreviousResponseID == nil {
		return false
	}
	history, ok := responsesSessionTranscript(*ra.internalRequest.PreviousResponseID, ra.apiKeyID, ra.userID)
	return ok && len(history) > 0
}

func (ra *relayAttempt) responsesRequestSafeForCursorRecovery() bool {
	// Retrying without the cursor would compact a different conversation.
	if ra == nil || ra.internalRequest == nil || ra.internalRequest.IsResponsesCompactionTrigger() {
		return false
	}
	for _, message := range ra.internalRequest.Messages {
		if strings.EqualFold(strings.TrimSpace(message.Role), "tool") {
			return false
		}
	}
	return true
}

func isOpenAIResponsesPreviousResponseNotFound(body string) bool {
	normalized := strings.ToLower(strings.TrimSpace(body))
	if normalized == "" {
		return false
	}
	if strings.Contains(normalized, "previous_response_not_found") ||
		strings.Contains(normalized, "previous response not found") ||
		strings.Contains(normalized, "previous_response_id") && strings.Contains(normalized, "not found") ||
		strings.Contains(normalized, "no response found") ||
		strings.Contains(normalized, "could not find response") {
		return true
	}
	return false
}

func isOpenAIResponsesInvalidEncryptedContent(body string) bool {
	normalized := strings.ToLower(strings.TrimSpace(body))
	if normalized == "" {
		return false
	}
	return strings.Contains(normalized, "invalid_encrypted_content") ||
		strings.Contains(normalized, "encrypted content could not be decrypted") ||
		strings.Contains(normalized, "encrypted content could not be verified") ||
		strings.Contains(normalized, "could not be decrypted or parsed")
}

func (ra *relayAttempt) shouldFallbackOpenAIResponsesToChat(statusCode int, err error) bool {
	if ra == nil || err == nil || ra.rawResponsesPassthroughActive() {
		return false
	}
	if ra.internalRequest != nil && ra.internalRequest.IsResponsesCompactionTrigger() {
		return false
	}
	if ra.inboundType != inbound.InboundTypeOpenAIResponse || ra.channel.Type != outbound.OutboundTypeOpenAIResponse {
		return false
	}
	// A codex-cloaked responses upstream is a genuine codex / OpenAI Responses
	// endpoint: it only accepts /v1/responses and rejects /v1/chat/completions with
	// 403 "codex clients may only use the OpenAI Responses protocol at /v1/responses".
	// Downgrading it to chat can never succeed — it only turns a transient
	// responses-side error (e.g. a 502/503 hiccup) into a hard 403 — so never fall
	// back for codex channels; let the balancer fail over to the next channel
	// instead. Plain (cloak=never) responses-compatible proxies still fall back.
	if ra.shouldUseCodexFingerprint() {
		return false
	}
	if !ra.responsesRequestSafeForChatFallback() {
		return false
	}
	var upErr *upstreamError
	if !errors.As(err, &upErr) {
		return false
	}
	switch upErr.StatusCode() {
	case http.StatusForbidden:
		return isOpenAIResponsesProxyCompatibilityError(upErr.Body())
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusUnprocessableEntity:
		return isOpenAIResponsesEndpointUnsupportedError(upErr.StatusCode(), upErr.Body())
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 520:
		return true
	default:
		compatibleStatus := statusCode == http.StatusBadRequest ||
			statusCode == http.StatusNotFound ||
			statusCode == http.StatusMethodNotAllowed ||
			statusCode == http.StatusUnprocessableEntity ||
			statusCode == http.StatusBadGateway ||
			statusCode == http.StatusServiceUnavailable ||
			statusCode == http.StatusGatewayTimeout ||
			statusCode == 520
		return compatibleStatus && isOpenAIResponsesEndpointUnsupportedError(statusCode, upErr.Body())
	}
}

func isOpenAIResponsesProxyCompatibilityError(body string) bool {
	normalized := strings.ToLower(strings.TrimSpace(body))
	if normalized == "" {
		return false
	}
	if strings.Contains(normalized, "invalid_api_key") ||
		strings.Contains(normalized, "invalid api key") ||
		strings.Contains(normalized, "unauthorized") ||
		strings.Contains(normalized, "permission denied") {
		return false
	}
	return strings.Contains(normalized, "bad_response_status_code") ||
		strings.Contains(normalized, "insufficient account balance") ||
		strings.Contains(normalized, "response api") ||
		strings.Contains(normalized, "responses endpoint")
}

func (ra *relayAttempt) responsesRequestSafeForChatFallback() bool {
	if ra == nil || ra.internalRequest == nil {
		return false
	}
	if ra.internalRequest.IsImageGenerationRequest() {
		return false
	}
	for _, modality := range ra.internalRequest.Modalities {
		switch strings.ToLower(strings.TrimSpace(modality)) {
		case "image", "audio":
			return false
		}
	}
	for _, message := range ra.internalRequest.Messages {
		if message.Audio != nil || len(message.Images) > 0 {
			return false
		}
		for _, part := range message.Content.MultipleContent {
			partType := strings.ToLower(strings.TrimSpace(part.Type))
			if partType != "" && partType != "text" {
				return false
			}
			if part.ImageURL != nil || part.Audio != nil || part.File != nil {
				return false
			}
		}
	}
	for _, tool := range ra.internalRequest.Tools {
		toolType := strings.ToLower(strings.TrimSpace(tool.Type))
		if tool.ImageGeneration != nil || toolType == "image_generation" {
			return false
		}
		if toolType != "" && toolType != "function" {
			return false
		}
	}
	return true
}

func isOpenAIResponsesEndpointUnsupportedError(statusCode int, body string) bool {
	normalized := strings.ToLower(strings.TrimSpace(body))
	if normalized == "" {
		return false
	}

	hasEndpointSignal := strings.Contains(normalized, "responses") ||
		strings.Contains(normalized, "/v1/responses") ||
		strings.Contains(normalized, "response api") ||
		strings.Contains(normalized, "response endpoint")

	hasUnsupportedSignal := strings.Contains(normalized, "not support") ||
		strings.Contains(normalized, "unsupported") ||
		strings.Contains(normalized, "not implemented") ||
		strings.Contains(normalized, "unknown url") ||
		strings.Contains(normalized, "unknown endpoint") ||
		strings.Contains(normalized, "invalid endpoint") ||
		strings.Contains(normalized, "no route") ||
		strings.Contains(normalized, "route not found") ||
		strings.Contains(normalized, "not found") ||
		strings.Contains(normalized, "method not allowed")

	if hasEndpointSignal && hasUnsupportedSignal {
		return true
	}

	switch statusCode {
	case http.StatusNotFound:
		return strings.Contains(normalized, "404 page not found") ||
			strings.Contains(normalized, "cannot post /v1/responses") ||
			strings.Contains(normalized, "no route")
	case http.StatusMethodNotAllowed:
		return strings.Contains(normalized, "method not allowed") ||
			strings.Contains(normalized, "cannot post /v1/responses")
	default:
		return false
	}
}
