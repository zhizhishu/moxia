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
	return o.finishTerminalOutputChoice(response, converted)
}

func (o *ResponseOutbound) finishTerminalOutputChoice(response *ResponsesResponse, converted *model.InternalLLMResponse) *model.Choice {
	if converted == nil || len(converted.Choices) == 0 || converted.Choices[0].Message == nil {
		return nil
	}
	message := cloneTerminalOutputMessage(converted.Choices[0].Message)
	undeliveredText, slotUndelivered := o.terminalMessageDelivery(response)
	if o.hasTextStream {
		message.Content = model.MessageContent{}
		if undeliveredText != "" && !outboundSlotsContainCompaction(message.ResponsesOutputSlots) {
			text := undeliveredText
			message.Content.Content = &text
		}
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
		message.ResponsesCompactionItems = nil
		message.ResponsesCompactionItemSlots = nil
	} else {
		if o.hasWebSearchStream && len(message.ResponsesWebSearchItems) > 0 {
			o.keepUnfinishedSearches(response.Output, message)
		}
		if len(message.ResponsesCompactionItems) > 0 {
			o.keepUnfinishedCompactions(response.Output, message)
		}
	}
	message.ToolCalls = o.terminalToolCallDeltas(response.Output)
	if terminalOutputMessageIsEmpty(message) && !terminalSlotsHaveUndelivered(slotUndelivered) {
		return nil
	}
	return &model.Choice{Index: 0, Message: message}
}

func (o *ResponseOutbound) terminalToolCallDeltas(outputItems []ResponsesItem) []model.ToolCall {
	o.ensureToolCallState()
	toolCalls := make([]model.ToolCall, 0)
	for _, outputItem := range outputItems {
		if !isResponsesToolCallItemType(outputItem.Type) {
			continue
		}
		outputIndex, matched := o.streamOutputIndexForTerminalTool(outputItem)
		if !matched {
			outputIndex = o.allocateUnstreamedOutputIndex()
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
		namespace := strings.TrimSpace(outputItem.Namespace)
		emittedNamespace := ""
		if namespace != "" && o.toolCallNamespaceByOutputIndex[outputIndex] != namespace {
			emittedNamespace = namespace
			o.toolCallNamespaceByOutputIndex[outputIndex] = namespace
		}
		if wasPreviouslyEmitted && emittedName == "" && argumentsDelta == "" && emittedNamespace == "" {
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
				Namespace: emittedNamespace,
				Arguments: argumentsDelta,
			},
		})
	}
	return toolCalls
}

// recordToolCallStreamIdentity maps a streamed tool item's own id and call_id
// to the streaming output_index. The terminal snapshot is matched by these
// identities because its output array may omit or prepend items that never
// streamed, shifting positional indexes.
func (o *ResponseOutbound) recordToolCallStreamIdentity(item *ResponsesItem, outputIndex int) {
	if item == nil {
		return
	}
	if id := strings.TrimSpace(item.ID); id != "" {
		o.toolCallOutputIndexByItemID[id] = outputIndex
	}
	callID := strings.TrimSpace(item.CallID)
	if callID == "" {
		callID = strings.TrimSpace(item.ID)
	}
	if callID != "" {
		o.toolCallOutputIndexByCallID[callID] = outputIndex
	}
}

func (o *ResponseOutbound) streamOutputIndexForTerminalTool(item ResponsesItem) (int, bool) {
	if id := strings.TrimSpace(item.ID); id != "" {
		if outputIndex, ok := o.toolCallOutputIndexByItemID[id]; ok {
			return outputIndex, true
		}
	}
	callID := strings.TrimSpace(item.CallID)
	if callID == "" {
		callID = strings.TrimSpace(item.ID)
	}
	if callID != "" {
		if outputIndex, ok := o.toolCallOutputIndexByCallID[callID]; ok {
			return outputIndex, true
		}
	}
	return 0, false
}

// noteStreamEventOutputIndex records every streaming output_index except the
// top-level response lifecycle events that do not carry one.
func (o *ResponseOutbound) noteStreamEventOutputIndex(event *ResponsesStreamEvent) {
	if event == nil {
		return
	}
	switch event.Type {
	case "", "response.created", "response.in_progress", "response.completed", "response.done", "response.incomplete", "response.failed", "error":
		return
	}
	o.noteStreamingOutputIndex(event.OutputIndex)
}

func (o *ResponseOutbound) noteStreamingOutputIndex(outputIndex int) {
	if !o.hasStreamingOutputIndex || outputIndex > o.maxStreamingOutputIndex {
		o.maxStreamingOutputIndex = outputIndex
		o.hasStreamingOutputIndex = true
	}
}

// allocateUnstreamedOutputIndex gives a snapshot-only tool item a fresh index
// above every streaming output_index seen so far, so it can never collide with
// an already-streamed item's state.
func (o *ResponseOutbound) allocateUnstreamedOutputIndex() int {
	if !o.hasStreamingOutputIndex {
		o.hasStreamingOutputIndex = true
		o.maxStreamingOutputIndex = 0
		return 0
	}
	o.maxStreamingOutputIndex++
	return o.maxStreamingOutputIndex
}

func cloneTerminalOutputMessage(message *model.Message) *model.Message {
	if message == nil {
		return nil
	}
	clone := *message
	clone.ToolCalls = append([]model.ToolCall(nil), message.ToolCalls...)
	clone.ResponsesAnnotations = append([]json.RawMessage(nil), message.ResponsesAnnotations...)
	clone.ResponsesWebSearchItems = append([]json.RawMessage(nil), message.ResponsesWebSearchItems...)
	clone.ResponsesCompactionItems = append([]json.RawMessage(nil), message.ResponsesCompactionItems...)
	clone.ResponsesCompactionItemSlots = append([]model.ResponsesCompactionSlot(nil), message.ResponsesCompactionItemSlots...)
	clone.ResponsesOutputSlots = append([]model.ResponsesOutputSlot(nil), message.ResponsesOutputSlots...)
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
		len(message.ResponsesCompactionItems) == 0 &&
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
	if o.toolCallNamespaceByOutputIndex == nil {
		o.toolCallNamespaceByOutputIndex = make(map[int]string)
	}
	if o.toolCallArgsByOutputIndex == nil {
		o.toolCallArgsByOutputIndex = make(map[int]string)
	}
	if o.toolCallOutputIndexByItemID == nil {
		o.toolCallOutputIndexByItemID = make(map[string]int)
	}
	if o.toolCallOutputIndexByCallID == nil {
		o.toolCallOutputIndexByCallID = make(map[string]int)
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
