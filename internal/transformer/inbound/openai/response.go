package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// ResponseInbound implements the Inbound interface for OpenAI Responses API.
type ResponseInbound struct {
	// State tracking
	hasResponseCreated bool
	hasFinished        bool
	responseCompleted  bool

	// Response metadata
	responseID   string
	model        string
	createdAt    int64
	finishReason string

	sequenceNumber int

	// Per-type output-item slots. Each content type (reasoning / message / tool)
	// owns its OWN item id + output_index and finalizes independently: there is no
	// shared "current item" a later type could clobber, and opening one type never
	// force-closes an unrelated type. Mirrors new-api's ChatToResponsesStreamState
	// and sub2api's ChatCompletionsToResponsesStreamState, both immune to the "delta
	// without an active item" family (empty tool id; reasoning interleaved with a
	// still-open tool). reasoning/message re-open per contiguous run (a claude turn
	// interleaves several thinking blocks, each carrying its own signature); parallel
	// tool items stay open together and all close at the finish boundary.
	//
	// nextOutputIndex hands out sequential output_index values in the order items are
	// first opened (see allocOutputIndex).
	nextOutputIndex int

	// reasoning slot — empty id means no reasoning item is currently open.
	reasoningItemID      string
	reasoningOutputIdx   int
	accumulatedReasoning strings.Builder
	// reasoningSignature holds claude's thinking.signature (delivered by the anthropic outbound
	// as a signature_delta -> Delta.ReasoningSignature chunk) so closeReasoningItem can surface
	// it back to the codex client as reasoning.encrypted_content, letting the next turn replay it
	// upstream. Empty when the upstream sent no signature. Reset per reasoning item so each
	// interleaved thinking block round-trips its OWN signature, never a leaked sibling one.
	reasoningSignature string

	// message slot — empty id means no message item is currently open.
	messageItemID    string
	messageOutputIdx int
	contentPartOpen  bool
	accumulatedText  strings.Builder
	// messagePhase carries the `phase` of the upstream message item (e.g.
	// "commentary"); re-emitted on the client-facing message item so a
	// same-protocol Responses client replays it on the next turn.
	messagePhase *string

	// messageUpstreamID carries the upstream Responses message item's own id
	// (e.g. "msg_0e71a8f0..."), captured from the message item's output_item.added
	// (see the Responses outbound parse). When non-empty, emitTextContent opens the
	// client-facing message item with this id so the client replays the upstream's
	// own id format on the next turn; empty falls back to generateMessageItemID.
	// Cleared alongside messageItemID so a later message item never inherits a
	// stale upstream id.
	messageUpstreamID string
	// messageOpenUpstreamID freezes the upstream id captured when the current
	// message item was opened, so a later terminal snapshot cannot re-key an
	// already-open message onto a different upstream id.
	messageOpenUpstreamID string

	// Annotations may precede the first text delta; emit them once the part opens.
	messageAnnotations     []ResponsesAnnotation
	messageAnnotationIndex int

	// Search progress can omit item_id and carry only the upstream output_index.
	webSearchOutputIdx   map[string]int
	webSearchItemIDByIdx map[int]string
	webSearchAnnounced   map[string]bool
	webSearchDone        map[string]bool

	// Opaque V2 compaction output items use their own lifecycle slots.
	compactionOutputIdx map[string]int
	compactionAnnounced map[string]bool
	compactionDone      map[string]bool
	// compactionIdentityByKey and compactionOpenAnon track anonymous items
	// announced but not yet done, so a terminal snapshot closes the original
	// slot by semantic identity instead of opening a duplicate slot.
	compactionIdentityByKey map[string]string
	compactionOpenAnon      map[string][]string

	// glmInlineBuffer holds a GLM text run that is turning into inline tool call
	// markup. GLM upstreams emit tool calls as literal text markup split across
	// stream chunks, so the run must be withheld until the markup closes — streaming
	// each fragment would leak "<tool_" to the client and leave nothing to parse.
	// Only ever non-empty for GLM models (see modelUsesGLMInlineToolCalls).
	glmInlineBuffer strings.Builder

	// Tool call slots. toolCallItemID is the streaming lifecycle handle: announced
	// once on output_item.added, immutable, referenced by every delta/done. The
	// call_id (the semantic identity the codex client pairs the tool result on next
	// turn) is tracked separately on toolCalls[idx].ID, so a real upstream id arriving
	// in a LATER frame updates the pairing key without invalidating the already
	// announced item id. Mirrors sub2api's split of ToolItemIDs vs ToolCalls[idx].ID.
	toolCalls           map[int]*model.ToolCall
	toolCallItemStarted map[int]bool
	toolCallItemID      map[int]string
	toolCallOutputIndex map[int]int
	// One synthesized id per deprecated function_call stream. The emitted SSE,
	// terminal item, and aggregated transcript must all share the same pairing id.
	legacyFunctionCallIDByChoice map[int]string
	// modernToolCallSeenByChoice records that a choice already received native
	// tool_calls (or a same-chunk modern+legacy pair). A later pure legacy
	// function_call on that choice must only be stripped — re-injecting at
	// index 0 would clobber the modern call id and concatenate arguments into
	// invalid JSON across stream chunks.
	modernToolCallSeenByChoice map[int]bool
	// toolCallArgs buffers each tool call's streamed argument fragments. Growing
	// toolCalls[idx].Function.Arguments with `+=` re-copies the whole accumulated
	// payload on every fragment (O(total²) for a large tool call); the builder
	// appends, and Function.Arguments is refreshed from it so every reader still
	// sees the same complete string.
	toolCallArgs map[int]*strings.Builder
	// finalizedToolIndexes prevents a late namespace-only delta from reopening an
	// already-finalized tool item as a duplicate added/done pair.
	finalizedToolIndexes map[int]bool

	// Finalized output items keyed by output_index, captured as each
	// response.output_item.done is emitted, so the terminal response.completed event
	// can carry the full output array. The OpenAI Responses API requires
	// response.completed.response.output to hold the final items; SDK clients (and
	// Cherry Studio) read it to get the result. Streaming used to send output:[]
	// there, so those clients saw zero function_calls and stopped after a tool call
	// instead of executing it. Keyed (not appended) because items now finalize out of
	// index order — a message can close at the finish boundary after a later reasoning
	// item already closed — and finalOutputItems must emit them in output_index order.
	completedItems map[int]ResponsesItem

	// Usage tracking
	usage *model.Usage

	// sawContentAfterFinish records that a text / reasoning / tool delta arrived in a
	// chunk strictly after the one that first carried a finish_reason (i.e. hasFinished
	// was already true in an earlier chunk). Some upstreams keep sending trailing text or
	// repeated finish frames after the initial finish. Once this is set, the terminal
	// response event is withheld until the transport really ends ([DONE] / TransformStreamEnd),
	// so the remaining content still flows.
	sawContentAfterFinish bool

	// Stream chunks storage for aggregation
	streamChunks []*model.InternalLLMResponse
	// storedResponse stores the non-stream response
	storedResponse *model.InternalLLMResponse

	// clientToolTypeByToolName maps an inbound request's tool name to its original
	// OpenAI Responses "type" (e.g. "mcp_tool_call"). The chat upstream only
	// understands type=function, so mcp_tool_call tool definitions are flattened to a
	// function tool for chat completions (see convertToolsToInternal). On the way
	// back, a chat tool_call whose function.name appears here MUST be re-emitted as an
	// mcp_tool_call item, not a generic function_call — the codex/cursor client
	// routes the call by item.type to its MCP handler. Populated in TransformRequest.
	clientToolTypeByToolName map[string]string
}

