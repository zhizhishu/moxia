package openai

import (
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// encryptedContentReasoningSignature maps a Responses reasoning item's
// encrypted_content onto Message.ReasoningSignature, the single field four
// protocols share (see internal/transformer/model/reasoning_signature.go):
//
//   - our own Claude echo marker (see response_claude_echo.go) -> the bare
//     thinking.signature the Anthropic outbound replays. Only a plain bare payload
//     under the marker is accepted, so a crafted marker wrapping a foreign tag can
//     never masquerade as a bare signature.
//   - a known provider tag (Gemini thoughtSignature, Anthropic redacted_thinking,
//     OpenAI encrypted_content) -> byte-for-byte unchanged, never tagged twice.
//   - every other non-empty blob -> OpenAI-tagged. Nothing else is provable, and a
//     bare value here would be handed to the Anthropic outbound as thinking.signature
//     (Anthropic verifies that signature and rejects the turn) or to Gemini as a
//     foreign blob that only reaches its bypass sentinel, never as that provider's own
//     signature.
//
// Detection uses the exact prefix on the exact bytes: values are never trimmed or
// re-wrapped, and only an all-whitespace value counts as absent.
func encryptedContentReasoningSignature(encrypted *string) string {
	if encrypted == nil {
		return ""
	}
	value := *encrypted
	if strings.TrimSpace(value) == "" {
		return ""
	}
	if bare, ok := claudeEchoReasoningSignature(value); ok && isBareReasoningSignature(bare) {
		return bare
	}
	if model.HasProviderReasoningTag(&value) {
		return value
	}
	return model.TagOpenAIEncryptedContent(value)
}

// isBareReasoningSignature reports whether value is a plain signature: non-empty and
// carrying neither a provider tag nor an echo marker.
func isBareReasoningSignature(value string) bool {
	return strings.TrimSpace(value) != "" &&
		!model.HasProviderReasoningTag(&value) &&
		!strings.HasPrefix(value, reasoningSigClaudeEchoPrefix)
}
