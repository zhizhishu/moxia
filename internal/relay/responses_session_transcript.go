package relay

import (
	"strings"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

const (
	maxResponsesSessionTranscriptMessages = 80
	maxResponsesSessionTranscriptChars    = 120000
)

func trimResponsesSessionTranscript(messages []transformerModel.Message) []transformerModel.Message {
	if len(messages) == 0 {
		return nil
	}
	out := make([]transformerModel.Message, 0, len(messages))
	for _, msg := range messages {
		role := strings.TrimSpace(msg.Role)
		if role == "" || strings.EqualFold(role, "system") || strings.EqualFold(role, "developer") {
			continue
		}
		if messageHasNoReplayableContent(msg) {
			continue
		}
		out = append(out, msg)
	}
	for len(out) > maxResponsesSessionTranscriptMessages {
		out = out[1:]
	}
	for transcriptCharLen(out) > maxResponsesSessionTranscriptChars && len(out) > 1 {
		out = out[1:]
	}
	return out
}

func messageHasNoReplayableContent(msg transformerModel.Message) bool {
	if strings.TrimSpace(messageTextContent(msg.Content)) != "" {
		return false
	}
	if msg.ReasoningContent != nil && strings.TrimSpace(*msg.ReasoningContent) != "" {
		return false
	}
	return len(msg.ToolCalls) == 0 && msg.ToolCallID == nil
}

func transcriptCharLen(messages []transformerModel.Message) int {
	total := 0
	for _, msg := range messages {
		total += len(messageTextContent(msg.Content))
		for _, tc := range msg.ToolCalls {
			total += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
		if msg.ToolCallID != nil {
			total += len(*msg.ToolCallID)
		}
	}
	return total
}

func cloneResponsesSessionMessages(messages []transformerModel.Message) []transformerModel.Message {
	if len(messages) == 0 {
		return nil
	}
	out := make([]transformerModel.Message, len(messages))
	for i := range messages {
		out[i] = cloneResponseSessionMessage(messages[i])
	}
	return out
}

func cloneResponseSessionMessage(msg transformerModel.Message) transformerModel.Message {
	clone := msg
	clone.Content = cloneResponseSessionMessageContent(msg.Content)
	clone.ToolCalls = append([]transformerModel.ToolCall(nil), msg.ToolCalls...)
	if msg.ToolCallID != nil {
		value := *msg.ToolCallID
		clone.ToolCallID = &value
	}
	if msg.ReasoningSignature != nil {
		value := *msg.ReasoningSignature
		clone.ReasoningSignature = &value
	}
	if msg.ReasoningContent != nil {
		value := *msg.ReasoningContent
		clone.ReasoningContent = &value
	}
	return clone
}

func cloneResponseSessionMessageContent(content transformerModel.MessageContent) transformerModel.MessageContent {
	clone := content
	if content.Content != nil {
		value := *content.Content
		clone.Content = &value
	}
	clone.MultipleContent = append([]transformerModel.MessageContentPart(nil), content.MultipleContent...)
	for i := range clone.MultipleContent {
		if content.MultipleContent[i].Text != nil {
			value := *content.MultipleContent[i].Text
			clone.MultipleContent[i].Text = &value
		}
		if content.MultipleContent[i].ImageURL != nil {
			image := *content.MultipleContent[i].ImageURL
			if content.MultipleContent[i].ImageURL.Detail != nil {
				value := *content.MultipleContent[i].ImageURL.Detail
				image.Detail = &value
			}
			clone.MultipleContent[i].ImageURL = &image
		}
	}
	return clone
}
