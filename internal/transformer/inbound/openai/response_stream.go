package openai

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func (i *ResponseInbound) TransformStream(ctx context.Context, stream *model.InternalLLMResponse) ([]byte, error) {
	// Handle [DONE] marker
	if stream.Object == "[DONE]" {
		events := i.completeResponseEvents()
		events = append(events, []byte("data: [DONE]\n\n"))
		return bytesJoin(events), nil
	}

	// Upgrade deprecated Chat function_call on every choice before storage so
	// multi-choice aggregation cannot lose legacy tool calls that the SSE
	// path (choice 0 only) never emits as lifecycle events.
	for choiceIndex := range stream.Choices {
		choice := &stream.Choices[choiceIndex]
		i.normalizeLegacyFunctionCallForResponses(choice.Delta, choice.Index)
		i.normalizeLegacyFunctionCallForResponses(choice.Message, choice.Index)
	}

	// Store the normalized chunk for aggregation
	i.streamChunks = append(i.streamChunks, stream)

	var events [][]byte

	// Initialize tool call tracking maps if needed
	if i.toolCalls == nil {
		i.toolCalls = make(map[int]*model.ToolCall)
		i.toolCallItemStarted = make(map[int]bool)
		i.toolCallItemID = make(map[int]string)
		i.toolCallOutputIndex = make(map[int]int)
		i.toolCallArgs = make(map[int]*strings.Builder)
		i.completedItems = make(map[int]ResponsesItem)
	}

	// Update metadata from chunk
	if i.responseID == "" && stream.ID != "" {
		i.responseID = stream.ID
	}
	if i.responseID == "" {
		i.responseID = generateResponseID()
	}
	if i.model == "" && stream.Model != "" {
		i.model = stream.Model
	}
	if i.createdAt == 0 && stream.Created != 0 {
		i.createdAt = stream.Created
	}
	if stream.Usage != nil {
		i.usage = stream.Usage
	}

	// Generate response.created event if first chunk
	if !i.hasResponseCreated {
		i.hasResponseCreated = true

		response := &ResponsesResponse{
			Object:    "response",
			ID:        i.responseID,
			Model:     i.model,
			CreatedAt: i.createdAt,
			Status:    lo.ToPtr("in_progress"),
			Output:    []ResponsesItem{},
		}

		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:     "response.created",
			Response: response,
		}))

		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:     "response.in_progress",
			Response: response,
		}))
	}

	// Process choices
	if len(stream.Choices) > 0 {
		choice := stream.Choices[0]

		// An upstream that stamps finish_reason on every chunk keeps sending real
		// content after the first "finish". Such content rides along in the SAME
		// chunk as the finish marker, so it is still part of the run and must be
		// forwarded. A fragment that arrives in a LATER chunk with no finish marker
		// of its own is a stray leftover past a genuine finish boundary and stays
		// blocked, which is what keeps orphaned tool fragments out.
		chunkCarriesContent := chunkCarriesGeneratedContent(choice)
		rollingFinishChunk := choice.FinishReason != nil && chunkCarriesContent && stream.Usage != nil
		contentIsStillInsideRun := !i.hasFinished ||
			(chunkCarriesContent && choice.FinishReason != nil)

		// Record if generated delta arrives strictly after finish_reason was already
		// established in an earlier chunk.
		if rollingFinishChunk || (i.hasFinished && chunkCarriesContent) {
			i.sawContentAfterFinish = true
		}

		if !i.responseCompleted {
			// Carry the upstream message item's own id onto the client-facing message
			// item, so oct echoes the upstream's id rather than minting a short one. It
			// arrives on the message item's output_item.added, i.e. before any text
			// delta, so emitTextContent can open the item with it.
			if choice.Delta != nil && choice.Delta.ResponsesItemID != nil {
				if id := strings.TrimSpace(*choice.Delta.ResponsesItemID); id != "" {
					if i.messageItemID != "" {
						// A citation can identify a new message before its first text.
						if i.messageUpstreamID != "" && id != i.messageItemID &&
							(len(choice.Delta.ResponsesAnnotations) > 0 || len(i.messageAnnotations) > 0 || len(i.webSearchAnnounced) > 0) {
							events = append(events, i.closeMessageItem()...)
							i.messagePhase = nil
							i.messageUpstreamID = id
						}
						// Otherwise keep the open item's id frozen; a terminal snapshot's
						// message id must not re-key an already-open message.
					} else {
						i.messageUpstreamID = id
					}
				}
			}
			// Carry a message item's `phase` (e.g. "commentary") from the upstream
			// chunk onto the open client-facing message item.
			if choice.Delta != nil && choice.Delta.ResponsesPhase != nil {
				i.messagePhase = choice.Delta.ResponsesPhase
			}
			if choice.Delta != nil && responsesOutputSlotsContainCompaction(choice.Delta.ResponsesOutputSlots) {
				// A terminal Responses snapshot that carries compaction items must be
				// rebuilt item-by-item from its source slots so message boundaries
				// around [A, compaction, B] survive into the client SSE stream.
				events = append(events, i.handleCompactionSnapshotSlots(choice.Delta, contentIsStillInsideRun)...)
			} else {
				// Handle reasoning content delta.
				if choice.Delta != nil && contentIsStillInsideRun {
					if reasoning := choice.Delta.GetReasoningContent(); reasoning != "" {
						events = append(events, i.handleReasoningContent(lo.ToPtr(reasoning))...)
					}
					if i.reasoningItemID != "" && choice.Delta.ReasoningSignature != nil && *choice.Delta.ReasoningSignature != "" {
						i.reasoningSignature = *choice.Delta.ReasoningSignature
					}
				}

				if delta := choice.Delta; delta != nil && contentIsStillInsideRun &&
					(len(delta.ResponsesWebSearchEvents) > 0 || len(delta.ResponsesWebSearchItems) > 0) {
					events = append(events, i.handleWebSearchEvents(delta.ResponsesWebSearchEvents, delta.ResponsesWebSearchItems)...)
				}

				// Handle text content delta: always process text delta before closing items, and allow trailing text fragments
				if choice.Delta != nil && choice.Delta.Content.Content != nil && *choice.Delta.Content.Content != "" {
					events = append(events, i.handleTextContent(choice.Delta.Content.Content)...)
				}

				if delta := choice.Delta; delta != nil &&
					(len(delta.ResponsesAnnotations) > 0 || i.messageAnnotationIndex < len(i.messageAnnotations)) {
					events = append(events, i.handleAnnotations(delta.ResponsesAnnotations)...)
				}

				// Handle image content delta produced by canonical Images API bridging.
				if choice.Delta != nil && len(choice.Delta.Content.MultipleContent) > 0 && contentIsStillInsideRun {
					events = append(events, i.handleImageContent(choice.Delta.Content.MultipleContent)...)
				}

				if delta := choice.Delta; delta != nil && contentIsStillInsideRun &&
					(len(delta.ResponsesCompactionEvents) > 0 || len(delta.ResponsesCompactionItems) > 0) {
					events = append(events, i.handleCompactionEventsWithSlots(delta.ResponsesCompactionEvents, delta.ResponsesCompactionItems, delta.ResponsesCompactionItemSlots)...)
				}

				// Handle tool calls: only while the run is still open. A stray fragment
				// arriving after a genuine finish boundary would otherwise re-open a tool
				// item that nothing ever finalizes.
				if choice.Delta != nil && len(choice.Delta.ToolCalls) > 0 && contentIsStillInsideRun {
					events = append(events, i.handleToolCalls(choice.Delta.ToolCalls)...)
				}
			}
		}

		// Handle finish reason: close open items at the finish boundary.
		if choice.FinishReason != nil && !i.hasFinished {
			i.hasFinished = true
			i.finishReason = strings.TrimSpace(*choice.FinishReason)
			if !rollingFinishChunk {
				events = append(events, i.closeAllOpenItems()...)
			}
		}
	}

	// Handle final usage chunk and complete response.
	//
	// Withheld while sawContentAfterFinish is set: on upstreams that stamp every
	// chunk with finish_reason plus a rolling usage block, completing here would mark
	// the response done on the first fragment, and the `!i.responseCompleted` guard
	// above would then discard every later chunk. Those streams are finalized from
	// completeResponseEvents when the transport actually ends.
	if stream.Usage != nil && i.hasFinished && !i.responseCompleted && !i.sawContentAfterFinish {
		i.responseCompleted = true
		i.usage = stream.Usage

		status, eventType := i.terminalStatusAndEvent()
		response := &ResponsesResponse{
			Object:    "response",
			ID:        i.responseID,
			Model:     i.model,
			CreatedAt: i.createdAt,
			Status:    &status,
			Output:    i.finalOutputItems(),
			Usage:     convertUsageToResponses(i.usage),
		}

		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:     eventType,
			Response: response,
		}))
	}

	if len(events) == 0 {
		return nil, nil
	}

	// Join events
	result := make([]byte, 0)
	for _, event := range events {
		if event != nil {
			result = append(result, event...)
		}
	}

	return result, nil
}

