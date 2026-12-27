package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// nativeResponsesStreamState carries the side state for the native
// Responses->Responses SSE passthrough. The relay still runs every upstream
// event through the normal outbound/inbound adapters (parsing, observation,
// aggregation, metering and error detection); this state only decides whether
// the original event wire can be forwarded instead of the adapter's rebuilt
// events, and falls back to the rebuilt bytes when projection is required.
const nativeResponsesDoneGracePeriod = 500 * time.Millisecond

type nativeResponsesStreamState struct {
	observer     interface{ ObserveNativeOutput([]byte) }
	active       bool
	terminalSeen bool
	emittedKeys  map[string]bool
	pending      []nativeResponsesPreludeChunk
	pendingBytes int
}

type nativeResponsesPreludeChunk struct {
	data []byte
	key  string
}

func newNativeResponsesStreamState(ra *relayAttempt, outAdapter model.Outbound) *nativeResponsesStreamState {
	if !ra.nativeResponsesStreamPassthroughEligible(outAdapter) {
		return nil
	}
	observer, _ := ra.inAdapter.(interface{ ObserveNativeOutput([]byte) })
	return &nativeResponsesStreamState{active: true, emittedKeys: make(map[string]bool), observer: observer}
}

func (ra *relayAttempt) nativeResponsesStreamPassthroughEligible(outAdapter model.Outbound) bool {
	if ra == nil || ra.inboundType != inbound.InboundTypeOpenAIResponse {
		return false
	}
	if _, ok := outAdapter.(*openaiOutbound.ResponseOutbound); !ok || ra.responsesDowngradedToChat {
		return false
	}
	// Redaction restore, model/ID projection and error frames stay on the
	// existing rebuilt path whenever an attempt is protecting client content.
	if ra.redactSession != nil || ra.redactApplied {
		return false
	}
	return ra.internalRequest != nil && ra.internalRequest.RawAPIFormat == model.APIFormatOpenAIResponse
}

func (s *nativeResponsesStreamState) enabled() bool {
	return s != nil && s.active
}

func (s *nativeResponsesStreamState) disable() {
	if s == nil {
		return
	}
	s.active = false
	s.pending = nil
	s.pendingBytes = 0
}

func (s *nativeResponsesStreamState) markEmitted(key string, chunk []byte) {
	if s == nil || key == "" {
		return
	}
	if s.emittedKeys == nil {
		s.emittedKeys = make(map[string]bool)
	}
	s.emittedKeys[key] = true
	if s.observer != nil && strings.HasPrefix(key, "response.output_item.") {
		_, payload := parseClientSseEvent(string(chunk))
		s.observer.ObserveNativeOutput([]byte(payload))
	}
}

func (s *nativeResponsesStreamState) bufferPrelude(chunk []byte, key string, limit int, closeBody func()) error {
	if s == nil || len(chunk) == 0 {
		return nil
	}
	if s.pendingBytes+len(chunk) > limit {
		if closeBody != nil {
			closeBody()
		}
		return streamPreludeOverLimitError(limit)
	}
	s.pending = append(s.pending, nativeResponsesPreludeChunk{data: append([]byte(nil), chunk...), key: key})
	s.pendingBytes += len(chunk)
	return nil
}

func (s *nativeResponsesStreamState) takePendingPrelude() []byte {
	if s == nil || len(s.pending) == 0 {
		return nil
	}
	var out []byte
	for _, chunk := range s.pending {
		out = append(out, chunk.data...)
		s.markEmitted(chunk.key, chunk.data)
	}
	s.pending = nil
	s.pendingBytes = 0
	return out
}

