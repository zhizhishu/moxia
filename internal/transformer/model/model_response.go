package model

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Response is the unified response model.
// To reduce the work of converting the response, we use the OpenAI response format.
// And other llm provider should convert the response to this format.
// NOTE: the OpenAI stream and non-stream response reuse same struct.
type InternalLLMResponse struct {
	ID string `json:"id"`

	// A list of chat completion choices. Can be more than one if `n` is greater
	// than 1.
	// For chat completion responses, this field is required.
	// For embedding responses, this field should be empty and EmbeddingData should be used instead.
	Choices []Choice `json:"choices,omitempty"`

	// Embedding API 响应（与 Choices 互斥）
	// EmbeddingData is the list of embedding objects.
	// For embedding responses, this field is required.
	// For chat completion responses, this field should be empty.
	EmbeddingData []EmbeddingObject `json:"embedding_data,omitempty"`

	// Object is the type of the response.
	// e.g. "chat.completion", "chat.completion.chunk", "list"
	Object string `json:"object"`

	// Created is the timestamp of when the response was created.
	Created int64 `json:"created"`

	// Model is the model used to generate the response.
	Model string `json:"model"`

	// UpstreamDeclaredModel carries the model name the upstream self-declared in
	// this response body (e.g. Gemini's modelVersion, or the `model` field of an
	// OpenAI/Anthropic body). Audit-only observation: it is never serialized
	// (json:"-"), so it cannot reach a client body or SSE frame, and it is never
	// used for display or billing. captureUpstreamDeclaredModel reads it to compare
	// against the model actually sent, leaving Model (and the model_mapping rewrite
	// keyed on it) as the client-visible contract.
	UpstreamDeclaredModel string `json:"-"`

	// An optional field that will only be present when you set stream_options: {"include_usage": true} in your request.
	// When present, it contains a null value except for the last chunk which contains the token usage statistics
	// for the entire request.
	Usage *Usage `json:"usage,omitempty"`

	// This fingerprint represents the backend configuration that the model runs with.
	//
	// Can be used in conjunction with the `seed` request parameter to understand when
	// backend changes have been made that might impact determinism.
	SystemFingerprint string `json:"system_fingerprint,omitempty"`

	// ServiceTier is the service tier of the response.
	// e.g. "free", "standard", "premium"
	ServiceTier string `json:"service_tier,omitempty"`

	// ResponsesStatus carries the upstream Responses API terminal status
	// (completed/incomplete/...) verbatim so the non-stream inbound projection
	// reports the real status even when the choice also carries tool calls. It is
	// internal-only and never serialized into any client-facing protocol body.
	ResponsesStatus string `json:"-"`

	// AnthropicStopReason / AnthropicStopSequence preserve the native Messages
	// stop metadata verbatim (including absent vs explicit null) so a Messages
	// round-trip does not coerce pause_turn/refusal/stop_sequence to end_turn.
	// AnthropicStopReasonPresent records that a message_delta carried the field
	// (even when its value was null); AnthropicMessageStop records a real
	// upstream message_stop event. All are help fields, never serialized.
	AnthropicStopReason          *string `json:"-"`
	AnthropicStopSequence        *string `json:"-"`
	AnthropicStopReasonPresent   bool    `json:"-"`
	AnthropicStopSequencePresent bool    `json:"-"`
	AnthropicMessageStop         bool    `json:"-"`

	// AnthropicNativeBlocks preserves the upstream Messages content blocks in
	// order when the response contains blocks that have no internal chat
	// equivalent (server_tool_use, *_tool_result, ...). Only the Anthropic
	// inbound projects them back; other protocols ignore this help field.
	AnthropicNativeBlocks []json.RawMessage `json:"-"`

	// Error is the error information, will present if request to llm service failed with status >= 400.
	Error *ResponseError `json:"error,omitempty"`
}

