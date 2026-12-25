package openai

import (
	"sort"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func (i *ResponseInbound) closeReasoningItem() [][]byte {
	if i.reasoningItemID == "" {
		return nil
	}

	var events [][]byte
	itemID := i.reasoningItemID
	outputIdx := i.reasoningOutputIdx
	fullReasoning := i.accumulatedReasoning.String()

	// Emit reasoning_summary_text.done
	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:         "response.reasoning_summary_text.done",
		ItemID:       &itemID,
		OutputIndex:  lo.ToPtr(outputIdx),
		SummaryIndex: lo.ToPtr(0),
		Text:         fullReasoning,
	}))

	// Emit reasoning_summary_part.done
	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:         "response.reasoning_summary_part.done",
		ItemID:       &itemID,
		OutputIndex:  lo.ToPtr(outputIdx),
		SummaryIndex: lo.ToPtr(0),
		Part:         &ResponsesContentPart{Type: "summary_text", Text: &fullReasoning},
	}))

	// Emit output_item.done
	item := ResponsesItem{
		ID:   itemID,
		Type: "reasoning",
		Summary: []ResponsesReasoningSummary{{
			Type: "summary_text",
			Text: fullReasoning,
		}},
	}
	// Round-trip claude's captured signature as reasoning.encrypted_content so the codex client
	// can replay it next turn. enqueueEvent also copies this item into response.completed.output.
	if i.reasoningSignature != "" {
		item.EncryptedContent = lo.ToPtr(i.reasoningSignature)
	}

	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.done",
		OutputIndex: lo.ToPtr(outputIdx),
		Item:        &item,
	}))

	// Clear the slot so the next contiguous thinking run opens a fresh reasoning
	// item with its own id + signature.
	i.reasoningItemID = ""
	i.accumulatedReasoning.Reset()
	i.reasoningSignature = ""

	return events
}

func (i *ResponseInbound) closeMessageItem() [][]byte {
	if i.messageItemID == "" {
		return nil
	}

	var events [][]byte
	itemID := i.messageItemID
	outputIdx := i.messageOutputIdx

	// Close content part first (references the still-open message item id).
	events = append(events, i.closeContentPart()...)

	fullText := i.accumulatedText.String()

	// Emit output_item.done
	item := ResponsesItem{
		ID:     itemID,
		Type:   "message",
		Status: lo.ToPtr("completed"),
		Role:   "assistant",
		Content: &ResponsesInput{
			Items: []ResponsesItem{{
				Type: "output_text",
				Text: &fullText,
			}},
		},
		Phase: i.messagePhase,
	}
	if len(i.messageAnnotations) > 0 {
		item.Content.Items[0].Annotations = lo.ToPtr(append([]ResponsesAnnotation(nil), i.messageAnnotations...))
	}

	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.done",
		OutputIndex: lo.ToPtr(outputIdx),
		Item:        &item,
	}))

	// Clear the slot so a later contiguous text run opens a fresh message item and
	// never inherits this item's upstream id.
	i.messageItemID = ""
	i.messageUpstreamID = ""
	i.messageOpenUpstreamID = ""
	i.messageAnnotations = nil
	i.messageAnnotationIndex = 0
	i.accumulatedText.Reset()

	return events
}

func (i *ResponseInbound) closeContentPart() [][]byte {
	if !i.contentPartOpen {
		return nil
	}

	var events [][]byte
	i.contentPartOpen = false
	itemID := i.messageItemID
	outputIdx := i.messageOutputIdx
	fullText := i.accumulatedText.String()

	// Emit output_text.done
	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:         "response.output_text.done",
		ItemID:       &itemID,
		OutputIndex:  lo.ToPtr(outputIdx),
		ContentIndex: lo.ToPtr(0),
		Text:         fullText,
	}))

	// Emit content_part.done
	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:         "response.content_part.done",
		ItemID:       &itemID,
		OutputIndex:  lo.ToPtr(outputIdx),
		ContentIndex: lo.ToPtr(0),
		Part: &ResponsesContentPart{
			Type:        "output_text",
			Text:        lo.ToPtr(fullText),
			Annotations: i.messageAnnotations,
		},
	}))

	return events
}