func (s *nativeResponsesStreamState) filterFallback(data []byte) []byte {
	if s == nil || len(s.emittedKeys) == 0 || len(data) == 0 {
		return data
	}
	var out []byte
	for _, blob := range splitClientSseEvents(string(data)) {
		_, payload := parseClientSseEvent(blob)
		if payload != "" && strings.TrimSpace(payload) != "[DONE]" {
			if key := nativeResponsesEventKey(payload); key != "" && s.emittedKeys[key] {
				continue
			}
		}
		out = append(out, blob...)
		out = append(out, '\n', '\n')
	}
	return out
}

// streamPreludeBuffer holds the deferred-commit opener for both the rebuilt
// wire and the native Responses wire. The old bytes are always kept until
// commit so an event requiring projection can still fall back cleanly before
// anything reaches the client.
type streamPreludeBuffer struct {
	limit  int
	old    []byte
	native *nativeResponsesStreamState
	close  func()
}

func newStreamPreludeBuffer(limit int, closeBody func(), native *nativeResponsesStreamState) *streamPreludeBuffer {
	return &streamPreludeBuffer{limit: limit, native: native, close: closeBody}
}

func (b *streamPreludeBuffer) addOld(chunk []byte) error {
	if len(chunk) == 0 {
		return nil
	}
	if len(b.old)+len(chunk) > b.limit {
		if b.close != nil {
			b.close()
		}
		return streamPreludeOverLimitError(b.limit)
	}
	b.old = append(b.old, chunk...)
	return nil
}

func (b *streamPreludeBuffer) addNative(chunk []byte, key string) error {
	if b.native == nil || !b.native.active {
		return nil
	}
	return b.native.bufferPrelude(chunk, key, b.limit, b.close)
}

func (b *streamPreludeBuffer) commit() []byte {
	if b.native != nil && b.native.active {
		if native := b.native.takePendingPrelude(); len(native) > 0 {
			b.old = nil
			return native
		}
	}
	if b.native != nil {
		b.native.pending = nil
		b.native.pendingBytes = 0
	}
	data := b.old
	b.old = nil
	return data
}

func streamPreludeOverLimitError(limit int) *localRelayError {
	return &localRelayError{
		status:   http.StatusBadGateway,
		code:     "moxia_upstream_stream_error",
		strategy: "stream_prelude_over_limit;upstream_forwarded=false",
		message:  fmt.Sprintf("upstream stream opener exceeded %d bytes without any content", limit),
	}
}

type nativeResponsesEventDecision struct {
	raw      []byte
	key      string
	terminal bool
	changed  bool
}

// decideNativeResponsesEvent returns ok=true only for a genuine, projection-
// free native Responses event. Web search, hosted image generation, non-empty
// annotations, error/failed/incomplete and response.done alias events stay on
// the rebuilt path because they require synthesis or compatibility projection.
func (ra *relayAttempt) nativeResponsesFrozenEnvelope(data string) *clientEnvelope {
	if ra == nil || ra.c == nil {
		return nil
	}
	rawID, rawCreated := nativeResponsesEventEnvelope(data)
	if rawID != "" || rawCreated > 0 {
		e := freezeClientEnvelope(ra.c, inbound.InboundTypeOpenAIResponse, ra.outAdapter, &model.InternalLLMResponse{ID: rawID, Created: rawCreated})
		return &e
	}
	if v, ok := ra.c.Get(clientEnvelopeKey); ok {
		if e, ok := v.(clientEnvelope); ok {
			return &e
		}
	}
	return nil
}

func (ra *relayAttempt) decideNativeResponsesEvent(eventType string, class streamEventClass, data string) (nativeResponsesEventDecision, bool, error) {
	if class.isDone || !nativeResponsesEventTypeAllowed(class.eventType) || !nativeResponsesEventPayloadAllowed(data) {
		return nativeResponsesEventDecision{}, false, nil
	}
	alias := ""
	if ra != nil && ra.relayRequest != nil {
		alias = strings.TrimSpace(ra.requestModel)
	}
	projected, changed, err := projectNativeResponsesEventDataFrozenKeep(data, alias, ra.nativeResponsesFrozenEnvelope(data), ra.keepNeverResponsesResponseIdentity())
	if err != nil {
		return nativeResponsesEventDecision{}, false, err
	}
	return nativeResponsesEventDecision{
		raw:      formatNativeResponsesSSE(eventType, []byte(projected)),
		key:      nativeResponsesEventKey(data),
		terminal: class.eventType == "response.completed",
		changed:  changed,
	}, true, nil
}