// normalizeLegacyFunctionCallForResponses upgrades the deprecated Chat
// function_call field only at the Responses compatibility boundary. Chat
// clients continue to receive the upstream shape unchanged, while Cursor and
// other Responses clients get the function_call lifecycle events they expect.
func (i *ResponseInbound) normalizeLegacyFunctionCallForResponses(message *model.Message, choiceIndex int) {
	if message == nil {
		return
	}
	// Native tool_calls win for this choice for the rest of the stream. Mark
	// before looking at function_call so a same-chunk modern+legacy pair still
	// keeps the modern tool and strips the deprecated field.
	if len(message.ToolCalls) > 0 {
		if i.modernToolCallSeenByChoice == nil {
			i.modernToolCallSeenByChoice = make(map[int]bool)
		}
		i.modernToolCallSeenByChoice[choiceIndex] = true
	}
	if message.FunctionCall == nil {
		return
	}
	if len(message.ToolCalls) > 0 || i.modernToolCallSeenByChoice[choiceIndex] {
		// Modern tools already present (this chunk or an earlier one): drop the
		// deprecated field without synthesizing a competing index-0 tool call.
		message.FunctionCall = nil
		return
	}
	// Pure legacy stream (possibly multi-chunk argument fragments): upgrade in
	// place and reuse one synthesized call_id for the whole choice.
	if i.legacyFunctionCallIDByChoice == nil {
		i.legacyFunctionCallIDByChoice = make(map[int]string)
	}
	callID := i.legacyFunctionCallIDByChoice[choiceIndex]
	if callID == "" {
		callID = generateToolCallID()
		i.legacyFunctionCallIDByChoice[choiceIndex] = callID
	}
	message.ToolCalls = []model.ToolCall{{
		Index: 0,
		ID:    callID,
		Type:  "function",
		Function: model.FunctionCall{
			Name:      message.FunctionCall.Name,
			Arguments: message.FunctionCall.Arguments,
		},
	}}
	message.FunctionCall = nil
}

