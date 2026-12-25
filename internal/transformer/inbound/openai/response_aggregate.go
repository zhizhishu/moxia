package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// normalizeToolArguments returns a valid-JSON arguments string for a function_call
// output item, so a codex client's json.Unmarshal on it never fails. An empty
// upstream arguments string is normalized to "{}" (mirroring sub2api's
// chatcompletions_to_responses, args == "" → "{}"); a non-empty but syntactically
// invalid value (a truncated/garbled upstream chunk) also collapses to "{}", the
// same defensive fallback the reference relays use (CLIProxyAPI FixJSON+gjson.Valid,
// axonhub SafeJSONRawMessage, new-api). Any valid JSON passes through byte-for-byte —
// real tool arguments are never rewritten. Only function_call items use this; a
// custom_tool_call carries its freeform (non-JSON) payload in Input, where it is valid.
func normalizeToolArguments(args string) string {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return "{}"
	}
	if json.Valid([]byte(trimmed)) {
		return trimmed
	}
	// Recover conjoined JSON like {"cmd":"a"}{"cmd":"b"} produced by duplicated upstream streaming chunks
	if recovered, ok := extractValidJSONFromConjoined(trimmed); ok {
		return recovered
	}
	return "{}"
}

func extractValidJSONFromConjoined(s string) (string, bool) {
	// If the string contains conjoined objects "}{", try splitting and taking the last valid object
	if idx := strings.LastIndex(s, "}{"); idx >= 0 {
		candidate := s[idx+1:]
		if json.Valid([]byte(candidate)) {
			return candidate, true
		}
		candidateFirst := s[:idx+1]
		if json.Valid([]byte(candidateFirst)) {
			return candidateFirst, true
		}
	}
	return "", false
}

// normalizeClientToolCallType re-marks a chat upstream tool call whose original inbound
// Responses type was mcp_tool_call (flattened to type=function on the chat side). It
// looks up the tool name in clientToolTypeByToolName (populated by TransformRequest
// from the inbound request's tools) and, on a hit, sets tc.Type to ToolCallTypeMCP so
// announceToolItem / finalizeToolItem emit an mcp_tool_call item instead of a generic
// function_call. Tools whose request side was type=function (the default) are left
// untouched. Idempotent: an already-MCP-typed tc (e.g. when the upstream chat tool call
// arrived pre-typed) is left as MCP.
func (i *ResponseInbound) normalizeClientToolCallType(tc *model.ToolCall) {
	if tc == nil {
		return
	}
	if tc.Type == model.ToolCallTypeMCP {
		return
	}
	name := strings.TrimSpace(tc.Function.Name)
	if name == "" || len(i.clientToolTypeByToolName) == 0 {
		return
	}
	if original, ok := i.clientToolTypeByToolName[name]; ok && original == "mcp_tool_call" {
		tc.Type = model.ToolCallTypeMCP
	}
}