func nativeResponsesEventTypeAllowed(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.created", "response.in_progress",
		"response.output_item.added", "response.output_item.done",
		"response.content_part.added", "response.content_part.done",
		"response.output_text.delta", "response.output_text.done",
		"response.output_text.annotation.added",
		"response.function_call_arguments.delta", "response.function_call_arguments.done",
		"response.custom_tool_call_input.delta", "response.custom_tool_call_input.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
		"response.reasoning_summary_text.delta", "response.reasoning_summary_text.done",
		"response.reasoning_text.delta", "response.reasoning_text.done",
		"response.reasoning.delta", "response.reasoning.done",
		"response.completed":
		return true
	default:
		return false
	}
}

func nativeResponsesItemTypeAllowed(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "web_search_call", "image_generation_call":
		return false
	default:
		return true
	}
}

func nativeResponsesEventPayloadAllowed(data string) bool {
	var probe struct {
		Error json.RawMessage `json:"error"`
		Item  *struct {
			Type    string `json:"type"`
			Content []struct {
				Annotations json.RawMessage `json:"annotations"`
			} `json:"content"`
		} `json:"item"`
		Response *struct {
			Error  json.RawMessage `json:"error"`
			Output []struct {
				Type    string `json:"type"`
				Content []struct {
					Annotations json.RawMessage `json:"annotations"`
				} `json:"content"`
			} `json:"output"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(data), &probe); err != nil {
		return false
	}
	if nativeResponsesRawJSONPresent(probe.Error) || (probe.Response != nil && nativeResponsesRawJSONPresent(probe.Response.Error)) {
		return false
	}
	if probe.Item != nil {
		if !nativeResponsesItemTypeAllowedProbe(probe.Item.Type) || nativeResponsesAnnotationsPresent(probe.Item.Content) {
			return false
		}
	}
	if probe.Response != nil {
		for _, item := range probe.Response.Output {
			if !nativeResponsesItemTypeAllowed(item.Type) || nativeResponsesAnnotationsPresent(item.Content) {
				return false
			}
		}
	}
	return true
}

func nativeResponsesRawJSONPresent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func nativeResponsesItemTypeAllowedProbe(itemType string) bool {
	if strings.TrimSpace(itemType) == "" {
		return false
	}
	return nativeResponsesItemTypeAllowed(itemType)
}

func nativeResponsesAnnotationsPresent(parts []struct {
	Annotations json.RawMessage `json:"annotations"`
}) bool {
	for _, part := range parts {
		trimmed := bytes.TrimSpace(part.Annotations)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("[]")) {
			continue
		}
		var annotations []json.RawMessage
		if err := json.Unmarshal(trimmed, &annotations); err == nil {
			if len(annotations) == 0 {
				continue
			}
		}
		return true
	}
	return false
}

func formatNativeResponsesSSE(eventType string, data []byte) []byte {
	var out bytes.Buffer
	if eventType != "" {
		out.WriteString("event: ")
		out.WriteString(eventType)
		out.WriteByte('\n')
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		out.WriteString("data: ")
		out.Write(line)
		out.WriteByte('\n')
	}
	out.WriteByte('\n')
	return out.Bytes()
}

func nativeResponsesEventKey(data string) string {
	var probe struct {
		Type            string `json:"type"`
		ItemID          string `json:"item_id"`
		OutputIndex     *int   `json:"output_index"`
		ContentIndex    *int   `json:"content_index"`
		SummaryIndex    *int   `json:"summary_index"`
		AnnotationIndex *int   `json:"annotation_index"`
		Item            *struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &probe); err != nil || probe.Type == "" {
		return ""
	}
	// Delta events repeat the same type/item/index key for every token; keeping
	// them out of the duplicate filter prevents a fallback after native mode is
	// disabled from dropping later deltas that share an earlier delta's key.
	if strings.HasSuffix(probe.Type, ".delta") {
		return ""
	}
	itemID := probe.ItemID
	if itemID == "" && probe.Item != nil {
		itemID = probe.Item.ID
	}
	return fmt.Sprintf("%s|%s|%d|%d|%d|%d", probe.Type, itemID,
		nativeIndexValue(probe.OutputIndex), nativeIndexValue(probe.ContentIndex),
		nativeIndexValue(probe.SummaryIndex), nativeIndexValue(probe.AnnotationIndex))
}

func nativeIndexValue(index *int) int {
	if index == nil {
		return -1
	}
	return *index
}

// streamTimer is a stoppable one-shot timer used by the native Responses
// passthrough to give a conforming upstream a brief chance to deliver its
// optional [DONE] sentinel after response.completed without delaying a
// provider that simply closes the stream.
type streamTimer struct {
	timer *time.Timer
	ch    <-chan time.Time
}

func newStreamTimer() *streamTimer {
	return &streamTimer{}
}

func (t *streamTimer) arm(d time.Duration) {
	if t.timer == nil {
		t.timer = time.NewTimer(d)
	} else {
		if !t.timer.Stop() {
			select {
			case <-t.timer.C:
			default:
			}
		}
		t.timer.Reset(d)
	}
	t.ch = t.timer.C
}

func (t *streamTimer) stop() {
	if t == nil || t.timer == nil {
		return
	}
	if !t.timer.Stop() {
		select {
		case <-t.timer.C:
		default:
		}
	}
	t.ch = nil
}

func (ra *relayAttempt) resolveNativeResponsesEvent(state *nativeResponsesStreamState, eventType string, class streamEventClass, raw string, isDone, committed bool, data []byte) ([]byte, string, []byte, error) {
	if state == nil {
		return nil, "", data, nil
	}
	if !state.enabled() {
		if committed && len(data) > 0 {
			data = state.filterFallback(data)
		}
		return nil, "", data, nil
	}
	var nativeChunk []byte
	var nativeKey string
	if isDone {
		if state.terminalSeen {
			nativeChunk = formatNativeResponsesSSE(eventType, []byte("[DONE]"))
		} else {
			state.disable()
		}
	} else if !class.isKeepalive(eventType) {
		decision, ok, err := ra.decideNativeResponsesEvent(eventType, class, raw)
		if err != nil {
			return nil, "", data, err
		}
		if ok {
			nativeChunk, nativeKey = decision.raw, decision.key
			if decision.terminal {
				state.terminalSeen = true
			}
		} else if class.eventType != "" {
			// From this point on use the existing protected fallback path for the
			// rest of the stream. The current event's rebuilt bytes are emitted as
			// as-is so a disallowed event can never be dropped by native dedup.
			state.disable()
			return nil, "", data, nil
		}
	}
	if !state.enabled() && committed && len(data) > 0 {
		data = state.filterFallback(data)
	}
	return nativeChunk, nativeKey, data, nil
}

func (ra *relayAttempt) flushRedactRestoreStream(writeStreamData func([]byte) error) error {
	tail, err := ra.redactFlushClientSse()
	if err != nil {
		log.Errorf("redact: flush restored stream tail failed: %v", err)
		return &localRelayError{
			status:   http.StatusBadGateway,
			code:     "moxia_upstream_stream_error",
			strategy: "stream_restore_error;upstream_forwarded=true",
			message:  fmt.Sprintf("failed to restore stream event: %v", err),
		}
	}
	if len(tail) > 0 {
		return writeStreamData(tail)
	}
	return nil
}
