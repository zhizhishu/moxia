package openai

import (
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/utils/xurl"
)

func (i *ResponseInbound) handleReasoningContent(content *string) [][]byte {
	var events [][]byte

	// Open a fresh reasoning item for this contiguous thinking run if one is not
	// already open. A new run (after an intervening message/tool closed the previous
	// reasoning item) gets its OWN item id + output_index, so its deltas, its summary,
	// and its own thinking signature never bind to a sibling. Opening reasoning never
	// closes the message item or any tool item.
	if i.reasoningItemID == "" {
		i.reasoningItemID = generateReasoningItemID()
		i.reasoningOutputIdx = i.allocOutputIndex()
		itemID := i.reasoningItemID

		// encrypted_content is emitted as an explicit "" on the in-progress added
		// event (the signature arrives later via signature_delta and is surfaced on
		// output_item.done). A real OpenAI reasoning item and the reference relays
		// (CLIProxyAPI) always carry encrypted_content on the reasoning item; a codex
		// client uses it, together with the summary array, to register the item.
		item := &ResponsesItem{
			ID:               itemID,
			Type:             "reasoning",
			Status:           lo.ToPtr("in_progress"),
			Summary:          []ResponsesReasoningSummary{},
			EncryptedContent: lo.ToPtr(""),
		}

		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.added",
			OutputIndex: lo.ToPtr(i.reasoningOutputIdx),
			Item:        item,
		}))

		// Emit reasoning_summary_part.added (with an explicit empty text, matching the
		// genuine OpenAI shape and CLIProxyAPI, so the client opens summary part 0).
		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:         "response.reasoning_summary_part.added",
			ItemID:       &itemID,
			OutputIndex:  lo.ToPtr(i.reasoningOutputIdx),
			SummaryIndex: lo.ToPtr(0),
			Part:         &ResponsesContentPart{Type: "summary_text", Text: lo.ToPtr("")},
		}))
	}

	// Accumulate reasoning content
	i.accumulatedReasoning.WriteString(*content)

	// Emit reasoning_summary_text.delta
	itemID := i.reasoningItemID
	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:         "response.reasoning_summary_text.delta",
		ItemID:       &itemID,
		OutputIndex:  lo.ToPtr(i.reasoningOutputIdx),
		SummaryIndex: lo.ToPtr(0),
		Delta:        *content,
	}))

	return events
}

func (i *ResponseInbound) handleTextContent(content *string) [][]byte {
	// A GLM upstream may emit a tool call as literal markup inside this text. Buffer
	// the run until the markup closes, then replay it as a real function_call instead
	// of streaming tag soup to the client. Every other model keeps byte-for-byte
	// passthrough — the gate is the model name.
	if modelUsesGLMInlineToolCalls(i.model) {
		if flushed, handled := i.bufferGLMInlineToolCallText(*content); handled {
			return flushed
		}
	}

	return i.emitTextContent(*content)
}

// bufferGLMInlineToolCallText holds back a GLM text run that is turning into inline
// tool call markup, and replays it once the markup closes.
//
// Returns handled=true when the fragment was consumed by this path (either buffered
// with nothing to emit yet, or flushed as recovered tool calls plus cleaned text);
// handled=false means the fragment carries no markup and must follow the normal
// passthrough path. Buffering is required because the markup is split across stream
// chunks: emitting each fragment as it arrives would leak "<tool_" to the client and
// leave nothing to parse.
func (i *ResponseInbound) bufferGLMInlineToolCallText(content string) ([][]byte, bool) {
	if i.glmInlineBuffer.Len() == 0 && !glmInlineToolCallMarkerPresent(content) {
		return nil, false
	}

	i.glmInlineBuffer.WriteString(content)
	buffered := i.glmInlineBuffer.String()

	// Give up waiting once the withheld run grows past the ceiling: an upstream that
	// opened a marker and never closes it must not be allowed to starve the client of
	// output indefinitely. Release what we have as plain text.
	if i.glmInlineBuffer.Len() > maxGLMInlineBufferBytes && !glmInlineToolCallComplete(buffered) {
		i.glmInlineBuffer.Reset()
		return i.emitTextContent(buffered), true
	}

	// Keep waiting while the markup is still open: a half-received block cannot be
	// parsed, and its fragments must not reach the client.
	if !glmInlineToolCallComplete(buffered) {
		return nil, true
	}

	i.glmInlineBuffer.Reset()
	return i.flushGLMInlineToolCallText(buffered), true
}

