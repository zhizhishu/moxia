package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func (o *ResponseOutbound) TransformStream(ctx context.Context, eventData []byte) (*model.InternalLLMResponse, error) {
	eventData = bytes.TrimSpace(eventData)
	if len(eventData) == 0 {
		return nil, nil
	}

	// Handle [DONE] marker
	if bytes.HasPrefix(eventData, []byte("[DONE]")) {
		o.upstreamTerminalSeen = true
		return &model.InternalLLMResponse{
			Object: "[DONE]",
		}, nil
	}

	// Initialize state if needed
	if !o.initialized {
		o.initialized = true
	}
	o.ensureToolCallState()

	// Parse the streaming event
	var streamEvent ResponsesStreamEvent
	if err := json.Unmarshal(eventData, &streamEvent); err != nil {
		return nil, fmt.Errorf("failed to unmarshal stream event: %w", err)
	}
	o.noteStreamEventOutputIndex(&streamEvent)
	switch streamEvent.Type {
	case "response.completed", "response.done", "response.incomplete", "response.failed", "error":
		o.upstreamTerminalSeen = true
	}

	resp := &model.InternalLLMResponse{
		ID:      o.streamID,
		Model:   o.streamModel,
		Object:  "chat.completion.chunk",
		Created: 0,
	}

	if chunk, handled := o.nativeImageStream(&streamEvent, eventData, resp); handled {
		return chunk, nil
	}

	if chunk, handled := handleCompactionStreamEvent(o, &streamEvent, resp); handled {
		return chunk, nil
	}

	if chunk, handled := handleWebSearchStreamEvent(o, &streamEvent, resp); handled {
		return chunk, nil
	}
	if chunk, handled := handleAnnotationStreamEvent(o, &streamEvent, resp); handled {
		return chunk, nil
	}

	switch streamEvent.Type {
	case "response.created", "response.in_progress":
		if streamEvent.Response != nil {
			o.streamID = streamEvent.Response.ID
			o.streamModel = streamEvent.Response.Model
			resp.ID = o.streamID
			resp.Model = o.streamModel
			resp.Created = streamEvent.Response.CreatedAt
			resp.SystemFingerprint = streamEvent.Response.SystemFingerprint
		}
		resp.Choices = []model.Choice{
			{
				Index: 0,
				Delta: &model.Message{
					Role: "assistant",
				},
			},
		}

	case "response.output_text.delta":
		if streamEvent.Delta != "" {
			o.hasTextStream = true
			o.recordStreamedText(&streamEvent)
		}
		deltaMessage := &model.Message{
			Role: "assistant",
			Content: model.MessageContent{
				Content: lo.ToPtr(streamEvent.Delta),
			},
		}
		if streamEvent.ItemID != nil {
			if id := strings.TrimSpace(*streamEvent.ItemID); id != "" {
				deltaMessage.ResponsesItemID = lo.ToPtr(id)
			}
		}
		resp.Choices = []model.Choice{
			{
				Index: 0,
				Delta: deltaMessage,
			},
		}

	case "response.function_call_arguments.delta":
		o.hasToolCallStream = true
		callID := o.toolCallIDByOutputIndex[streamEvent.OutputIndex]
		if callID == "" {
			callID = streamEvent.CallID
		}
		if callID == "" && streamEvent.ItemID != nil {
			callID = *streamEvent.ItemID
		}
		name := o.toolCallNameByOutputIndex[streamEvent.OutputIndex]
		if name == "" {
			name = streamEvent.Name
		}
		o.toolCallArgsByOutputIndex[streamEvent.OutputIndex] += streamEvent.Delta

		resp.Choices = []model.Choice{
			{
				Index: 0,
				Delta: &model.Message{
					Role: "assistant",
					ToolCalls: []model.ToolCall{
						{
							Index: o.toolCallIndex(streamEvent.OutputIndex),
							ID:    callID,
							Type:  "function",
							Function: model.FunctionCall{
								Name:      o.emitToolCallName(streamEvent.OutputIndex, name),
								Arguments: streamEvent.Delta,
							},
						},
					},
				},
			},
		}

	case "response.custom_tool_call_input.delta":
		// Responses custom (freeform-grammar) tools stream their payload here, in
		// `input`, instead of via response.function_call_arguments.delta. The item
		// was announced by an earlier output_item.added (call_id/name captured
		// there); mirror the function_call_arguments.delta handling for callID/name
		// resolution and name-once behavior, but tag the tool call as custom.
		o.hasToolCallStream = true
		o.toolCallIsCustomByOutputIndex[streamEvent.OutputIndex] = true
		callID := o.toolCallIDByOutputIndex[streamEvent.OutputIndex]
		if callID == "" {
			callID = streamEvent.CallID
		}
		if callID == "" && streamEvent.ItemID != nil {
			callID = *streamEvent.ItemID
		}
		name := o.toolCallNameByOutputIndex[streamEvent.OutputIndex]
		if name == "" {
			name = streamEvent.Name
		}
		o.toolCallArgsByOutputIndex[streamEvent.OutputIndex] += streamEvent.Delta

		resp.Choices = []model.Choice{
			{
				Index: 0,
				Delta: &model.Message{
					Role: "assistant",
					ToolCalls: []model.ToolCall{
						{
							Index: o.toolCallIndex(streamEvent.OutputIndex),
							ID:    callID,
							Type:  model.ToolCallTypeCustom,
							Function: model.FunctionCall{
								Name:      o.emitToolCallName(streamEvent.OutputIndex, name),
								Arguments: streamEvent.Delta,
							},
						},
					},
				},
			},
		}

	case "response.custom_tool_call_input.done":
		// Terminal input for a custom tool call. The full text is in `input`; emit
		// only the suffix not already streamed by the delta events (return nil when
		// nothing new), then record the full input as the accumulated value.
		o.hasToolCallStream = true
		o.toolCallIsCustomByOutputIndex[streamEvent.OutputIndex] = true
		callID := o.toolCallIDByOutputIndex[streamEvent.OutputIndex]
		if callID == "" {
			callID = streamEvent.CallID
		}
		if callID == "" && streamEvent.ItemID != nil {
			callID = *streamEvent.ItemID
		}
		name := o.toolCallNameByOutputIndex[streamEvent.OutputIndex]
		if name == "" {
			name = streamEvent.Name
		}
		previous := o.toolCallArgsByOutputIndex[streamEvent.OutputIndex]
		argsDelta := ""
		if strings.HasPrefix(streamEvent.Input, previous) {
			argsDelta = streamEvent.Input[len(previous):]
		} else {
			argsDelta = streamEvent.Input
		}
		o.toolCallArgsByOutputIndex[streamEvent.OutputIndex] = streamEvent.Input
		if argsDelta == "" {
			return nil, nil
		}
		resp.Choices = []model.Choice{
			{
				Index: 0,
				Delta: &model.Message{
					Role: "assistant",
					ToolCalls: []model.ToolCall{
						{
							Index: o.toolCallIndex(streamEvent.OutputIndex),
							ID:    callID,
							Type:  model.ToolCallTypeCustom,
							Function: model.FunctionCall{
								Name:      o.emitToolCallName(streamEvent.OutputIndex, name),
								Arguments: argsDelta,
							},
						},
					},
				},
			},
		}

	case "response.output_item.added", "response.output_item.done":
		if streamEvent.Item != nil && isResponsesToolCallItemType(streamEvent.Item.Type) {
			o.recordToolCallStreamIdentity(streamEvent.Item, streamEvent.OutputIndex)
			o.hasToolCallStream = true
			isCustom := isResponsesCustomToolCallItemType(streamEvent.Item.Type)
			if isCustom {
				o.toolCallIsCustomByOutputIndex[streamEvent.OutputIndex] = true
			}
			callID := streamEvent.Item.CallID
			if callID == "" {
				callID = streamEvent.Item.ID
			}
			if callID != "" {
				o.toolCallIDByOutputIndex[streamEvent.OutputIndex] = callID
			}
			if name := responsesToolCallName(streamEvent.Item); name != "" {
				o.toolCallNameByOutputIndex[streamEvent.OutputIndex] = name
			}
			// A custom_tool_call carries its freeform payload in `input`; a normal
			// function/tool call carries JSON in `arguments`. Treat whichever the
			// item type uses as the tool-call arguments.
			fullValue := streamEvent.Item.Arguments
			if isCustom {
				fullValue = streamEvent.Item.Input
			}
			argsDelta := ""
			if streamEvent.Type == "response.output_item.done" && fullValue != "" {
				previous := o.toolCallArgsByOutputIndex[streamEvent.OutputIndex]
				if strings.HasPrefix(fullValue, previous) {
					argsDelta = fullValue[len(previous):]
				} else {
					argsDelta = fullValue
				}
				o.toolCallArgsByOutputIndex[streamEvent.OutputIndex] = fullValue
			}
			namespace := strings.TrimSpace(streamEvent.Item.Namespace)
			emittedNamespace := ""
			if namespace != "" && o.toolCallNamespaceByOutputIndex[streamEvent.OutputIndex] != namespace {
				emittedNamespace = namespace
				o.toolCallNamespaceByOutputIndex[streamEvent.OutputIndex] = namespace
			}
			resp.Choices = []model.Choice{
				{
					Index: 0,
					Delta: &model.Message{
						Role: "assistant",
						ToolCalls: []model.ToolCall{
							{
								Index: o.toolCallIndex(streamEvent.OutputIndex),
								ID:    callID,
								Type:  o.toolCallType(streamEvent.OutputIndex),
								Function: model.FunctionCall{
									Name:      o.emitToolCallName(streamEvent.OutputIndex, o.toolCallNameByOutputIndex[streamEvent.OutputIndex]),
									Namespace: emittedNamespace,
									Arguments: argsDelta,
								},
							},
						},
					},
				},
			}
		} else if streamEvent.Type == "response.output_item.done" &&
			streamEvent.Item != nil &&
			strings.TrimSpace(streamEvent.Item.Type) == "reasoning" {
			// Lift ONLY reasoning.encrypted_content into ReasoningSignature (tagged as
			// OpenAI-sourced) so a subsequent turn (or bridge) can replay the encrypted
			// blob; non-tool output_item.done used to return nil, dropping the signature.
			// The item.summary text is deliberately NOT surfaced here: it was already
			// streamed via response.reasoning_summary_text.delta (or via the raw
			// response.reasoning_text.delta channel), so lifting it again double-counts
			// the reasoning in the aggregated reasoning content.
			delta := &model.Message{Role: "assistant"}
			if streamEvent.Item.EncryptedContent != nil {
				if sig := strings.TrimSpace(*streamEvent.Item.EncryptedContent); sig != "" {
					delta.ReasoningSignature = lo.ToPtr(model.TagOpenAIEncryptedContent(sig))
				}
			}
			if delta.ReasoningSignature == nil {
				return nil, nil
			}
			o.hasReasoningSignatureStream = true
			resp.Choices = []model.Choice{{
				Index: 0,
				Delta: delta,
			}}
		} else if streamEvent.Item != nil &&
			strings.TrimSpace(streamEvent.Item.Type) == "message" {
			// Carry the message item's `phase` (codex emits e.g. "commentary") and its
			// own `id` (e.g. "msg_0e71...") so the client-facing rebuilt message item
			// can replay both on the next turn. A message item's text already streams
			// via response.output_text.delta, so this emits only these carried fields;
			// without the id, oct minted a short msg_ id and the upstream saw a foreign
			// id on the next-turn echo. Some providers only put citations on done.
			delta := &model.Message{Role: "assistant"}
			if streamEvent.Item.Phase != nil {
				delta.ResponsesPhase = streamEvent.Item.Phase
			}
			if id := strings.TrimSpace(streamEvent.Item.ID); id != "" {
				delta.ResponsesItemID = lo.ToPtr(id)
			}
			if streamEvent.Type == "response.output_item.done" && !o.hasAnnotationsStream && !o.skipResponseMetadata {
				delta.ResponsesAnnotations = extractResponsesOutputAnnotations(*streamEvent.Item)
				o.hasAnnotationsStream = len(delta.ResponsesAnnotations) > 0
			}
			if delta.ResponsesPhase == nil && delta.ResponsesItemID == nil && len(delta.ResponsesAnnotations) == 0 {
				return nil, nil
			}
			resp.Choices = []model.Choice{{
				Index: 0,
				Delta: delta,
			}}
		} else {
			return nil, nil
		}

	// Responses has two legitimate incremental reasoning channels and both map onto
	// the single internal ReasoningContent stream: reasoning_summary_text.delta
	// carries the curated summary text, reasoning_text.delta carries a raw reasoning
	// content part (the upstream `content[]` entry, keyed by content_index). Handling
	// them identically is what keeps a raw-reasoning-only upstream from streaming
	// nothing until the final message: the delta passes through, the chunk counts as
	// real stream progress, and hasReasoningStream stops the terminal snapshot from
	// double-counting the same reasoning.
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.reasoning.delta":
		if streamEvent.Delta != "" {
			o.hasReasoningStream = true
		}
		resp.Choices = []model.Choice{
			{
				Index: 0,
				Delta: &model.Message{
					Role:             "assistant",
					ReasoningContent: lo.ToPtr(streamEvent.Delta),
				},
			},
		}

	case "response.completed", "response.done":
		if streamEvent.Response != nil && streamEvent.Response.Status == nil && streamEvent.Response.Error != nil {
			return nil, parseResponsesStreamFailure(eventData)
		}
		var usage *ResponsesUsage
		if streamEvent.Response != nil {
			if streamEvent.Response.ID != "" {
				o.streamID = streamEvent.Response.ID
				resp.ID = o.streamID
			}
			if streamEvent.Response.CreatedAt != 0 {
				resp.Created = streamEvent.Response.CreatedAt
			}
			if streamEvent.Response.Model != "" {
				o.streamModel = streamEvent.Response.Model
				resp.Model = o.streamModel
			}
			resp.ServiceTier = streamEvent.Response.ServiceTier
			resp.SystemFingerprint = streamEvent.Response.SystemFingerprint
			terminalChoice := o.terminalImageChoice(streamEvent.Response)
			var finishReason *string
			if streamEvent.Response.Status != nil {
				switch *streamEvent.Response.Status {
				case "completed":
					terminalHasToolCalls := terminalChoice != nil &&
						terminalChoice.Message != nil &&
						len(terminalChoice.Message.ToolCalls) > 0
					if o.hasToolCallStream || terminalHasToolCalls {
						finishReason = lo.ToPtr("tool_calls")
					} else {
						finishReason = lo.ToPtr("stop")
					}
				case "incomplete":
					finishReason = lo.ToPtr("length")
				case "failed", "error":
					// A completed-with-failed/error response is a real upstream
					// failure, so terminate as an error instead of letting prior
					// partial text pass the stream as a success. Preserve the same
					// redacted reason used by the response.failed / error events.
					return nil, parseResponsesStreamFailure(eventData)
				}
			}
			choice := model.Choice{Index: 0, FinishReason: finishReason}
			// Some compatible Responses providers omit output_item/text delta events
			// and put the complete result only in response.completed.response.output.
			// Recover only categories not already streamed so the terminal snapshot
			// fills gaps without duplicating standard incremental streams.
			if terminalChoice != nil {
				choice.Delta = terminalChoice.Message
			}
			resp.Choices = []model.Choice{choice}
			if streamEvent.Response.Usage != nil {
				usage = streamEvent.Response.Usage
			}
		}
		if usage == nil {
			usage = streamEvent.Usage
		}
		if usage != nil {
			resp.Usage = convertResponsesUsage(usage)
			captureResponsesImageUsage(resp.Usage, eventData, true)
		}

	case "response.incomplete":
		resp.Choices = []model.Choice{
			{
				Index:        0,
				FinishReason: lo.ToPtr("length"),
			},
		}

	case "response.failed", "error":
		// A terminal upstream failure must terminate the stream as an error: a
		// plain error-finish chunk lets partial text streamed before the failure
		// be judged a success (modeltest/relay accounting), and an empty failed
		// stream becomes a bogus "completed but empty". Return the failure so the
		// existing relay error path records it (and emits response.failed
		// downstream once the stream already started). The reason is preserved and
		// redacted so providers can never leak secrets through the error text.
		return nil, parseResponsesStreamFailure(eventData)

	default:
		// Skip unhandled events
		return nil, nil
	}

	return resp, nil
}