func (r *InternalLLMResponse) ClearHelpFields() {
	for i, choice := range r.Choices {
		if choice.Message != nil {
			choice.Message.ClearHelpFields()
		}

		if choice.Delta != nil {
			choice.Delta.ClearHelpFields()
		}

		r.Choices[i] = choice
	}
}

// IsEmbeddingResponse returns true if this is an embedding response.
func (r *InternalLLMResponse) IsEmbeddingResponse() bool {
	return len(r.EmbeddingData) > 0
}

// IsChatResponse returns true if this is a chat completion response.
func (r *InternalLLMResponse) IsChatResponse() bool {
	return len(r.Choices) > 0
}

// Choice represents a choice in the response.
// Choice represents a choice in the response.
type Choice struct {
	// Index is the index of the choice in the list of choices.
	Index int `json:"index"`

	// Message is the message content, will present if stream is false
	Message *Message `json:"message,omitempty"`

	// Delta is the stream event content, will present if stream is true
	Delta *Message `json:"delta,omitempty"`

	// FinishReason is the reason the model stopped generating tokens.
	// e.g. "stop", "length", "content_filter", "function_call", "tool_calls"
	FinishReason *string `json:"finish_reason,omitempty"`

	Logprobs *LogprobsContent `json:"logprobs,omitempty"`
}

// LogprobsContent represents logprobs information.
type LogprobsContent struct {
	Content []TokenLogprob `json:"content"`
}

// TokenLogprob represents logprob for a token.
type TokenLogprob struct {
	Token       string       `json:"token"`
	Logprob     float64      `json:"logprob"`
	Bytes       []int        `json:"bytes,omitempty"`
	TopLogprobs []TopLogprob `json:"top_logprobs,omitempty"`
}

// TopLogprob represents top alternative tokens.
type TopLogprob struct {
	Token   string  `json:"token"`
	Logprob float64 `json:"logprob"`
	Bytes   []int   `json:"bytes,omitempty"`
}

type ResponseMeta struct {
	ID    string `json:"id"`
	Usage *Usage `json:"usage"`
}

// Usage Represents the total token usage per request to OpenAI.
// For embedding requests, CompletionTokens is always 0.
type Usage struct {
	PromptTokens            int64                    `json:"prompt_tokens"`
	CompletionTokens        int64                    `json:"completion_tokens"`
	TotalTokens             int64                    `json:"total_tokens"`
	PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details"`

	// AnthropicOpeningOutput is provenance, not an upstream usage field. A later
	// message_delta reporting the same number is still authoritative.
	AnthropicOpeningOutput bool `json:"-"`

	// Distinguish an explicitly reported zero from an absent completion count.
	CompletionTokensReported bool `json:"-"`
	// PromptTokensPresent / CacheReadInputTokensPresent distinguish explicit
	// zero counts from omitted fields across cumulative usage merges.
	PromptTokensPresent         bool `json:"-"`
	CacheReadInputTokensPresent bool `json:"-"`

	// Output only. A detailed breakdown of the token count for each modality in the prompt.
	PromptModalityTokenDetails []ModalityTokenCount `json:"-"`
	// Output only. A detailed breakdown of the token count for each modality in the candidates.
	CompletionModalityTokenDetails []ModalityTokenCount `json:"-"`
	// Provider-native cache fields kept for metrics and billing.
	AnthropicUsage           bool  `json:"-"`
	CacheCreationInputTokens int64 `json:"-"`
	// CacheCreationInputTokensPresent distinguishes an explicitly reported
	// cache-write total (including explicit 0) from an absent total that may be
	// derived from the TTL split. Billing must not resurrect a stale TTL split
	// when the authoritative total is explicitly zero.
	CacheCreationInputTokensPresent bool `json:"-"`
	// CacheCreation5m/1hInputTokens split the cache-creation total by TTL bucket, from
	// Anthropic's nested usage.cache_creation{ephemeral_5m/1h_input_tokens}. Anthropic
	// prices 5m vs 1h cache writes differently, so keeping the split lets logs/billing
	// reflect that instead of lumping both into one figure. Zero when the upstream did
	// not report the breakdown.
	CacheCreation5mInputTokens int64 `json:"-"`
	CacheCreation1hInputTokens int64 `json:"-"`
	// Separate observation only: never fold OpenAI lifetimes into Anthropic or billed counts.
	OpenAICacheWrite *OpenAICacheWrite `json:"-"`
	// Some OpenAI-compatible proxies expose Anthropic-style cache fields where
	// input_tokens excludes cache read/write tokens.
	SeparateCacheInputTokens bool `json:"-"`
	// SeparateReasoningTokens marks an upstream that reports thinking tokens as a count
	// of their own, next to the visible output (Gemini: candidatesTokenCount vs
	// thoughtsTokenCount), so CompletionTokens never contains the thoughts.
	//
	// 内部解释标记, 不是协议字段: json:"-" 保证它不进出站形状、也不改任何计费数字
	// (计费仍只用上游自报的 CompletionTokens)。用途只有两个: 被动探针不再把这种
	// 并列口径当成“可以从输出里扣掉”的明细; relay 落库时把这份口径钉到最终成功的
	// 那次尝试上, 让日志读回时不必再靠渠道类型去猜。
	SeparateReasoningTokens bool `json:"-"`
}

