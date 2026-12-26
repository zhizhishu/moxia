package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

type compactionSnapshotState struct {
	usedCompactionMeta []bool
	preCompleted       map[int]bool
	usedCompleted      map[int]bool
	emittedTools       map[int]bool
}

func newCompactionSnapshotState(i *ResponseInbound, delta *model.Message) *compactionSnapshotState {
	state := &compactionSnapshotState{
		usedCompactionMeta: make([]bool, len(delta.ResponsesCompactionItemSlots)),
		preCompleted:       make(map[int]bool, len(i.completedItems)),
		usedCompleted:      make(map[int]bool),
		emittedTools:       make(map[int]bool),
	}
	for idx := range i.completedItems {
		state.preCompleted[idx] = true
	}
	return state
}

// handleCompactionSnapshotSlots rebuilds the client-facing SSE lifecycle for a
// terminal Responses snapshot that carries compaction items. Every source slot
// is emitted in order, preserving message boundaries around compaction items
// instead of flattening A/B into one AB message followed by the compaction.
func (i *ResponseInbound) handleCompactionSnapshotSlots(delta *model.Message, contentIsStillInsideRun bool) [][]byte {
	i.ensureCompactionState()
	state := newCompactionSnapshotState(i, delta)
	var events [][]byte
	for _, slot := range delta.ResponsesOutputSlots {
		switch slot.Kind {
		case "message":
			events = append(events, i.emitSnapshotMessageSlot(slot, state)...)
		case "reasoning":
			events = append(events, i.emitSnapshotReasoningSlot(slot, state)...)
		case "compaction":
			events = append(events, i.emitSnapshotCompactionSlot(slot, delta, state)...)
		case "tool_call":
			events = append(events, i.emitSnapshotToolSlot(slot, delta, state)...)
		case "image":
			events = append(events, i.emitSnapshotImageSlot(slot, delta, state)...)
		case "web_search":
			events = append(events, i.emitSnapshotWebSearchSlot(slot)...)
		}
	}
	if contentIsStillInsideRun && len(delta.ToolCalls) > 0 {
		var leftovers []model.ToolCall
		for _, tc := range delta.ToolCalls {
			if state.emittedTools[tc.Index] {
				continue
			}
			state.emittedTools[tc.Index] = true
			leftovers = append(leftovers, tc)
		}
		if len(leftovers) > 0 {
			events = append(events, i.handleToolCalls(leftovers)...)
		}
	}
	return events
}

func (i *ResponseInbound) emitSnapshotMessageSlot(slot model.ResponsesOutputSlot, state *compactionSnapshotState) [][]byte {
	if i.messageItemID != "" && snapshotOpenMessageMatches(i, slot) {
		var events [][]byte
		current := i.accumulatedText.String()
		if slot.Text != "" && strings.HasPrefix(slot.Text, current) && len(slot.Text) > len(current) {
			// Same item identity with a fuller terminal snapshot: emit only the
			// suffix that has not reached the client yet before closing it.
			events = append(events, i.emitTextContent(slot.Text[len(current):])...)
		}
		events = append(events, i.closeMessageItem()...)
		return events
	}
	if i.snapshotCompletedItemMatches(slot, state, "message") {
		return nil
	}
	var events [][]byte
	events = append(events, i.closeReasoningItem()...)
	events = append(events, i.closeMessageItem()...)
	i.messageUpstreamID = ""
	if slot.ItemID != nil {
		i.messageUpstreamID = strings.TrimSpace(*slot.ItemID)
	}
	i.messagePhase = slot.Phase
	i.messageAnnotations = nil
	i.messageAnnotationIndex = 0
	events = append(events, i.emitTextContent(slot.Text)...)
	if len(slot.Annotations) > 0 {
		events = append(events, i.handleAnnotations(slot.Annotations)...)
	}
	events = append(events, i.closeMessageItem()...)
	return events
}

