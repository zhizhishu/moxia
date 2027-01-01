package assistant

import (
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"

	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// Unlike plain chat, a tool-capable turn requires an unambiguous, complete
// message (including the relay's stream aggregate). All terminal signals must agree.
func extractAgentTurn(resp *transformermodel.InternalLLMResponse) (string, *agentToolCall, error) {
	if err := checkAssistantResponse(resp); err != nil {
		return "", nil, err
	}
	if len(resp.Choices) != 1 || (resp.Object != "" && resp.Object != "chat.completion") {
		return "", nil, errReplyIncomplete
	}
	choice := resp.Choices[0]
	msg := choice.Message
	if choice.Index != 0 || choice.Delta != nil || msg == nil || msg.Role != "assistant" || msg.Refusal != "" {
		return "", nil, errReplyIncomplete
	}
	tool := len(msg.ToolCalls) != 0
	if err := checkAssistantStop(normalizedOptionalString(choice.FinishReason), tool); err != nil {
		return "", nil, err
	}
	if resp.AnthropicStopReasonPresent || resp.AnthropicStopReason != nil {
		if err := checkAssistantStop(normalizedOptionalString(resp.AnthropicStopReason), tool); err != nil {
			return "", nil, err
		}
	}
	if err := checkAgentMessage(msg); err != nil {
		return "", nil, err
	}
	text, _ := visibleAssistantText(msg)
	text = strings.TrimSpace(text)
	if !tool {
		if text == "" {
			return "", nil, errReplyEmpty
		}
		return text, nil, nil
	}
	call := msg.ToolCalls[0]
	if text != "" || call.Type != "function" || call.Index != 0 || call.ServerToolUse ||
		call.Function.Namespace != "" || !agentCallID.MatchString(call.ID) {
		return "", nil, errToolCallRejected
	}
	return "", &agentToolCall{ID: call.ID, Type: "function", Function: call.Function}, nil
}

// Check fragments as well as aggregates: some fields (e.g. function_call)
// are not retained when the Chat adapter merges deltas.
func checkAgentMessage(msg *transformermodel.Message) error {
	if len(msg.ToolCalls) > 1 || hasUnsupportedAssistantTool(msg) || len(msg.ResponsesImageItems) != 0 ||
		len(msg.Images) != 0 || msg.Audio != nil || len(msg.ResponsesCompactionItems) != 0 {
		return errToolCallRejected
	}
	for _, part := range msg.Content.MultipleContent {
		if (part.Type != "" && part.Type != "text" && part.Type != "output_text") ||
			part.ImageURL != nil || part.Audio != nil || part.File != nil || part.ResponsesImage != nil {
			return errToolCallRejected
		}
	}
	return nil
}

// Compare canonical JSON, but give the handler and Chat history the original
// argument string. UseNumber keeps distinct large integer IDs distinct.
func agentCallKey(fn transformermodel.FunctionCall) (string, bool) {
	if len(fn.Arguments) > maxAgentArgumentBytes || !utf8.ValidString(fn.Arguments) {
		return "", false
	}
	decoder := json.NewDecoder(strings.NewReader(fn.Arguments))
	decoder.UseNumber()
	value, ok := agentJSONValue(decoder, 0)
	if _, object := value.(map[string]any); !ok || !object {
		return "", false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "", false
	}
	canonical, err := json.Marshal(value)
	return fn.Name + ":" + string(canonical), err == nil
}

// Reject ambiguous duplicate keys (including escaped spellings) and excessive
// nesting instead of letting a permissive map decode silently drop arguments.
func agentJSONValue(decoder *json.Decoder, depth int) (any, bool) {
	if depth > 32 {
		return nil, false
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, false
	}
	switch token {
	case json.Delim('{'):
		object := make(map[string]any)
		for decoder.More() {
			key, err := decoder.Token()
			name, ok := key.(string)
			if _, duplicate := object[name]; err != nil || !ok || duplicate {
				return nil, false
			}
			value, ok := agentJSONValue(decoder, depth+1)
			if !ok {
				return nil, false
			}
			object[name] = value
		}
		end, err := decoder.Token()
		return object, err == nil && end == json.Delim('}')
	case json.Delim('['):
		array := make([]any, 0)
		for decoder.More() {
			value, ok := agentJSONValue(decoder, depth+1)
			if !ok {
				return nil, false
			}
			array = append(array, value)
		}
		end, err := decoder.Token()
		return array, err == nil && end == json.Delim(']')
	default:
		return token, true
	}
}