func (u *Usage) UnmarshalJSON(data []byte) error {
	type usageAlias Usage
	var aux struct {
		usageAlias
		PromptTokens             *int64                   `json:"prompt_tokens"`
		CompletionTokens         *int64                   `json:"completion_tokens"`
		InputTokens              *int64                   `json:"input_tokens"`
		OutputTokens             *int64                   `json:"output_tokens"`
		InputTokensDetails       *PromptTokensDetails     `json:"input_tokens_details"`
		OutputTokensDetails      *CompletionTokensDetails `json:"output_tokens_details"`
		CachedTokens             *int64                   `json:"cached_tokens"`
		PromptCacheHitTokens     *int64                   `json:"prompt_cache_hit_tokens"`
		CacheCreationInputTokens *int64                   `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     *int64                   `json:"cache_read_input_tokens"`
		CacheCreation            *struct {
			Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
			Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation"`
	}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*u = Usage(aux.usageAlias)
	u.OpenAICacheWrite = ParseOpenAICacheWrite(data)
	u.CompletionTokensReported = (aux.CompletionTokens != nil && *aux.CompletionTokens == 0) ||
		(aux.OutputTokens != nil && *aux.OutputTokens == 0)
	if aux.CompletionTokens != nil {
		u.CompletionTokens = *aux.CompletionTokens
	}

	if aux.PromptTokens != nil {
		u.PromptTokens = *aux.PromptTokens
		u.PromptTokensPresent = true
	} else if aux.InputTokens != nil {
		u.PromptTokens = *aux.InputTokens
		u.PromptTokensPresent = true
	}
	if u.CompletionTokens == 0 && aux.OutputTokens != nil {
		u.CompletionTokens = *aux.OutputTokens
	}
	if u.TotalTokens == 0 && (u.PromptTokens > 0 || u.CompletionTokens > 0) {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	if aux.CacheCreationInputTokens != nil {
		u.CacheCreationInputTokens = *aux.CacheCreationInputTokens
		u.CacheCreationInputTokensPresent = true
	}
	if aux.CacheCreation != nil {
		u.CacheCreation5mInputTokens = aux.CacheCreation.Ephemeral5m
		u.CacheCreation1hInputTokens = aux.CacheCreation.Ephemeral1h
		// If the upstream only sent the per-TTL split (no flat total), derive the total
		// so downstream metrics/billing stay consistent.
		if !u.CacheCreationInputTokensPresent {
			u.CacheCreationInputTokens = aux.CacheCreation.Ephemeral5m + aux.CacheCreation.Ephemeral1h
			u.CacheCreationInputTokensPresent = true
		}
	}
	if u.PromptTokensDetails == nil {
		u.PromptTokensDetails = aux.InputTokensDetails
	} else if aux.InputTokensDetails != nil && u.PromptTokensDetails.CachedTokens == 0 {
		u.PromptTokensDetails.CachedTokens = aux.InputTokensDetails.CachedTokens
		if aux.InputTokensDetails.CachedTokensPresent {
			u.PromptTokensDetails.CachedTokensPresent = true
		}
	}
	cacheRead := int64(0)
	cacheReadSet := false
	if aux.CacheReadInputTokens != nil {
		cacheRead = *aux.CacheReadInputTokens
		cacheReadSet = true
	}
	topCachedPresent := aux.CachedTokens != nil || aux.PromptCacheHitTokens != nil
	if u.PromptTokensDetails == nil && (cacheRead > 0 || cacheReadSet) {
		u.PromptTokensDetails = &PromptTokensDetails{}
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens == 0 && (cacheRead > 0 || cacheReadSet) {
		u.PromptTokensDetails.CachedTokens = cacheRead
		if cacheReadSet {
			u.PromptTokensDetails.CachedTokensPresent = true
		}
	}
	if u.PromptTokensDetails == nil && (positiveInt64Ptr(aux.CachedTokens) > 0 || positiveInt64Ptr(aux.PromptCacheHitTokens) > 0 || topCachedPresent) {
		u.PromptTokensDetails = &PromptTokensDetails{}
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens == 0 {
		switch {
		case positiveInt64Ptr(aux.CachedTokens) > 0:
			u.PromptTokensDetails.CachedTokens = *aux.CachedTokens
			u.PromptTokensDetails.CachedTokensPresent = true
		case positiveInt64Ptr(aux.PromptCacheHitTokens) > 0:
			u.PromptTokensDetails.CachedTokens = *aux.PromptCacheHitTokens
			u.PromptTokensDetails.CachedTokensPresent = true
		case aux.CachedTokens != nil:
			u.PromptTokensDetails.CachedTokensPresent = true
		case aux.PromptCacheHitTokens != nil:
			u.PromptTokensDetails.CachedTokensPresent = true
		}
	}
	if cacheReadSet || cacheRead > 0 || positiveInt64Ptr(aux.CachedTokens) > 0 || positiveInt64Ptr(aux.PromptCacheHitTokens) > 0 ||
		topCachedPresent || (u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokensPresent) {
		u.CacheReadInputTokensPresent = true
	}
	if cacheRead > 0 || u.CacheCreationInputTokens > 0 {
		u.SeparateCacheInputTokens = u.CacheTokensExceedPrompt()
	}
	if u.CompletionTokensDetails == nil {
		u.CompletionTokensDetails = aux.OutputTokensDetails
	} else if !u.CompletionTokensDetails.HasReasoningTokens() && aux.OutputTokensDetails.HasReasoningTokens() {
		u.CompletionTokensDetails.ReasoningTokens = aux.OutputTokensDetails.ReasoningTokens
		u.CompletionTokensDetails.ReasoningTokensPresent = true
	}
	return nil
}

// CacheTokensExceedPrompt reports whether the cache buckets cannot fit in the reported prompt.
func (u *Usage) CacheTokensExceedPrompt() bool {
	var hit int64
	if u.PromptTokensDetails != nil {
		hit = max(0, u.PromptTokensDetails.CachedTokens)
	}
	return hit > u.PromptTokens || u.CacheCreationInputTokens > u.PromptTokens-hit
}

func positiveInt64Ptr(v *int64) int64 {
	if v == nil || *v <= 0 {
		return 0
	}
	return *v
}

func (u *Usage) GetCompletionTokens() *int64 {
	if u == nil {
		return nil
	}

	return &u.CompletionTokens
}

func (u *Usage) GetPromptTokens() *int64 {
	if u == nil {
		return nil
	}

	return &u.PromptTokens
}

// CompletionTokensDetails Breakdown of tokens used in a completion.
type CompletionTokensDetails struct {
	ReasoningTokensPresent   bool  `json:"-"`
	AudioTokens              int64 `json:"audio_tokens"`
	ReasoningTokens          int64 `json:"reasoning_tokens"`
	AcceptedPredictionTokens int64 `json:"accepted_prediction_tokens"`
	RejectedPredictionTokens int64 `json:"rejected_prediction_tokens"`
}

func (d *CompletionTokensDetails) UnmarshalJSON(data []byte) error {
	type alias CompletionTokensDetails
	var wire struct {
		alias
		Reasoning *int64 `json:"reasoning_tokens"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*d = CompletionTokensDetails(wire.alias)
	if wire.Reasoning != nil {
		d.ReasoningTokens = *wire.Reasoning
		d.ReasoningTokensPresent = true
	}
	return nil
}

// HasReasoningTokens includes positive counts populated directly by native adapters.
func (d *CompletionTokensDetails) HasReasoningTokens() bool {
	return d != nil && (d.ReasoningTokensPresent || d.ReasoningTokens > 0)
}

// PromptTokensDetails Breakdown of tokens used in the prompt.
type PromptTokensDetails struct {
	AudioTokens  int64 `json:"audio_tokens"`
	CachedTokens int64 `json:"cached_tokens"`

	// CachedTokensPresent distinguishes an explicit cached_tokens:0 from an
	// absent key (for example a details block that only carries audio_tokens).
	CachedTokensPresent bool `json:"-"`
}

func (d *PromptTokensDetails) UnmarshalJSON(data []byte) error {
	type alias PromptTokensDetails
	var wire struct {
		alias
		CachedTokens *int64 `json:"cached_tokens"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*d = PromptTokensDetails(wire.alias)
	if wire.CachedTokens != nil {
		d.CachedTokens = *wire.CachedTokens
		d.CachedTokensPresent = true
	}
	return nil
}

// CachedTokensExplicit reports whether a cached-token count was actually
// reported (a positive count or an explicit key, including zero), as opposed
// to a details object that only carried unrelated fields such as audio_tokens.
func (d *PromptTokensDetails) CachedTokensExplicit() bool {
	return d != nil && (d.CachedTokensPresent || d.CachedTokens != 0)
}

// ClientRequestError is a deterministic local request rejection raised by an
// outbound adapter before any upstream dispatch (for example a forbidden
// sampling field under a newer Anthropic Messages contract). The relay maps it
// to its status/code/message and treats it as terminal with zero dispatch.
type ClientRequestError struct {
	StatusCode int
	Type       string
	Code       string
	Message    string
}

func (e *ClientRequestError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return "invalid request"
}

// ResponseError represents an error response.
type ResponseError struct {
	StatusCode int         `json:"-"`
	Detail     ErrorDetail `json:"error"`
}

func (e ResponseError) Error() string {
	sb := strings.Builder{}
	if e.StatusCode != 0 {
		sb.WriteString(fmt.Sprintf("Request failed: %s, ", http.StatusText(e.StatusCode)))
	}

	if e.Detail.Message != "" {
		sb.WriteString("error: ")
		sb.WriteString(e.Detail.Message)
	}

	if e.Detail.Code != "" {
		sb.WriteString(", code: ")
		sb.WriteString(e.Detail.Code)
	}

	if e.Detail.Type != "" {
		sb.WriteString(", type: ")
		sb.WriteString(e.Detail.Type)
	}

	if e.Detail.RequestID != "" {
		sb.WriteString(", request_id: ")
		sb.WriteString(e.Detail.RequestID)
	}

	return sb.String()
}

// ErrorDetail represents error details.
type ErrorDetail struct {
	Code      string `json:"code,omitempty"`
	Message   string `json:"message"`
	Type      string `json:"type"`
	Param     string `json:"param,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// ModalityTokenCount Represents token counting info for a single modality.
type ModalityTokenCount struct {
	Modality string `json:"modality,omitempty"`
	// Number of tokens.
	TokenCount int64 `json:"token_count,omitempty"`
}