func snapshotOpenMessageMatches(i *ResponseInbound, slot model.ResponsesOutputSlot) bool {
	openUpstreamID := strings.TrimSpace(i.messageOpenUpstreamID)
	openItemID := strings.TrimSpace(i.messageItemID)
	if id := slotItemID(slot); id != "" {
		if (openUpstreamID != "" && id == openUpstreamID) || (openItemID != "" && id == openItemID) {
			return true
		}
		if openUpstreamID != "" || openItemID != "" {
			// Both sides carry a non-empty ID and they differ: never fall back
			// to text matching across item identities.
			return false
		}
	}
	return slot.Text != "" && i.accumulatedText.String() == slot.Text
}

func (i *ResponseInbound) emitSnapshotReasoningSlot(slot model.ResponsesOutputSlot, state *compactionSnapshotState) [][]byte {
	if i.reasoningItemID != "" {
		textMatch := slot.Text != "" && i.accumulatedReasoning.String() == slot.Text
		sigMatch := slot.Signature != "" && i.reasoningSignature == slot.Signature
		if textMatch || sigMatch {
			if slot.Signature != "" {
				i.reasoningSignature = slot.Signature
			}
			return i.closeReasoningItem()
		}
	}
	if i.snapshotCompletedItemMatches(slot, state, "reasoning") {
		return nil
	}
	var events [][]byte
	events = append(events, i.closeReasoningItem()...)
	events = append(events, i.closeMessageItem()...)
	if slot.Text != "" {
		text := slot.Text
		events = append(events, i.handleReasoningContent(&text)...)
	} else if slot.Signature != "" {
		empty := ""
		events = append(events, i.handleReasoningContent(&empty)...)
	}
	if slot.Signature != "" && i.reasoningItemID != "" {
		i.reasoningSignature = slot.Signature
	}
	if i.reasoningItemID != "" {
		events = append(events, i.closeReasoningItem()...)
	}
	return events
}

func compactionItemsMatch(a, b json.RawMessage) bool {
	if len(bytes.TrimSpace(a)) == 0 || len(bytes.TrimSpace(b)) == 0 {
		return false
	}
	return compactionItemIdentity(a) == compactionItemIdentity(b)
}

func (i *ResponseInbound) emitSnapshotCompactionSlot(slot model.ResponsesOutputSlot, delta *model.Message, state *compactionSnapshotState) [][]byte {
	item, _, ok := rawToCompactionItem(slot.Raw)
	if !ok {
		return nil
	}
	id := compactionRawID(slot.Raw)
	if i.snapshotCompletedCompactionMatches(slot.Raw, id, state) {
		return nil
	}
	var meta model.ResponsesCompactionSlot
	hasMeta := false
	for n := range delta.ResponsesCompactionItemSlots {
		if state.usedCompactionMeta[n] {
			continue
		}
		if compactionItemsMatch(delta.ResponsesCompactionItemSlots[n].ItemRaw, slot.Raw) {
			state.usedCompactionMeta[n] = true
			meta = delta.ResponsesCompactionItemSlots[n]
			hasMeta = true
			break
		}
	}
	identity := compactionItemIdentity(slot.Raw)
	var key string
	switch {
	case id != "":
		key = "id:" + id
	case hasMeta:
		key = i.resolveAnonymousCompactionKey(inboundCompactionLifecycleKey("", meta.SourceSlot, meta.OutputIndex, meta.HasOutputIndex, ""), identity)
		if key == "" {
			key = fmt.Sprintf("item:%s#%d", identity, len(i.compactionOutputIdx))
		}
	default:
		key = i.resolveAnonymousCompactionKey("", identity)
		if key == "" {
			key = fmt.Sprintf("item:%s#%d", identity, len(i.compactionOutputIdx))
		}
	}
	if i.compactionDone[key] {
		return nil
	}
	out := i.emitCompactionDone(key, item)
	i.compactionDone[key] = true
	return out
}