// ResetStreamAggregation drops all per-response streaming/aggregation state so this
// adapter can transform a fresh upstream attempt without leaking the previous one's
// chunks. The forced non-stream aggregate path shares one inbound adapter across every
// channel/key retry (relayRequest.inAdapter); a failed attempt that produced partial
// content would otherwise be concatenated into the successful failover attempt's
// aggregated body. The zero value equals a freshly constructed &ResponseInbound{} (the
// setup path builds it that way) and TransformRequest keeps no request-level state on
// the adapter, so resetting to zero is a complete, safe fresh start.
func (i *ResponseInbound) ResetStreamAggregation() {
	*i = ResponseInbound{}
}

// allocOutputIndex returns the next output_index and records that an item claimed
// it, so slots opened in interleaved order still get monotonically increasing,
// non-colliding indexes.
func (i *ResponseInbound) allocOutputIndex() int {
	idx := i.nextOutputIndex
	i.nextOutputIndex++
	return idx
}

func (i *ResponseInbound) TransformRequest(ctx context.Context, body []byte) (*model.InternalLLMRequest, error) {
	var req ResponsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("failed to decode responses api request: %w", err)
	}

	if req.Model == "" {
		return nil, fmt.Errorf("model is required")
	}

	// Record each tool's original Responses "type" (e.g. "mcp_tool_call") by
	// tool name so the response side (handleToolCalls) can re-emit an
	// mcp_tool_call item instead of a generic function_call when the chat upstream
	// (which only knows type=function) calls that tool. Populated only for tool
	// types that need to be round-tripped; bare function tool definitions carry no
	// entry (default = function_call behaviour).
	i.clientToolTypeByToolName = buildClientToolTypeByToolName(req.Tools)

	internalReq, err := convertToInternalRequest(&req)
	if err != nil {
		return nil, err
	}
	keyOrder := topLevelKeyOrder(body)
	for _, key := range keyOrder {
		if strings.TrimSpace(key) == "tools" {
			internalReq.ResponsesToolsPresent = true
			internalReq.ToolsPresent = true
			break
		}
	}
	// Image settings are help metadata for the image-generation bridge only.
	// Keep the original Responses input/tools shape for all other requests.
	if internalReq.IsImageGenerationRequest() {
		captureGeminiImageConfig(internalReq, body)
	}
	// Record the client's top-level key sequence so a same-protocol relay hands the
	// provider the same member order the client used. A genuine Codex CLI sends
	// `model, stream, input, ...`; the outbound struct's field order is not that.
	internalReq.ResponsesKeyOrder = keyOrder
	return internalReq, nil
}

