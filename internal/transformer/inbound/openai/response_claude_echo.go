package openai

import (
	"encoding/json"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// reasoningSigClaudeEchoPrefix marks a bare Claude thinking.signature that this
// Responses writer hands to a Responses client as reasoning.encrypted_content. It
// follows the model package's provider-tag convention (a NUL-prefixed marker that
// cannot occur in a real base64 signature), so a marked value can never be mistaken
// for a provider ciphertext: on the way back in,
// encryptedContentReasoningSignature strips the marker and the Anthropic outbound
// replays the bare signature. Every unmarked blob is treated as an OpenAI
// ciphertext on ingress, so this marker is the only way a Claude signature survives
// a Claude -> Responses -> Claude round trip.
const reasoningSigClaudeEchoPrefix = "\x00rs-claude:"

// claudeEchoReasoningSignature decodes a Claude-echo-marked encrypted_content.
func claudeEchoReasoningSignature(value string) (string, bool) {
	if !strings.HasPrefix(value, reasoningSigClaudeEchoPrefix) {
		return "", false
	}
	return strings.TrimPrefix(value, reasoningSigClaudeEchoPrefix), true
}

// withClaudeEchoReasoningSignature returns item with its bare reasoning signature
// marked for the client. A non-reasoning item, an item without a signature, and a
// value that already carries a provider tag or the echo marker are returned as-is.
// The caller passes a copy, so the live item is never mutated.
func withClaudeEchoReasoningSignature(item ResponsesItem) ResponsesItem {
	if item.Type != "reasoning" || item.EncryptedContent == nil {
		return item
	}
	value := *item.EncryptedContent
	if strings.TrimSpace(value) == "" {
		return item
	}
	if strings.HasPrefix(value, reasoningSigClaudeEchoPrefix) || model.HasProviderReasoningTag(&value) {
		return item
	}
	marked := reasoningSigClaudeEchoPrefix + value
	item.EncryptedContent = &marked
	return item
}

// MarshalJSON emits the response with Claude thinking signatures marked (see
// reasoningSigClaudeEchoPrefix) so a client's replay can be identified. Only the
// reasoning items' copies are rewritten: every other field and item keeps its exact
// value and the receiver itself is never mutated, so the stored/aggregated response
// is unaffected by serialization.
func (r ResponsesResponse) MarshalJSON() ([]byte, error) {
	type alias ResponsesResponse
	wire := alias(r)
	if len(r.Output) > 0 {
		items := make([]ResponsesItem, len(r.Output))
		for index := range r.Output {
			items[index] = withClaudeEchoReasoningSignature(r.Output[index])
		}
		wire.Output = items
	}
	return json.Marshal(wire)
}

// MarshalJSON marks the event's own output item the same way. A nested response
// (response.completed / response.created) serializes through
// ResponsesResponse.MarshalJSON by itself, and each item is rewritten on a copy, so
// every reasoning item carries the marker exactly once.
func (e ResponsesStreamEvent) MarshalJSON() ([]byte, error) {
	type alias ResponsesStreamEvent
	wire := alias(e)
	if e.Item != nil {
		item := withClaudeEchoReasoningSignature(*e.Item)
		wire.Item = &item
	}
	return json.Marshal(wire)
}