// closeAllOpenItems finalizes every still-open slot at the stream boundary
// (finish_reason and [DONE]): the sequential reasoning/message lane first, then
// every open tool item in deterministic ascending index order — map iteration is
// random and would scramble the parallel tool_call ordering in the terminal
// response.completed.output. Idempotent: each close guards on its slot, so calling
// it again after the finish path already ran is a no-op.
func (i *ResponseInbound) closeAllOpenItems() [][]byte {
	var events [][]byte

	// Drain any withheld GLM inline markup first: its recovered tool calls must be
	// announced before the tool items below are finalized, and any unterminated
	// markup must still reach the client rather than being swallowed.
	events = append(events, i.flushPendingGLMInlineToolCallText()...)
	if i.messageAnnotationIndex < len(i.messageAnnotations) {
		events = append(events, i.handleAnnotations(nil)...)
	}

	events = append(events, i.closeReasoningItem()...)
	events = append(events, i.closeMessageItem()...)

	toolCallIndexes := make([]int, 0, len(i.toolCalls))
	for idx := range i.toolCalls {
		toolCallIndexes = append(toolCallIndexes, idx)
	}
	sort.Ints(toolCallIndexes)
	for _, idx := range toolCallIndexes {
		events = append(events, i.closeToolItem(idx)...)
	}

	return events
}

// closeToolItem finalizes one open tool call item. The output item id is the
// streaming lifecycle handle (toolCallItemID); call_id is the semantic pairing key
// (toolCalls[idx].ID) — the two are emitted as distinct fields so a late upstream id
// reaches the client as call_id without ever changing the announced item id.
func (i *ResponseInbound) closeToolItem(idx int) [][]byte {
	if _, ok := i.toolCalls[idx]; !ok {
		return nil
	}

	// Force-announce a tool call whose output_item.added was deferred because the
	// upstream streamed the id first and the name never arrived: emit it now (with
	// the empty name the upstream left us) so closeToolItem has an item to finalize
	// and the codex client pairs the call_id on next turn. Mirrors sub2api's
	// announceChatToolItem force=true fallback in closeChatToolItems.
	if !i.toolCallItemStarted[idx] {
		events := i.announceToolItem(idx)
		i.toolCallItemStarted[idx] = true
		tc := i.toolCalls[idx]
		if tc.Function.Arguments != "" {
			event := &ResponsesStreamEvent{
				Type:         "response.function_call_arguments.delta",
				ItemID:       lo.ToPtr(i.toolCallItemID[idx]),
				OutputIndex:  lo.ToPtr(i.toolCallOutputIndex[idx]),
				ContentIndex: lo.ToPtr(0),
				Delta:        tc.Function.Arguments,
			}
			if tc.Type == model.ToolCallTypeCustom {
				event.Type = "response.custom_tool_call_input.delta"
				event.ContentIndex = nil
			}
			events = append(events, i.enqueueEvent(event))
		}
		return append(events, i.finalizeToolItem(idx)...)
	}

	return i.finalizeToolItem(idx)
}

