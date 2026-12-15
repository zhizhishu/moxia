package openai

import (
	"encoding/json"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func (o *ResponseOutbound) terminalOutputChoice(response *ResponsesResponse) *model.Choice {
	if response == nil || len(response.Output) == 0 {
		return nil
	}
	converted := convertToLLMResponseFromResponses(response)
	if converted == nil || len(converted.Choices) == 0 || converted.Choices[0].Message == nil {
		return nil
	}
	message := cloneTerminalOutputMessage(converted.Choices[0].Message)
	if o.hasTextStream {
		message.Content = model.MessageContent{}
	}
	if o.hasReasoningStream {
		message.ReasoningContent = nil
	}
	if o.hasReasoningSignatureStream {
		message.ReasoningSignature = nil
	}
	if o.hasAnnotationsStream || o.skipResponseMetadata {
		message.ResponsesAnnotations = nil
	}
	if o.skipResponseMetadata {
		message.ResponsesWebSearchItems = nil
	} else if o.hasWebSearchStream && len(message.ResponsesWebSearchItems) > 0 {
		o.keepUnfinishedSearches(response.Output, message)
	}
	message.ToolCalls = o.terminalToolCallDeltas(response.Output)
	if terminalOutputMessageIsEmpty(message) {
		return nil
	}
	return &model.Choice{Index: 0, Message: message}
}

func (o *ResponseOutbound) terminalToolCallDeltas(outputItems []ResponsesItem) []model.ToolCall {
	toolCalls := make([]model.ToolCall, 0)
	for outputIndex, outputItem := range outputItems {
		if !isResponsesToolCallItemType(outputItem.Type) {
			continue
		}
		isCustom := isResponsesCustomToolCallItemType(outputItem.Type)
		if isCustom {
			o.toolCallIsCustomByOutputIndex[outputIndex] = true
		}
		callID := outputItem.CallID
		if callID == "" {
			callID = outputItem.ID
		}
		name := responsesToolCallName(&outputItem)
		fullArguments := outputItem.Arguments
		if isCustom {
			fullArguments = outputItem.Input
		}
		previousArguments := o.toolCallArgsByOutputIndex[outputIndex]
		argumentsDelta := ""
		switch {
		case strings.HasPrefix(fullArguments, previousArguments):
			argumentsDelta = fullArguments[len(previousArguments):]
		case fullArguments != previousArguments:
			argumentsDelta = fullArguments
		}
		wasPreviouslyEmitted := o.toolCallIDByOutputIndex[outputIndex] != "" ||
			o.toolCallNameEmittedByOutputIndex[outputIndex] ||
			previousArguments != ""
		emittedName := o.emitToolCallName(outputIndex, name)
		if wasPreviouslyEmitted && emittedName == "" && argumentsDelta == "" {
			continue
		}
		o.toolCallIDByOutputIndex[outputIndex] = callID
		o.toolCallNameByOutputIndex[outputIndex] = name
		o.toolCallArgsByOutputIndex[outputIndex] = fullArguments
		toolCalls = append(toolCalls, model.ToolCall{
			Index: o.toolCallIndex(outputIndex),
			ID:    callID,
			Type:  o.toolCallType(outputIndex),
			Function: model.FunctionCall{
				Name:      emittedName,
				Arguments: argumentsDelta,
			},
		})
	}
	return toolCalls
}

func cloneTerminalOutputMessage(message *model.Message) *model.Message {
	if message == nil {
		return nil
	}
	clone := *message
	clone.ToolCalls = append([]model.ToolCall(nil), message.ToolCalls...)
	clone.ResponsesAnnotations = append([]json.RawMessage(nil), message.ResponsesAnnotations...)
	clone.ResponsesWebSearchItems = append([]json.RawMessage(nil), message.ResponsesWebSearchItems...)
	clone.Content.MultipleContent = append([]model.MessageContentPart(nil), message.Content.MultipleContent...)
	return &clone
}

func terminalOutputMessageIsEmpty(message *model.Message) bool {
	if message == nil {
		return true
	}
	return message.Content.Content == nil &&
		len(message.Content.MultipleContent) == 0 &&
		message.ReasoningContent == nil &&
		message.ReasoningSignature == nil &&
		len(message.ResponsesAnnotations) == 0 &&
		len(message.ResponsesWebSearchItems) == 0 &&
		len(message.ToolCalls) == 0
}

// Responses numbers every output item; Chat numbers only tool calls.
func (o *ResponseOutbound) toolCallIndex(raw int) int {
	if slot, ok := o.toolCallSlotByOutputIndex[raw]; ok {
		return slot
	}
	slot := len(o.toolCallSlotByOutputIndex)
	o.toolCallSlotByOutputIndex[raw] = slot
	return slot
}

func (o *ResponseOutbound) ensureToolCallState() {
	if o.toolCallSlotByOutputIndex == nil {
		o.toolCallSlotByOutputIndex = make(map[int]int)
	}
	if o.toolCallIDByOutputIndex == nil {
		o.toolCallIDByOutputIndex = make(map[int]string)
	}
	if o.toolCallNameByOutputIndex == nil {
		o.toolCallNameByOutputIndex = make(map[int]string)
	}
	if o.toolCallNameEmittedByOutputIndex == nil {
		o.toolCallNameEmittedByOutputIndex = make(map[int]bool)
	}
	if o.toolCallArgsByOutputIndex == nil {
		o.toolCallArgsByOutputIndex = make(map[int]string)
	}
	if o.toolCallIsCustomByOutputIndex == nil {
		o.toolCallIsCustomByOutputIndex = make(map[int]bool)
	}
}

// toolCallType reports the model.ToolCall.Type to emit for a given output index:
// "custom" for a Responses custom_tool_call, "function" otherwise. Keeping this
// in one place means every emitted chunk for the same output index agrees.
func (o *ResponseOutbound) toolCallType(outputIndex int) string {
	if o.toolCallIsCustomByOutputIndex[outputIndex] {
		return model.ToolCallTypeCustom
	}
	return "function"
}

// emitToolCallName returns the tool call name only the first time it is emitted
// for a given output index, and an empty string on every subsequent call.
//
// Upstream Responses streams repeat the full function name on every
// response.function_call_arguments.delta event (and again on output_item.done).
// Forwarding that verbatim makes downstream chat-style aggregators — which do
// `name += delta.Name` — duplicate the name once per streamed chunk, so a long
// argument payload (more chunks) yields more copies. The genuine OpenAI Chat
// Completions streaming shape carries the tool name only on the first tool_call
// delta, arguments incrementally afterwards; we mirror that shape here.
func (o *ResponseOutbound) emitToolCallName(outputIndex int, name string) string {
	if name == "" || o.toolCallNameEmittedByOutputIndex[outputIndex] {
		return ""
	}
	o.toolCallNameEmittedByOutputIndex[outputIndex] = true
	return name
}