func (o *ResponseOutbound) nativeImageStream(e *ResponsesStreamEvent, raw []byte, resp *model.InternalLLMResponse) (*model.InternalLLMResponse, bool) {
	isItem := (e.Type == "response.output_item.added" || e.Type == "response.output_item.done") && e.Item != nil && e.Item.Type == "image_generation_call"
	switch e.Type {
	case "response.image_generation_call.partial_image", "response.image_generation_call.in_progress", "response.image_generation_call.generating", "response.image_generation_call.completed":
	default:
		if !isItem {
			return nil, false
		}
	}
	done := isItem && e.Type == "response.output_item.done"
	if !done && o.skipResponseMetadata {
		return nil, true
	}
	var part model.MessageContentPart
	if done {
		if !o.firstImageDone(e.Item.ID, e.OutputIndex) {
			return nil, true
		}
		part = responsesImagePart(*e.Item, e.OutputIndex, !o.skipResponseMetadata)
		if part.ImageURL == nil && part.ResponsesImage == nil {
			return nil, true
		}
	} else {
		part.ResponsesImage = &model.ResponsesImageData{Index: e.OutputIndex, Event: e.Type, Raw: bytes.Clone(raw)}
	}
	resp.Choices = []model.Choice{{Delta: &model.Message{Role: "assistant", Content: model.MessageContent{MultipleContent: []model.MessageContentPart{part}}}}}
	return resp, true
}
