package openai

import (
	"encoding/json"
	"net/url"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Meta's Responses API (api.meta.ai, Muse models) departs from OpenAI's in a few documented
// ways (dev.meta.ai/docs/reasoning, /docs/protocols/responses, /docs/tool-calling, checked
// 2026-12-12). Only requests bound for Meta are adjusted; every other upstream keeps its shape.

const metaEncryptedReasoningInclude = "reasoning.encrypted_content"

// IsMetaMuseResponsesTarget reports whether a Responses request goes to Meta: the api.meta.ai
// host, or a muse-* model (optionally vendor-prefixed, e.g. "meta/muse-spark-1.3").
func IsMetaMuseResponsesTarget(modelName, baseURL string) bool {
	if parsed, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && strings.EqualFold(parsed.Hostname(), "api.meta.ai") {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(modelName))
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return strings.HasPrefix(name, "muse-")
}

// applyMetaMuseResponsesCompat runs after ConvertToResponsesRequest, like applyGPT62ResponsesCompat.
func applyMetaMuseResponsesCompat(req *ResponsesRequest, rawFormat model.APIFormat, baseURL string) {
	if req == nil || !IsMetaMuseResponsesTarget(req.Model, baseURL) {
		return
	}
	// Muse models reject reasoning.effort "none" with HTTP 400; "minimal" is the lowest level.
	if req.Reasoning != nil && model.CanonicalEffort(req.Reasoning.Effort) == "none" {
		req.Reasoning.Effort = "minimal"
	}
	// logprobs are not supported on reasoning models (HTTP 400).
	req.Include = lo.Without(req.Include, "message.output_text.logprobs")
	// Only tool_choice "auto" is accepted (HTTP 400 otherwise); an absent tool_choice means auto.
	// When the caller explicitly disabled tools ("none"), drop tools too so disabling does not
	// silently become "auto".
	if req.ToolChoice != nil && !isAutoResponsesToolChoice(req.ToolChoice) {
		if isNoneResponsesToolChoice(req.ToolChoice) {
			req.Tools = nil
		}
		req.ToolChoice = nil
	}
	if rawFormat == model.APIFormatOpenAIResponse {
		// A native Responses client keeps its own summary, include, store and input.
		return
	}
	// A Chat/Anthropic/Gemini client cannot ask for a summary, and without one Meta streams no
	// reasoning text at all: the client would sit through a long silent gap.
	if req.Reasoning == nil {
		req.Reasoning = &ResponsesReasoning{}
	}
	if req.Reasoning.Summary == "" {
		req.Reasoning.Summary = "auto"
	}
	// reasoning.max_tokens (derived from an Anthropic thinking budget) is not a Meta field.
	req.Reasoning.MaxTokens = nil
	// Stateless encrypted replay is Meta's documented path for multi-turn tool loops.
	if req.Store == nil {
		req.Store = lo.ToPtr(false)
	}
	if !lo.Contains(req.Include, metaEncryptedReasoningInclude) {
		req.Include = append(req.Include, metaEncryptedReasoningInclude)
	}
	if len(req.Input.Raw) == 0 && len(req.Input.Items) > 0 {
		req.Input.Items = metaReplayableInputItems(req.Input.Items)
	}
}

func isAutoResponsesToolChoice(choice *ResponsesToolChoice) bool {
	return isResponsesToolChoiceMode(choice, "auto")
}

func isNoneResponsesToolChoice(choice *ResponsesToolChoice) bool {
	return isResponsesToolChoiceMode(choice, "none")
}

func isResponsesToolChoiceMode(choice *ResponsesToolChoice, want string) bool {
	if len(choice.Raw) > 0 {
		var mode string
		return json.Unmarshal(choice.Raw, &mode) == nil && mode == want
	}
	return choice.Mode != nil && *choice.Mode == want && choice.Type == nil && choice.Name == nil && choice.Function == nil
}

// metaReplayableInputItems drops input items Meta cannot replay. Meta replays reasoning only from
// encrypted_content and requires a summary on every replayed reasoning item, while dropping a
// reasoning item is allowed; an assistant message with nothing but blank text carries no content.
func metaReplayableInputItems(items []ResponsesItem) []ResponsesItem {
	kept := make([]ResponsesItem, 0, len(items))
	for _, item := range items {
		switch {
		case item.Type == "reasoning" && (item.EncryptedContent == nil || strings.TrimSpace(*item.EncryptedContent) == "" || len(item.Summary) == 0):
			continue
		case item.Type == "message" && item.Role == "assistant" && !hasResponsesText(item.Content):
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func hasResponsesText(content *ResponsesInput) bool {
	if content == nil {
		return false
	}
	if content.Text != nil && strings.TrimSpace(*content.Text) != "" {
		return true
	}
	for _, part := range content.Items {
		if part.Text != nil && strings.TrimSpace(*part.Text) != "" {
			return true
		}
	}
	return false
}
