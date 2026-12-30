package openai

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

type ResponsesReasoning struct {
	Effort  string `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Context carries reasoning.context. The upstream rejects any request that
	// sends X-OpenAI-Internal-Codex-Responses-Lite: true without context="all_turns"
	// (400: `requires reasoning.context to be all_turns`). oct synthesizes that header
	// itself for every codex outbound, so the paired field is filled in by the codex
	// shaper (ensureCodexReasoningContext) rather than here — leaving non-codex
	// Responses channels byte-for-byte unchanged.
	Context string `json:"context,omitempty"`
	// MaxTokens carries reasoning.max_tokens. The inbound Responses transformer
	// has always stored this into ReasoningBudget, but this struct had no such
	// field, so a same-protocol Responses round trip silently dropped the
	// caller's explicit reasoning budget. omitempty keeps the key absent for
	// clients that never send it — including the real Codex CLI, so the codex
	// fingerprint is unchanged.
	MaxTokens *int64 `json:"max_tokens,omitempty"`
}

// ResponsesResponse represents the OpenAI Responses API response format.
type ResponsesResponse struct {
	Object            string          `json:"object"`
	ID                string          `json:"id"`
	Model             string          `json:"model"`
	CreatedAt         int64           `json:"created_at"`
	Output            []ResponsesItem `json:"output"`
	Status            *string         `json:"status,omitempty"`
	Usage             *ResponsesUsage `json:"usage,omitempty"`
	Error             *ResponsesError `json:"error,omitempty"`
	ServiceTier       string          `json:"service_tier,omitempty"`
	SystemFingerprint string          `json:"system_fingerprint,omitempty"`
}

// UnmarshalJSON accepts both integer and floating-point created_at timestamps
// (e.g. api.meta.ai emits "created_at": 1797074104.0 in Responses SSE events).
func (r *ResponsesResponse) UnmarshalJSON(data []byte) error {
	type responsesResponseAlias ResponsesResponse
	var aux struct {
		responsesResponseAlias
		CreatedAt json.RawMessage `json:"created_at"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*r = ResponsesResponse(aux.responsesResponseAlias)
	raw := bytes.TrimSpace(aux.CreatedAt)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		r.CreatedAt = n
		return nil
	}
	if f, err := strconv.ParseFloat(string(raw), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		r.CreatedAt = int64(f)
		return nil
	}
	return json.Unmarshal(raw, &r.CreatedAt)
}