// chunkCarriesGeneratedContent reports whether a streamed choice carries any model
// output — text, reasoning, image parts, or tool call fragments.
//
// It exists to tell two upstream shapes apart that are otherwise identical at the
// finish boundary:
//
//   - A well-behaved upstream sends its finish_reason on a terminal chunk whose delta
//     is empty. That chunk genuinely ends the response and open items close there.
//   - Some upstreams (the antigravity-backed gemini-3.7-flash channel is the one that
//     surfaced this) stamp finish_reason="stop" and a rolling usage block on EVERY
//     chunk, including the first one that also carries real text. Closing the response
//     on that chunk truncates the answer to its first fragment.
//
// Content riding along with the finish marker means the run has not necessarily ended,
// so finalization is deferred to the real end of transport.
func chunkCarriesGeneratedContent(choice model.Choice) bool {
	delta := choice.Delta
	if delta == nil {
		return false
	}
	if delta.Content.Content != nil && *delta.Content.Content != "" {
		return true
	}
	if len(delta.Content.MultipleContent) > 0 {
		return true
	}
	if len(delta.ToolCalls) > 0 {
		return true
	}
	if delta.GetReasoningContent() != "" {
		return true
	}
	return false
}

func (i *ResponseInbound) completeResponseEvents() [][]byte {
	if i.responseCompleted || !i.hasResponseCreated {
		return nil
	}

	i.responseCompleted = true
	events := i.closeAllOpenItems()

	status, eventType := i.terminalStatusAndEvent()
	response := &ResponsesResponse{
		Object:    "response",
		ID:        i.responseID,
		Model:     i.model,
		CreatedAt: i.createdAt,
		Status:    &status,
		Output:    i.finalOutputItems(),
		Usage:     convertUsageToResponses(i.completionUsage()),
	}

	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:     eventType,
		Response: response,
	}))

	return events
}

// finalOutputItems returns the finalized output items for the terminal
// response.completed event in output_index order, or an empty (non-nil) slice so
// it serializes as [] not null when there is genuinely no output. Items are keyed
// by output_index because they no longer finalize in index order (a message can
// close at the finish boundary after a later reasoning item already closed).
func (i *ResponseInbound) finalOutputItems() []ResponsesItem {
	if len(i.completedItems) == 0 {
		return []ResponsesItem{}
	}
	indexes := make([]int, 0, len(i.completedItems))
	for idx := range i.completedItems {
		indexes = append(indexes, idx)
	}
	sort.Ints(indexes)
	items := make([]ResponsesItem, 0, len(indexes))
	for _, idx := range indexes {
		items = append(items, i.completedItems[idx])
	}
	return items
}

func (i *ResponseInbound) terminalStatusAndEvent() (string, string) {
	switch strings.TrimSpace(i.finishReason) {
	case "length":
		return "incomplete", "response.incomplete"
	case "error":
		return "failed", "response.failed"
	default:
		return "completed", "response.completed"
	}
}

func (i *ResponseInbound) completionUsage() *model.Usage {
	if i.usage != nil {
		return i.usage
	}
	return &model.Usage{}
}

func bytesJoin(parts [][]byte) []byte {
	result := make([]byte, 0)
	for _, part := range parts {
		if len(part) > 0 {
			result = append(result, part...)
		}
	}
	return result
}

func (i *ResponseInbound) enqueueEvent(ev *ResponsesStreamEvent) []byte {
	ev.SequenceNumber = i.sequenceNumber
	i.sequenceNumber++

	// Single choke point: every finalized output item (message/reasoning/function_call
	// /image) flows through a response.output_item.done event. Capture it keyed by its
	// output_index so the terminal response.completed carries the full output array (in
	// index order) instead of []. Without this, a client that reconstructs the result
	// from response.completed.output sees no function_calls and stops after the first
	// tool call.
	if ev.Type == "response.output_item.done" && ev.Item != nil && ev.OutputIndex != nil {
		if i.completedItems == nil {
			i.completedItems = make(map[int]ResponsesItem)
		}
		i.completedItems[*ev.OutputIndex] = *ev.Item
	}

	data, err := json.Marshal(ev)
	if err != nil {
		return nil
	}

	return formatSSEData(data)
}