// flushGLMInlineToolCallText converts a buffered run into the events it should have
// produced: the surviving prose as normal text deltas, then each recovered call as a
// real function_call item.
func (i *ResponseInbound) flushGLMInlineToolCallText(buffered string) [][]byte {
	recoveredToolCalls, cleanedText := parseGLMInlineToolCalls(buffered)

	var events [][]byte
	if cleanedText != "" {
		events = append(events, i.emitTextContent(cleanedText)...)
	}

	if len(recoveredToolCalls) == 0 {
		return events
	}

	// Route the recovered calls through handleToolCalls so they take the exact same
	// lifecycle as a native tool_call: item announcement, argument deltas and the
	// finish-boundary close all stay in one place.
	toolCalls := make([]model.ToolCall, 0, len(recoveredToolCalls))
	for _, recovered := range recoveredToolCalls {
		toolCalls = append(toolCalls, model.ToolCall{
			Index: i.nextGLMInlineToolCallIndex(),
			ID:    generateToolCallID(),
			Type:  "function",
			Function: model.FunctionCall{
				Name:      recovered.Name,
				Arguments: recovered.Arguments,
			},
		})
	}

	return append(events, i.handleToolCalls(toolCalls)...)
}

// nextGLMInlineToolCallIndex allocates a tool call index that cannot collide with an
// index the upstream already used for a native tool_call in the same response.
func (i *ResponseInbound) nextGLMInlineToolCallIndex() int {
	nextIndex := len(i.toolCalls)
	for {
		if _, taken := i.toolCalls[nextIndex]; !taken {
			return nextIndex
		}
		nextIndex++
	}
}

// flushPendingGLMInlineToolCallText drains whatever is still buffered at the stream
// boundary. An upstream that never closes its markup would otherwise silently swallow
// the tail of the answer, which is worse than showing the raw markup.
func (i *ResponseInbound) flushPendingGLMInlineToolCallText() [][]byte {
	if i.glmInlineBuffer.Len() == 0 {
		return nil
	}
	buffered := i.glmInlineBuffer.String()
	i.glmInlineBuffer.Reset()

	if !glmInlineToolCallComplete(buffered) {
		return i.emitTextContent(buffered)
	}
	return i.flushGLMInlineToolCallText(buffered)
}

func (i *ResponseInbound) emitTextContent(content string) [][]byte {
	var events [][]byte

	// Text closes an open reasoning item (the thinking run ended) but leaves any open
	// tool item untouched. It then ensures a message item and its output_text content
	// part are open.
	events = append(events, i.closeReasoningItem()...)

	// Start message output item if not started. Prefer the upstream message item's
	// own id (carried from the message item's output_item.added) so the client
	// replays the id the upstream minted; only mint a msg_ fallback when the
	// upstream sent none.
	if i.messageItemID == "" {
		i.messageOpenUpstreamID = i.messageUpstreamID
		if i.messageUpstreamID != "" {
			i.messageItemID = i.messageUpstreamID
		} else {
			i.messageItemID = generateMessageItemID()
		}
		i.messageOutputIdx = i.allocOutputIndex()
		itemID := i.messageItemID

		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.added",
			OutputIndex: lo.ToPtr(i.messageOutputIdx),
			Item: &ResponsesItem{
				ID:      itemID,
				Type:    "message",
				Status:  lo.ToPtr("in_progress"),
				Role:    "assistant",
				Content: &ResponsesInput{Items: []ResponsesItem{}},
				Phase:   i.messagePhase,
			},
		}))
	}

	// Start content part if not started
	if !i.contentPartOpen {
		i.contentPartOpen = true
		itemID := i.messageItemID

		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:         "response.content_part.added",
			ItemID:       &itemID,
			OutputIndex:  lo.ToPtr(i.messageOutputIdx),
			ContentIndex: lo.ToPtr(0),
			Part: &ResponsesContentPart{
				Type: "output_text",
				Text: lo.ToPtr(""),
			},
		}))
	}

	// Accumulate text content
	i.accumulatedText.WriteString(content)

	// Emit output_text.delta
	itemID := i.messageItemID
	events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
		Type:         "response.output_text.delta",
		ItemID:       &itemID,
		OutputIndex:  lo.ToPtr(i.messageOutputIdx),
		ContentIndex: lo.ToPtr(0),
		Delta:        content,
	}))

	return events
}