type ResponsesUsage struct {
	InputTokens       int64 `json:"input_tokens"`
	InputTokenDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
		AudioTokens  int64 `json:"audio_tokens,omitempty"`
	} `json:"input_tokens_details"`
	OutputTokens       int64 `json:"output_tokens"`
	OutputTokenDetails struct {
		ReasoningTokens          int64 `json:"reasoning_tokens"`
		AudioTokens              int64 `json:"audio_tokens,omitempty"`
		AcceptedPredictionTokens int64 `json:"accepted_prediction_tokens,omitempty"`
		RejectedPredictionTokens int64 `json:"rejected_prediction_tokens,omitempty"`
	} `json:"output_tokens_details"`
	ReasoningTokensPresent bool `json:"-"`
	OutputZeroReported     bool `json:"-"`
	// InputTokensPresent / CachedTokensPresent / CacheReadInputTokensPresent /
	// CacheCreationInputTokensPresent distinguish an explicitly reported zero
	// from an omitted field. Null is treated as omitted, matching live usage
	// normalization for output_tokens.
	InputTokensPresent              bool  `json:"-"`
	CachedTokensPresent             bool  `json:"-"`
	CacheReadInputTokensPresent     bool  `json:"-"`
	CacheCreationInputTokensPresent bool  `json:"-"`
	TotalTokens                     int64 `json:"total_tokens"`
	CacheCreationInputTokens        int64 `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens            int64 `json:"cache_read_input_tokens,omitempty"`

	cacheWrite *model.OpenAICacheWrite
}

type ResponsesError struct {
	Code    ResponsesErrorCode `json:"code"`
	Type    string             `json:"type,omitempty"`
	Message string             `json:"message"`
}

// ResponsesErrorCode accepts both the OpenAI-style string codes and numeric
// status-like codes emitted by some compatible gateways. A strict int here
// makes the whole stream fail before the "response.failed" event can be
// converted into a normal error finish chunk.
type ResponsesErrorCode string

func (c *ResponsesErrorCode) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*c = ""
		return nil
	}

	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*c = ResponsesErrorCode(s)
		return nil
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var n json.Number
	if err := decoder.Decode(&n); err == nil {
		*c = ResponsesErrorCode(n.String())
		return nil
	}

	*c = ResponsesErrorCode(string(data))
	return nil
}

type ResponsesStreamEvent struct {
	Type           string             `json:"type"`
	SequenceNumber int                `json:"sequence_number"`
	Response       *ResponsesResponse `json:"response,omitempty"`
	Usage          *ResponsesUsage    `json:"usage,omitempty"`
	OutputIndex    int                `json:"output_index"`
	// OutputIndexPresent distinguishes a real output_index:0 from an omitted
	// field. Missing index must never be treated as slot 0.
	OutputIndexPresent bool           `json:"-"`
	Item               *ResponsesItem `json:"item,omitempty"`
	ItemID             *string        `json:"item_id,omitempty"`
	ContentIndex       *int           `json:"content_index,omitempty"`
	Delta              string         `json:"delta,omitempty"`
	Text               string         `json:"text,omitempty"`
	Name               string         `json:"name,omitempty"`
	CallID             string         `json:"call_id,omitempty"`
	Arguments          string         `json:"arguments,omitempty"`
	// Input carries the top-level `input` of a
	// response.custom_tool_call_input.done event (the full freeform tool input).
	// It is a plain JSON string, so unlike Arguments/Delta it needs no
	// object-or-string tolerance in UnmarshalJSON.
	Input        string             `json:"input,omitempty"`
	SummaryIndex *int               `json:"summary_index,omitempty"`
	Code         ResponsesErrorCode `json:"code,omitempty"`
	Message      string             `json:"message,omitempty"`

	Annotation      json.RawMessage `json:"annotation,omitempty"`
	AnnotationIndex *int            `json:"annotation_index,omitempty"`
}

// UnmarshalJSON tolerates upstreams that send the top-level `arguments`/`delta`
// of a stream event as a JSON object/array instead of a stringified JSON. The
// nested `item` is decoded through ResponsesItem.UnmarshalJSON automatically.
func (e *ResponsesStreamEvent) UnmarshalJSON(data []byte) error {
	type responsesStreamEventAlias ResponsesStreamEvent
	var aux struct {
		responsesStreamEventAlias
		Arguments   json.RawMessage `json:"arguments,omitempty"`
		Delta       json.RawMessage `json:"delta,omitempty"`
		OutputIndex json.RawMessage `json:"output_index"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*e = ResponsesStreamEvent(aux.responsesStreamEventAlias)
	e.OutputIndex = 0
	e.OutputIndexPresent = false
	if raw := bytes.TrimSpace(aux.OutputIndex); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		var idx int
		if err := json.Unmarshal(raw, &idx); err != nil {
			return err
		}
		e.OutputIndex = idx
		e.OutputIndexPresent = true
	}
	args, err := decodeFlexibleJSONString(aux.Arguments)
	if err != nil {
		return err
	}
	e.Arguments = args
	delta, err := decodeFlexibleJSONString(aux.Delta)
	if err != nil {
		return err
	}
	e.Delta = delta
	return nil
}