// topLevelKeyOrder reports an object's top-level keys in the order they appear on the
// wire. It is decode-driven rather than text-searching, so a prompt containing `"stream":`
// can never be mistaken for a real top-level field.
func topLevelKeyOrder(data []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if delim, isDelim := tok.(json.Delim); !isDelim || delim != '{' {
		return nil
	}
	var keys []string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return keys
		}
		key, isString := keyTok.(string)
		if !isString {
			return keys
		}
		keys = append(keys, key)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return keys
		}
	}
	return keys
}

func (i *ResponseInbound) TransformResponse(ctx context.Context, response *model.InternalLLMResponse) ([]byte, error) {
	if response == nil {
		return nil, fmt.Errorf("response is nil")
	}

	// Guarantee a stable, non-empty response id so the client and octopus session
	// ownership see the same id. Without it, a previous_response_id continuation
	// from the next turn cannot match the recorded owner and history is dropped.
	if strings.TrimSpace(response.ID) == "" {
		if i.responseID == "" {
			i.responseID = generateResponseID()
		}
		response.ID = i.responseID
	}

	for choiceIndex := range response.Choices {
		choice := &response.Choices[choiceIndex]
		i.normalizeLegacyFunctionCallForResponses(choice.Message, choice.Index)
		i.normalizeLegacyFunctionCallForResponses(choice.Delta, choice.Index)
		// Re-mark chat tool_calls whose original inbound Responses type was
		// mcp_tool_call (flattened to type=function on the chat upstream). Without
		// this, the non-stream convertToResponsesAPIResponse below would emit a
		// generic function_call item the codex / cursor client cannot route to its
		// MCP handler. Mirrors the streaming handleToolCalls path.
		if choice.Message != nil {
			for toolCallIdx := range choice.Message.ToolCalls {
				i.normalizeClientToolCallType(&choice.Message.ToolCalls[toolCallIdx])
			}
		}
		if choice.Delta != nil {
			for toolCallIdx := range choice.Delta.ToolCalls {
				i.normalizeClientToolCallType(&choice.Delta.ToolCalls[toolCallIdx])
			}
		}
	}
	// Store the normalized response for later retrieval and billing.
	i.storedResponse = response

	// Convert to Responses API format
	resp := convertToResponsesAPIResponse(response)

	body, err := json.Marshal(resp)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal responses api response: %w", err)
	}

	return body, nil
}