func (i *ResponseInbound) handleImageContent(parts []model.MessageContentPart) [][]byte {
	var events [][]byte

	for _, part := range parts {
		if meta := part.ResponsesImage; meta != nil {
			events = append(events, i.nativeImageEvents(meta)...)
			continue
		}
		if part.Type != "image_url" || part.ImageURL == nil {
			continue
		}
		result := xurl.ExtractBase64FromDataURL(part.ImageURL.URL)
		if strings.TrimSpace(result) == "" {
			continue
		}

		// An image item is emitted whole (added + done together). Close the
		// sequential reasoning/message lane first so it lands in output order; open
		// tool items stay open and finalize at the stream boundary.
		events = append(events, i.closeReasoningItem()...)
		events = append(events, i.closeMessageItem()...)

		itemID := generateImageGenerationItemID()
		outputIdx := i.allocOutputIndex()
		added := &ResponsesItem{
			ID:     itemID,
			Type:   "image_generation_call",
			Status: lo.ToPtr("in_progress"),
		}
		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.added",
			OutputIndex: lo.ToPtr(outputIdx),
			Item:        added,
		}))

		done := &ResponsesItem{
			ID:     itemID,
			Type:   "image_generation_call",
			Status: lo.ToPtr("completed"),
			Result: &result,
		}
		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.done",
			OutputIndex: lo.ToPtr(outputIdx),
			Item:        done,
		}))
	}

	return events
}