func (u *ResponsesUsage) UnmarshalJSON(data []byte) error {
	type responsesUsageAlias ResponsesUsage
	type tokenDetails struct {
		CachedTokens *int64 `json:"cached_tokens"`
		AudioTokens  *int64 `json:"audio_tokens"`
	}
	type outputTokenDetails struct {
		ReasoningTokens          *int64 `json:"reasoning_tokens"`
		AudioTokens              *int64 `json:"audio_tokens"`
		AcceptedPredictionTokens *int64 `json:"accepted_prediction_tokens"`
		RejectedPredictionTokens *int64 `json:"rejected_prediction_tokens"`
	}
	var aux struct {
		responsesUsageAlias
		OutputDetails            *model.CompletionTokensDetails `json:"output_tokens_details"`
		PromptTokens             *int64                         `json:"prompt_tokens"`
		CompletionTokens         *int64                         `json:"completion_tokens"`
		OutputTokens             *int64                         `json:"output_tokens"`
		PromptTokensDetails      *tokenDetails                  `json:"prompt_tokens_details"`
		CompletionTokensDetails  *outputTokenDetails            `json:"completion_tokens_details"`
		CachedTokens             *int64                         `json:"cached_tokens"`
		PromptCacheHitTokens     *int64                         `json:"prompt_cache_hit_tokens"`
		CacheCreationInputTokens *int64                         `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     *int64                         `json:"cache_read_input_tokens"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	*u = ResponsesUsage(aux.responsesUsageAlias)
	u.cacheWrite = model.ParseOpenAICacheWrite(data)
	if aux.OutputTokens != nil {
		u.OutputTokens = *aux.OutputTokens
	}
	u.OutputZeroReported = (aux.OutputTokens != nil && *aux.OutputTokens == 0) ||
		(aux.CompletionTokens != nil && *aux.CompletionTokens == 0)
	if d := aux.OutputDetails; d != nil {
		u.OutputTokenDetails.ReasoningTokens = d.ReasoningTokens
		u.OutputTokenDetails.AudioTokens = d.AudioTokens
		u.OutputTokenDetails.AcceptedPredictionTokens = d.AcceptedPredictionTokens
		u.OutputTokenDetails.RejectedPredictionTokens = d.RejectedPredictionTokens
		u.ReasoningTokensPresent = d.HasReasoningTokens()
	}
	if u.InputTokens == 0 && aux.PromptTokens != nil {
		u.InputTokens = *aux.PromptTokens
	}
	if u.OutputTokens == 0 && aux.CompletionTokens != nil {
		u.OutputTokens = *aux.CompletionTokens
	}
	if u.TotalTokens == 0 && (u.InputTokens > 0 || u.OutputTokens > 0) {
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if aux.CacheCreationInputTokens != nil && *aux.CacheCreationInputTokens > 0 {
		u.CacheCreationInputTokens = *aux.CacheCreationInputTokens
	}
	if aux.CacheReadInputTokens != nil && *aux.CacheReadInputTokens > 0 {
		u.CacheReadInputTokens = *aux.CacheReadInputTokens
		if u.InputTokenDetails.CachedTokens == 0 {
			u.InputTokenDetails.CachedTokens = *aux.CacheReadInputTokens
		}
	}
	if aux.PromptTokensDetails != nil {
		if u.InputTokenDetails.CachedTokens == 0 && aux.PromptTokensDetails.CachedTokens != nil {
			u.InputTokenDetails.CachedTokens = *aux.PromptTokensDetails.CachedTokens
		}
		if u.InputTokenDetails.AudioTokens == 0 && aux.PromptTokensDetails.AudioTokens != nil {
			u.InputTokenDetails.AudioTokens = *aux.PromptTokensDetails.AudioTokens
		}
	}
	if u.InputTokenDetails.CachedTokens == 0 {
		switch {
		case aux.CachedTokens != nil && *aux.CachedTokens > 0:
			u.InputTokenDetails.CachedTokens = *aux.CachedTokens
		case aux.PromptCacheHitTokens != nil && *aux.PromptCacheHitTokens > 0:
			u.InputTokenDetails.CachedTokens = *aux.PromptCacheHitTokens
		}
	}
	if aux.CompletionTokensDetails != nil {
		if !u.ReasoningTokensPresent && aux.CompletionTokensDetails.ReasoningTokens != nil {
			u.ReasoningTokensPresent = true
			u.OutputTokenDetails.ReasoningTokens = *aux.CompletionTokensDetails.ReasoningTokens
		}
		if u.OutputTokenDetails.AudioTokens == 0 && aux.CompletionTokensDetails.AudioTokens != nil {
			u.OutputTokenDetails.AudioTokens = *aux.CompletionTokensDetails.AudioTokens
		}
		if u.OutputTokenDetails.AcceptedPredictionTokens == 0 && aux.CompletionTokensDetails.AcceptedPredictionTokens != nil {
			u.OutputTokenDetails.AcceptedPredictionTokens = *aux.CompletionTokensDetails.AcceptedPredictionTokens
		}
		if u.OutputTokenDetails.RejectedPredictionTokens == 0 && aux.CompletionTokensDetails.RejectedPredictionTokens != nil {
			u.OutputTokenDetails.RejectedPredictionTokens = *aux.CompletionTokensDetails.RejectedPredictionTokens
		}
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) == nil {
		present := func(key string) bool {
			v, ok := raw[key]
			if !ok {
				return false
			}
			trimmed := bytes.TrimSpace(v)
			return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
		}
		nestedPresent := func(parent, key string) bool {
			parentRaw, ok := raw[parent]
			if !ok {
				return false
			}
			var nested map[string]json.RawMessage
			if json.Unmarshal(parentRaw, &nested) != nil {
				return false
			}
			v, ok := nested[key]
			if !ok {
				return false
			}
			trimmed := bytes.TrimSpace(v)
			return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
		}
		u.InputTokensPresent = present("input_tokens") || present("prompt_tokens")
		cachedPresent := nestedPresent("input_tokens_details", "cached_tokens") ||
			nestedPresent("prompt_tokens_details", "cached_tokens") ||
			present("cached_tokens") || present("prompt_cache_hit_tokens") ||
			present("cache_read_input_tokens")
		u.CachedTokensPresent = cachedPresent
		u.CacheReadInputTokensPresent = cachedPresent
		u.CacheCreationInputTokensPresent = present("cache_creation_input_tokens")
	}
	return nil
}
