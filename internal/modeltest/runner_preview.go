package modeltest

import (
	"strings"

	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
)

// parsedHasReasoningContent returns true when any choice in the response
// carries non-empty reasoning/thinking content, regardless of whether the
// regular text content is empty.
func parsedHasReasoningContent(response *transformermodel.InternalLLMResponse) bool {
	if response == nil {
		return false
	}
	for _, choice := range response.Choices {
		if choice.Message != nil && choice.Message.GetReasoningContent() != "" {
			return true
		}
		if choice.Delta != nil && choice.Delta.GetReasoningContent() != "" {
			return true
		}
	}
	return false
}

func responsePreview(response *transformermodel.InternalLLMResponse) string {
	if response == nil {
		return ""
	}
	for _, choice := range response.Choices {
		if choice.Message != nil {
			if text := messageText(choice.Message); text != "" {
				return trimPreview(text)
			}
		}
		if choice.Delta != nil {
			if text := messageText(choice.Delta); text != "" {
				return trimPreview(text)
			}
		}
	}
	return ""
}

func messageText(message *transformermodel.Message) string {
	if message == nil {
		return ""
	}
	if message.Content.Content != nil {
		return strings.TrimSpace(*message.Content.Content)
	}
	parts := make([]string, 0, len(message.Content.MultipleContent))
	for _, part := range message.Content.MultipleContent {
		if part.Type == "text" && part.Text != nil {
			parts = append(parts, *part.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, ""))
}

func trimPreview(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= 240 {
		return value
	}
	return value[:240] + "..."
}

// trimErrorText keeps far more than trimPreview's 240 chars: a truncated error is
// worse than useless when diagnosing a channel ("报错不全"). Success previews stay
// short (trimPreview); only the error-body summary uses this wider cap.
func trimErrorText(value string) string {
	value = strings.TrimSpace(value)
	const maxErrLen = 1500
	if len(value) <= maxErrLen {
		return value
	}
	return value[:maxErrLen] + "..."
}