func (i *ResponseInbound) handleToolCalls(toolCalls []model.ToolCall) [][]byte {
	var events [][]byte

	// A tool call closes an open reasoning item AND an open message item before the
	// function_call item is announced. The Responses stream is sequential: the message's
	// output_item.done must be emitted before the next output_item.added, or a codex
	// client's item state machine errors ("... without active item"). This mirrors the
	// ordering every reference Responses emitter uses — CLIProxyAPI finalizes the message
	// "to match Codex expected ordering" / "Responses streaming requires message done
	// events before the next output_item.added". Text arriving after a tool simply opens
	// a fresh message item. It still does NOT force-close a sibling tool item: parallel
	// tool calls stay open and finalize together at the finish boundary — force-closing a
	// still-incomplete tool when reasoning interleaves (R1) would orphan its later
	// argument deltas, the very bug this refactor kills.
	events = append(events, i.closeReasoningItem()...)
	events = append(events, i.closeMessageItem()...)

	for _, tc := range toolCalls {
		// Re-mark a tool call whose original inbound Responses type was mcp_tool_call
		// (flattened to a chat type=function on the upstream). The chat upstream only
		// knows type=function, so without this lookup the response side could not tell
		// an MCP tool call from a generic function_call and would emit a function_call
		// item the codex / cursor client cannot route to its MCP handler. Default = no-op.
		i.normalizeClientToolCallType(&tc)
		toolCallIndex := tc.Index

		// Initialize tool call tracking if needed
		if _, ok := i.toolCalls[toolCallIndex]; !ok {
			if i.finalizedToolIndexes[toolCallIndex] && tc.Function.Name == "" && tc.Function.Arguments == "" {
				continue
			}
			// item id (Responses lifecycle handle) and call_id (semantic tool-result
			// pairing key) are separate wire fields. A function_call output item should
			// carry an fc_* item id, while call_id keeps the upstream call_* id (or a
			// synthesized call_* value when the upstream omitted one). Reusing fc_* as
			// call_id made synthesized calls look unlike real Responses traffic.
			callID := strings.TrimSpace(tc.ID)
			if callID == "" {
				callID = generateToolCallID()
			}
			itemID := generateFunctionCallItemID()
			if tc.Type == model.ToolCallTypeCustom {
				// custom_tool_call must carry a ctc_ id or strict upstreams 400 the
				// next-turn replay; fc_ stays correct for function_call / mcp_tool_call.
				itemID = generateCustomToolCallItemID()
			}

			i.toolCalls[toolCallIndex] = &model.ToolCall{
				Index: toolCallIndex,
				ID:    callID,
				Type:  tc.Type,
				Function: model.FunctionCall{
					Name:      tc.Function.Name,
					Namespace: tc.Function.Namespace,
					Arguments: "",
				},
			}

			// The streaming item id (lifecycle handle) is announced once here and is
			// immutable: every delta/done references it. Tracking it separately from
			// toolCalls[idx].ID (the call_id / pairing key) is what lets a real id
			// arriving in a LATER frame update only call_id, without invalidating this
			// already-announced, already-referenced item id.
			i.toolCallItemID[toolCallIndex] = itemID
			i.toolCallOutputIndex[toolCallIndex] = i.allocOutputIndex()
			// Defer the output_item.added announcement when the upstream sent the tool
			// id first but the function name is still empty (some OpenAI-compatible
			// upstreams split the id and name across two stream chunks). Announcing an
			// item with an empty name now would force a cursor / codex SDK that routes
			// tool calls by name (AskQuestion / Cherry Studio) to drop the call: the name
			// field is omitempty so the event loses it entirely, and a later *.done can
			// not retroactively re-add it. Mirrors sub2api's announceChatToolItem: keep
			// the slot half-open, let the name-backfill below announce once it arrives,
			// and let closeToolItem force-announce if a name never arrives.
			i.toolCallItemStarted[toolCallIndex] = tc.Function.Name != ""

			if i.toolCallItemStarted[toolCallIndex] {
				events = append(events, i.announceToolItem(toolCallIndex)...)
			}
		}

		// Backfill the call_id (pairing key) from a later frame that carries the real
		// upstream id when the first fragment's was empty (a synthesized id was
		// announced, but the next turn's tool result must reference the real one). The
		// already-announced item id (lifecycle handle) never changes. Mirrors sub2api.
		if realID := strings.TrimSpace(tc.ID); realID != "" {
			i.toolCalls[toolCallIndex].ID = realID
		}

		// Backfill the tool name from a later frame when the first fragment carried
		// none (some upstreams stream the id first and the name in a following chunk).
		// Take the first non-empty value and never concatenate — a name is atomic, not
		// a streamed fragment. Mirrors chat.go mergeToolCall.
		nameBackfilled := false
		if tc.Function.Name != "" && i.toolCalls[toolCallIndex].Function.Name == "" {
			i.toolCalls[toolCallIndex].Function.Name = tc.Function.Name
			nameBackfilled = true
		}
		if tc.Function.Namespace != "" && i.toolCalls[toolCallIndex].Function.Namespace == "" {
			i.toolCalls[toolCallIndex].Function.Namespace = tc.Function.Namespace
		}
		// Apply the client-tool-type normalization to the stored slot too: when the
		// first fragment carried no name, normalizeClientToolCallType above could not
		// resolve the type (it looked up by name). Now that the name has arrived, the
		// stored slot must be re-typed from function→mcp_tool_call so announceToolItem /
		// finalizeToolItem emit the right item.type. Idempotent on the stored slot.
		i.normalizeClientToolCallType(i.toolCalls[toolCallIndex])

		// Now that the name has arrived (this frame or earlier), announce the deferred
		// output_item.added the first fragment held back, and replay the argument
		// deltas that accumulated while the announcement was pending so the codex
		// client receives them in the correct lifecycle order (added → delta → done)
		// instead of as orphan deltas against an unannounced item. Mirrors sub2api's
		// announceChatToolItem, which emits a held-then-released delta on late announce.
		if nameBackfilled && !i.toolCallItemStarted[toolCallIndex] {
			events = append(events, i.announceToolItem(toolCallIndex)...)
			i.toolCallItemStarted[toolCallIndex] = true
			if accumulated := i.toolCalls[toolCallIndex].Function.Arguments; accumulated != "" {
				itemID := i.toolCallItemID[toolCallIndex]
				outputIdx := i.toolCallOutputIndex[toolCallIndex]
				if i.toolCalls[toolCallIndex].Type == model.ToolCallTypeCustom {
					events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
						Type:        "response.custom_tool_call_input.delta",
						ItemID:      &itemID,
						OutputIndex: lo.ToPtr(outputIdx),
						Delta:       accumulated,
					}))
				} else {
					events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
						Type:         "response.function_call_arguments.delta",
						ItemID:       &itemID,
						OutputIndex:  lo.ToPtr(outputIdx),
						ContentIndex: lo.ToPtr(0),
						Delta:        accumulated,
					}))
				}
			}
		}

		// Accumulate arguments (custom tool calls carry their freeform input here too).
		// Buffered instead of `+=` so a long argument stream is not re-copied per
		// fragment; Function.Arguments is refreshed from the buffer on every write, so
		// closeToolItem and the aggregation read the same value as before.
		if tc.Function.Arguments != "" {
			buffer := streamTextBuffer(i.toolCallArgs, toolCallIndex)
			buffer.WriteString(tc.Function.Arguments)
			i.toolCalls[toolCallIndex].Function.Arguments = buffer.String()
		}

		// Emit the incremental input/arguments delta against this tool's own item id.
		// Skip when the item is still pending announcement (name not yet arrived): the
		// delta would arrive before output_item.added, an "orphan delta without an
		// active item" the codex SDK rejects. The deferred announcement path above
		// replays this accumulated delta in lifecycle order once the name arrives.
		if tc.Function.Arguments != "" && i.toolCallItemStarted[toolCallIndex] {
			itemID := i.toolCallItemID[toolCallIndex]
			outputIdx := i.toolCallOutputIndex[toolCallIndex]

			if i.toolCalls[toolCallIndex].Type == model.ToolCallTypeCustom {
				events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
					Type:        "response.custom_tool_call_input.delta",
					ItemID:      &itemID,
					OutputIndex: lo.ToPtr(outputIdx),
					Delta:       tc.Function.Arguments,
				}))
			} else {
				events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
					Type:         "response.function_call_arguments.delta",
					ItemID:       &itemID,
					OutputIndex:  lo.ToPtr(outputIdx),
					ContentIndex: lo.ToPtr(0),
					Delta:        tc.Function.Arguments,
				}))
			}
		}
	}

	return events
}