// finalizeToolItem emits the terminal *.done events for a tool call whose
// output_item.added has already been announced. It is the original tail of
// closeToolItem, factored out so the deferred-announcement fallback can reuse it.
func (i *ResponseInbound) finalizeToolItem(idx int) [][]byte {
	if !i.toolCallItemStarted[idx] {
		return nil
	}

	var events [][]byte
	tc := i.toolCalls[idx]
	itemID := i.toolCallItemID[idx]
	outputIdx := i.toolCallOutputIndex[idx]

	if tc.Type == model.ToolCallTypeCustom {
		// Custom (freeform) tool call: terminate with custom_tool_call_input.done +
		// a custom_tool_call output item whose `input` holds the full freeform
		// payload, so the codex client sees exactly the custom-tool shape it
		// registered.
		input := tc.Function.Arguments
		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.custom_tool_call_input.done",
			ItemID:      &itemID,
			OutputIndex: lo.ToPtr(outputIdx),
			CallID:      tc.ID,
			Name:        tc.Function.Name,
			Input:       input,
		}))

		item := ResponsesItem{
			ID:        itemID,
			Type:      "custom_tool_call",
			Status:    lo.ToPtr("completed"),
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Namespace: tc.Function.Namespace,
			Input:     &input,
		}

		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.done",
			OutputIndex: lo.ToPtr(outputIdx),
			Item:        &item,
		}))

		i.toolCallItemStarted[idx] = false
		// Drop the slot entirely so a second closeAllOpenItems pass (finish_reason +
		// re-enter closeToolItem, mistake the still-present
		// slot for a deferred-announce fallback, and re-emit output_item.added against
		// an already-finalized item. Same fix as the function_call tail above.
		if i.finalizedToolIndexes == nil {
			i.finalizedToolIndexes = make(map[int]bool)
		}
		i.finalizedToolIndexes[idx] = true
		delete(i.toolCalls, idx)
		return events
	}

	if tc.Type == model.ToolCallTypeMCP {
		// MCP tool call: same JSON-arguments shape as a function_call (CallID / Name /
		// Arguments), but item.type MUST be "mcp_tool_call" so the codex / cursor
		// client routes the call to its MCP handler instead of treating it as a generic
		// function_call. Per the spec the streaming delta event name can stay
		// "response.function_call_arguments.delta" — only item.type must be mcp_tool_call.
		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.function_call_arguments.done",
			ItemID:      &itemID,
			OutputIndex: lo.ToPtr(outputIdx),
			CallID:      tc.ID,
			Name:        tc.Function.Name,
			Arguments:   normalizeToolArguments(tc.Function.Arguments),
		}))

		mcpItem := ResponsesItem{
			ID:        itemID,
			Type:      "mcp_tool_call",
			Status:    lo.ToPtr("completed"),
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Arguments: lo.ToPtr(normalizeToolArguments(tc.Function.Arguments)),
		}

		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.done",
			OutputIndex: lo.ToPtr(outputIdx),
			Item:        &mcpItem,
		}))

		i.toolCallItemStarted[idx] = false
		if i.finalizedToolIndexes == nil {
			i.finalizedToolIndexes = make(map[int]bool)
		}
		i.finalizedToolIndexes[idx] = true
		delete(i.toolCalls, idx)
		return events
	}

	// Emit function_call_arguments.done. Empty upstream arguments are normalized to
	// "{}" so the codex client's json.Unmarshal never fails (mirrors sub2api).
	// Carry Name + CallID so SDK clients (cursor / Cherry Studio) that read the
	// function name from the done event - not just from output_item.added - can
	// route the call without a second lookup. Mirrors sub2api closeChatToolItems.
	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.function_call_arguments.done",
		ItemID:      &itemID,
		OutputIndex: lo.ToPtr(outputIdx),
		CallID:      tc.ID,
		Name:        tc.Function.Name,
		Arguments:   normalizeToolArguments(tc.Function.Arguments),
	}))

	// Emit output_item.done
	item := ResponsesItem{
		ID:        itemID,
		Type:      "function_call",
		Status:    lo.ToPtr("completed"),
		CallID:    tc.ID,
		Name:      tc.Function.Name,
		Namespace: tc.Function.Namespace,
		Arguments: lo.ToPtr(normalizeToolArguments(tc.Function.Arguments)),
	}

	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.done",
		OutputIndex: lo.ToPtr(outputIdx),
		Item:        &item,
	}))

	i.toolCallItemStarted[idx] = false
	// Drop the slot entirely so a second closeAllOpenItems pass (finish_reason +
	// [DONE] both run it) cannot re-enter closeToolItem, mistake the still-present
	// slot for a deferred-announce fallback, and re-emit output_item.added against an
	// already-finalized item ("re-opens already-finalized item"). Mirrors sub2api's
	// finalize-once contract.
	if i.finalizedToolIndexes == nil {
		i.finalizedToolIndexes = make(map[int]bool)
	}
	i.finalizedToolIndexes[idx] = true
	delete(i.toolCalls, idx)
	return events
}

// announceToolItem emits response.output_item.added for a tool call slot, using the
// current toolCalls[idx].Function.Name (which may have been backfilled from a later
// frame). It is the single place that constructs an in-progress Responses item for a
// tool call, used both by the eager path (name arrived in the first chunk) and by
// the deferred path (name arrived in a later chunk, replayed after announcement).
func (i *ResponseInbound) announceToolItem(toolCallIndex int) [][]byte {
	if _, ok := i.toolCalls[toolCallIndex]; !ok {
		return nil
	}
	tc := i.toolCalls[toolCallIndex]
	itemID := i.toolCallItemID[toolCallIndex]
	outputIdx := i.toolCallOutputIndex[toolCallIndex]

	var item *ResponsesItem
	switch tc.Type {
	case model.ToolCallTypeCustom:
		item = &ResponsesItem{
			ID:        itemID,
			Type:      "custom_tool_call",
			Status:    lo.ToPtr("in_progress"),
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Namespace: tc.Function.Namespace,
			Input:     lo.ToPtr(""),
		}
	case model.ToolCallTypeMCP:
		// An MCP tool call shares the function_call item shape (call_id / name /
		// arguments as a JSON string); only item.type differs. The codex / cursor
		// client routes the call by item.type to its MCP handler instead of treating
		// it as a generic function_call. Same explicit empty "arguments" pattern as a
		// function_call in-progress added event — real value streams via *.delta and
		// finalizes on *.done.
		item = &ResponsesItem{
			ID:        itemID,
			Type:      "mcp_tool_call",
			Status:    lo.ToPtr("in_progress"),
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Arguments: lo.ToPtr(""),
		}
	default:
		// arguments is an explicit empty string on the in-progress added event — the
		// genuine OpenAI Responses shape (sub2api emits it too). The real value is
		// streamed via *.delta and finalized on *.done.
		item = &ResponsesItem{
			ID:        itemID,
			Type:      "function_call",
			Status:    lo.ToPtr("in_progress"),
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Namespace: tc.Function.Namespace,
			Arguments: lo.ToPtr(""),
		}
	}
	return [][]byte{i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.added",
		OutputIndex: lo.ToPtr(outputIdx),
		Item:        item,
	})}
}