// GetInternalResponse returns the complete internal response for logging, statistics, etc.
// For streaming: aggregates all stored stream chunks into a complete response
// For non-streaming: returns the stored response
func (i *ResponseInbound) GetInternalResponse(ctx context.Context) (*model.InternalLLMResponse, error) {
	// Return stored response for non-stream scenario
	if i.storedResponse != nil {
		return i.storedResponse, nil
	}

	// Aggregate stream chunks for stream scenario
	if len(i.streamChunks) == 0 {
		return nil, nil
	}

	// Use the first chunk as the base
	firstChunk := i.streamChunks[0]
	result := &model.InternalLLMResponse{
		ID:                firstChunk.ID,
		Object:            "chat.completion",
		Created:           firstChunk.Created,
		Model:             firstChunk.Model,
		SystemFingerprint: firstChunk.SystemFingerprint,
		ServiceTier:       firstChunk.ServiceTier,
	}

	// Aggregate choices by index
	choicesMap := make(map[int]*model.Choice)

	// Streamed text is buffered per choice index instead of grown with `*p += frag`:
	// that re-allocates and copies the whole accumulated prefix on every chunk, so a
	// long response costs O(total²). Materialized once after the loop below.
	contentBuf := make(map[int]*strings.Builder)
	reasoningBuf := make(map[int]*strings.Builder)
	// Tool-call argument fragments, buffered as choice index -> tool call index.
	toolArgsBuf := make(map[int]map[int]*strings.Builder)
	// Compaction output_item.done dedup by original output_index presence per
	// choice. Different slots with identical content stay separate items.
	compactionSeen := make(map[int]map[string]bool)
	slotBuilders := make(map[int]*responsesStreamSlotBuilder)
	// Terminal snapshots carry the upstream output item order (including message
	// segments split around compaction items). Keep them per choice so a
	// terminal-only [message A, compaction, message B] is not flattened into
	// [compaction, message AB] by the delta aggregation order, while a sparse
	// terminal snapshot is merged with already-streamed items instead of
	// overwriting them.
	sourceOutputSlots := make(map[int][]model.ResponsesOutputSlot)
	sourceAuthoritative := make(map[int]bool)
	streamedContentSeen := make(map[int]bool)
	builderFor := func(choiceIndex int) *responsesStreamSlotBuilder {
		builder := slotBuilders[choiceIndex]
		if builder == nil {
			builder = newResponsesStreamSlotBuilder()
			slotBuilders[choiceIndex] = builder
		}
		return builder
	}

	for _, chunk := range i.streamChunks {
		// Update ID and Model if they appear in later chunks
		if chunk.ID != "" {
			result.ID = chunk.ID
		}
		if chunk.Model != "" {
			result.Model = chunk.Model
		}

		// Capture usage from the last chunk that has it
		if chunk.Usage != nil {
			result.Usage = chunk.Usage
		}

		for _, choice := range chunk.Choices {
			existingChoice, exists := choicesMap[choice.Index]
			if !exists {
				existingChoice = &model.Choice{
					Index:   choice.Index,
					Message: &model.Message{},
				}
				choicesMap[choice.Index] = existingChoice
			}

			// Aggregate delta content into message
			if choice.Delta != nil {
				delta := choice.Delta
				msg := existingChoice.Message
				if len(delta.ResponsesOutputSlots) > 0 {
					snapshot := cloneResponsesOutputSlots(delta.ResponsesOutputSlots)
					if !streamedContentSeen[choice.Index] && responsesOutputSlotsContainCompaction(snapshot) {
						sourceOutputSlots[choice.Index] = snapshot
						sourceAuthoritative[choice.Index] = true
					} else if prev := sourceOutputSlots[choice.Index]; len(prev) > 0 && !sourceAuthoritative[choice.Index] {
						sourceOutputSlots[choice.Index] = mergeResponsesOutputSlots(prev, snapshot)
					} else {
						sourceOutputSlots[choice.Index] = snapshot
					}
				}
				if delta.ResponsesItemID != nil {
					if id := strings.TrimSpace(*delta.ResponsesItemID); id != "" {
						msg.ResponsesItemID = &id
					}
				}
				if delta.ResponsesPhase != nil {
					msg.ResponsesPhase = delta.ResponsesPhase
				}
				snapshotHasCompaction := len(delta.ResponsesOutputSlots) > 0 && responsesOutputSlotsContainCompaction(delta.ResponsesOutputSlots)
				builder := builderFor(choice.Index)
				builder.setMessageIdentity(delta.ResponsesItemID, delta.ResponsesPhase)
				msg.ResponsesAnnotations = append(msg.ResponsesAnnotations, delta.ResponsesAnnotations...)
				msg.ResponsesWebSearchItems = append(msg.ResponsesWebSearchItems, delta.ResponsesWebSearchItems...)
				for _, raw := range delta.ResponsesWebSearchItems {
					builder.addWebSearch(raw)
				}
				if len(delta.ResponsesCompactionItems) > 0 {
					seen := compactionSeen[choice.Index]
					if seen == nil {
						seen = make(map[string]bool)
						compactionSeen[choice.Index] = seen
					}
					for itemIndex, raw := range delta.ResponsesCompactionItems {
						key := ""
						var slot model.ResponsesCompactionSlot
						if itemIndex < len(delta.ResponsesCompactionItemSlots) {
							slot = delta.ResponsesCompactionItemSlots[itemIndex]
						}
						switch {
						case compactionRawID(raw) != "":
							key = "id:" + compactionRawID(raw)
						case slot.SourceSlot != "":
							key = "src:" + slot.SourceSlot
						case slot.HasOutputIndex:
							key = fmt.Sprintf("idx:%d", slot.OutputIndex)
						default:
							_, identity, ok := rawToCompactionItem(raw)
							if ok && identity != "" {
								key = "item:" + identity
							}
						}
						if key != "" {
							if seen[key] {
								continue
							}
							seen[key] = true
						}
						msg.ResponsesCompactionItems = append(msg.ResponsesCompactionItems, raw)
						if slot.ItemRaw == nil && len(raw) > 0 {
							slot.ItemRaw = append(json.RawMessage(nil), raw...)
						}
						msg.ResponsesCompactionItemSlots = append(msg.ResponsesCompactionItemSlots, slot)
						builder.addCompaction(raw, slot)
					}
				}

				// Set role if present
				if delta.Role != "" {
					existingChoice.Message.Role = delta.Role
				}

				// Append content. A compaction snapshot's slots already carry the
				// authoritative per-segment text, so feeding its flattened text into
				// the delta builder would duplicate segments around compaction.
				if delta.Content.Content != nil && !snapshotHasCompaction {
					streamTextBuffer(contentBuf, choice.Index).WriteString(*delta.Content.Content)
					builder.addText(*delta.Content.Content)
				}
				if len(delta.Content.MultipleContent) > 0 {
					existingChoice.Message.Content.MultipleContent = append(
						existingChoice.Message.Content.MultipleContent,
						delta.Content.MultipleContent...,
					)
					for _, part := range delta.Content.MultipleContent {
						if part.ResponsesImage != nil {
							builder.addImage(part.ResponsesImage.Index)
						} else if part.Type == "text" && part.Text != nil && !snapshotHasCompaction {
							builder.addText(*part.Text)
						}
					}
				}

				// Append reasoning content
				if delta.ReasoningContent != nil {
					streamTextBuffer(reasoningBuf, choice.Index).WriteString(*delta.ReasoningContent)
					builder.addReasoning(*delta.ReasoningContent)
				}
				if delta.ReasoningSignature != nil && *delta.ReasoningSignature != "" {
					builder.addReasoningSignature(*delta.ReasoningSignature)
				}

				// Aggregate tool calls. Argument fragments are buffered per tool index
				// and written back after the loop for the same reason as the text
				// above: mergeToolCall's `Arguments += frag` re-copies the whole
				// accumulated payload on every fragment.
				for _, toolCall := range delta.ToolCalls {
					if toolCall.Function.Arguments != "" {
						byToolIndex, ok := toolArgsBuf[choice.Index]
						if !ok {
							byToolIndex = make(map[int]*strings.Builder)
							toolArgsBuf[choice.Index] = byToolIndex
						}
						streamTextBuffer(byToolIndex, toolCall.Index).WriteString(toolCall.Function.Arguments)
						toolCall.Function.Arguments = ""
					}
					existingChoice.Message.ToolCalls = mergeToolCall(existingChoice.Message.ToolCalls, toolCall)
					position := -1
					for idx := range existingChoice.Message.ToolCalls {
						if existingChoice.Message.ToolCalls[idx].Index == toolCall.Index {
							position = idx
							break
						}
					}
					builder.addToolCall(position)
				}

				// Set refusal if present
				if delta.Refusal != "" {
					existingChoice.Message.Refusal = delta.Refusal
				}
			}

			if choice.Delta != nil && len(choice.Delta.ResponsesOutputSlots) == 0 && deltaCarriesStreamedContent(choice.Delta) {
				streamedContentSeen[choice.Index] = true
			}

			// Capture finish reason
			if choice.FinishReason != nil {
				existingChoice.FinishReason = choice.FinishReason
			}

			// Capture logprobs
			if choice.Logprobs != nil {
				if existingChoice.Logprobs == nil {
					existingChoice.Logprobs = &model.LogprobsContent{}
				}
				existingChoice.Logprobs.Content = append(existingChoice.Logprobs.Content, choice.Logprobs.Content...)
			}
		}
	}
	if result.Usage == nil && i.usage != nil {
		result.Usage = i.usage
	}

	// The streamed response.created event already committed an id to the client
	// (i.responseID, which falls back to a generated id when the upstream omits
	// one). Session ownership and transcript bridging must key on that same
	// client-visible id; otherwise the next turn's previous_response_id can never
	// resolve and the conversation silently drops history. A late upstream chunk
	// id (result.ID = chunk.ID during aggregation) can diverge from the id already
	// sent to the client when the first chunk carried no id, so realign to the
	// client-visible i.responseID whenever it is set, not only when result.ID is
	// empty.
	if strings.TrimSpace(i.responseID) != "" {
		result.ID = i.responseID
	}

	materializeStreamText(choicesMap, contentBuf, reasoningBuf, toolArgsBuf)
	for choiceIndex, choice := range choicesMap {
		if choice.Message == nil {
			continue
		}
		var slots []model.ResponsesOutputSlot
		if builder := slotBuilders[choiceIndex]; builder != nil {
			slots = builder.materialize(choice.Message)
		}
		if source := sourceOutputSlots[choiceIndex]; len(source) > 0 && responsesOutputSlotsContainCompaction(source) {
			existingSlots := slots
			if builder := slotBuilders[choiceIndex]; builder != nil {
				existingSlots = builder.materializeAll(choice.Message)
			}
			if sourceAuthoritative[choiceIndex] || len(existingSlots) == 0 {
				slots = source
			} else {
				slots = mergeResponsesOutputSlots(existingSlots, source)
			}
		}
		if len(slots) > 0 {
			choice.Message.ResponsesOutputSlots = slots
		}
	}

	// Convert map to slice, sorted by index
	keys := make([]int, 0, len(choicesMap))
	for k := range choicesMap {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	result.Choices = make([]model.Choice, 0, len(choicesMap))
	for _, idx := range keys {
		if choice, exists := choicesMap[idx]; exists {
			i.orderSearchResults(choice.Message)
			result.Choices = append(result.Choices, *choice)
		}
	}

	// Clear stored chunks after aggregation
	i.streamChunks = nil

	return result, nil
}

// formatSSEData formats data as SSE data line
func formatSSEData(data []byte) []byte {
	// Avoid fmt.Sprintf + intermediate string on every stream delta; wire bytes stay identical.
	out := make([]byte, 0, 6+len(data)+2)
	out = append(out, "data: "...)
	out = append(out, data...)
	out = append(out, '\n', '\n')
	return out
}