func (i *ResponseInbound) snapshotCompletedCompactionMatches(raw json.RawMessage, id string, state *compactionSnapshotState) bool {
	for _, idx := range snapshotCompletedIndexes(state) {
		item := i.completedItems[idx]
		itemType := strings.TrimSpace(item.Type)
		if itemType == "" {
			if parsed, _, ok := rawToCompactionItem(item.Raw); ok {
				itemType = parsed.Type
				if itemType == "" {
					var header struct {
						ID   string `json:"id"`
						Type string `json:"type"`
					}
					if json.Unmarshal(item.Raw, &header) == nil {
						itemType = header.Type
					}
				}
			}
		}
		if !isResponsesCompactionType(itemType) {
			continue
		}
		itemID := strings.TrimSpace(item.ID)
		if itemID == "" {
			var header struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(item.Raw, &header) == nil {
				itemID = strings.TrimSpace(header.ID)
			}
		}
		if id != "" && itemID == id {
			state.usedCompleted[idx] = true
			return true
		}
		if id == "" && len(item.Raw) > 0 && compactionItemsMatch(item.Raw, raw) {
			state.usedCompleted[idx] = true
			return true
		}
	}
	return false
}

func snapshotCompletedIndexes(state *compactionSnapshotState) []int {
	indexes := make([]int, 0, len(state.preCompleted))
	for idx := range state.preCompleted {
		if !state.usedCompleted[idx] {
			indexes = append(indexes, idx)
		}
	}
	sort.Ints(indexes)
	return indexes
}

func (i *ResponseInbound) snapshotCompletedItemMatches(slot model.ResponsesOutputSlot, state *compactionSnapshotState, kind string) bool {
	for _, idx := range snapshotCompletedIndexes(state) {
		item := i.completedItems[idx]
		switch kind {
		case "message":
			if item.Type != "message" {
				continue
			}
			slotID := slotItemID(slot)
			itemID := strings.TrimSpace(item.ID)
			if slotID != "" && itemID != "" {
				if slotID == itemID {
					state.usedCompleted[idx] = true
					return true
				}
				// Different non-empty IDs are distinct items even when the text
				// is identical; never match them by text fallback.
				continue
			}
			if slot.Text != "" && responsesItemPlainText(item) == slot.Text {
				state.usedCompleted[idx] = true
				return true
			}
		case "reasoning":
			if item.Type != "reasoning" {
				continue
			}
			text := responsesReasoningItemPlainText(item)
			if slot.Signature != "" && item.EncryptedContent != nil && *item.EncryptedContent == slot.Signature {
				state.usedCompleted[idx] = true
				return true
			}
			if slot.Text != "" && text == slot.Text {
				state.usedCompleted[idx] = true
				return true
			}
		}
	}
	return false
}

func responsesItemPlainText(item ResponsesItem) string {
	if item.Content == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range item.Content.Items {
		if part.Type == "output_text" && part.Text != nil {
			b.WriteString(*part.Text)
		}
	}
	return b.String()
}

func responsesReasoningItemPlainText(item ResponsesItem) string {
	var b strings.Builder
	for _, part := range item.Summary {
		b.WriteString(part.Text)
	}
	return b.String()
}

func (i *ResponseInbound) emitSnapshotToolSlot(slot model.ResponsesOutputSlot, delta *model.Message, state *compactionSnapshotState) [][]byte {
	for _, tc := range delta.ToolCalls {
		if tc.Index != slot.Index || state.emittedTools[tc.Index] {
			continue
		}
		state.emittedTools[tc.Index] = true
		return i.handleToolCalls([]model.ToolCall{tc})
	}
	return nil
}

func (i *ResponseInbound) emitSnapshotImageSlot(slot model.ResponsesOutputSlot, delta *model.Message, state *compactionSnapshotState) [][]byte {
	var parts []model.MessageContentPart
	for _, part := range delta.Content.MultipleContent {
		if part.ResponsesImage != nil && part.ResponsesImage.Index == slot.Index {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return i.handleImageContent(parts)
}

func (i *ResponseInbound) emitSnapshotWebSearchSlot(slot model.ResponsesOutputSlot) [][]byte {
	if len(slot.Raw) == 0 {
		return nil
	}
	return i.handleWebSearchEvents(nil, []json.RawMessage{slot.Raw})
}
