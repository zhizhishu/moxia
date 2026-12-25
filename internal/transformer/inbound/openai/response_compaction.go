package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func isResponsesCompactionType(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "compaction", "compaction_summary":
		return true
	default:
		return false
	}
}

func rawToCompactionItem(raw json.RawMessage) (ResponsesItem, string, bool) {
	var header struct{ ID, Type string }
	if json.Unmarshal(raw, &header) != nil || !isResponsesCompactionType(header.Type) {
		return ResponsesItem{}, "", false
	}
	key := strings.TrimSpace(header.ID)
	if key == "" {
		key = string(bytes.TrimSpace(raw))
	}
	return ResponsesItem{Raw: bytes.Clone(raw)}, key, true
}

func inboundCompactionSlotKey(sourceSlot string, outputIndex int, hasOutputIndex bool, itemKey string) string {
	if source := strings.TrimSpace(sourceSlot); source != "" {
		return source
	}
	if hasOutputIndex {
		return fmt.Sprintf("idx:%d", outputIndex)
	}
	if itemKey != "" {
		return "item:" + itemKey
	}
	return ""
}

func (i *ResponseInbound) ensureCompactionState() {
	if i.compactionOutputIdx == nil {
		i.compactionOutputIdx = make(map[string]int)
	}
	if i.compactionAnnounced == nil {
		i.compactionAnnounced = make(map[string]bool)
	}
	if i.compactionDone == nil {
		i.compactionDone = make(map[string]bool)
	}
	if i.compactionIdentityByKey == nil {
		i.compactionIdentityByKey = make(map[string]string)
	}
	if i.compactionOpenAnon == nil {
		i.compactionOpenAnon = make(map[string][]string)
	}
}

// handleCompactionEvents is the legacy entry point kept for callers that have
// no slot metadata; events still carry output_index presence.
func (i *ResponseInbound) handleCompactionEvents(events []model.ResponsesCompactionEvent, items []json.RawMessage) [][]byte {
	return i.handleCompactionEventsWithSlots(events, items, nil)
}

func (i *ResponseInbound) handleCompactionEventsWithSlots(events []model.ResponsesCompactionEvent, items []json.RawMessage, slots []model.ResponsesCompactionSlot) [][]byte {
	i.ensureCompactionState()
	var out [][]byte
	for _, event := range events {
		if event.Type != "output_item.added" && event.Type != "output_item.done" {
			continue
		}
		item, identity, ok := rawToCompactionItem(event.ItemRaw)
		if !ok {
			continue
		}
		key := inboundCompactionLifecycleKey(compactionRawID(event.ItemRaw), event.SourceSlot, event.OutputIndex, event.OutputIndexPresent, identity)
		if key == "" {
			// No identity, source slot, or output_index presence: never silently
			// merge it with slot 0 or mark an ambiguous slot as completed.
			continue
		}
		if compactionRawID(event.ItemRaw) == "" && event.Type == "output_item.done" {
			key = i.resolveAnonymousCompactionKey(key, compactionItemIdentity(event.ItemRaw))
		}
		if i.compactionDone[key] {
			continue
		}
		if event.Type == "output_item.done" {
			out = append(out, i.emitCompactionDone(key, item)...)
			i.compactionDone[key] = true
			continue
		}
		if !i.compactionAnnounced[key] {
			out = append(out, i.emitCompactionAdded(key, item)...)
		}
	}
	for itemIndex, raw := range items {
		item, identity, ok := rawToCompactionItem(raw)
		if !ok {
			continue
		}
		sourceSlot := ""
		hasIdx := false
		idx := 0
		if itemIndex < len(slots) {
			sourceSlot = slots[itemIndex].SourceSlot
			if slots[itemIndex].HasOutputIndex {
				hasIdx = true
				idx = slots[itemIndex].OutputIndex
			}
		}
		key := inboundCompactionLifecycleKey(compactionRawID(raw), sourceSlot, idx, hasIdx, identity)
		if key == "" {
			continue
		}
		if compactionRawID(raw) == "" {
			key = i.resolveAnonymousCompactionKey(key, compactionItemIdentity(raw))
		}
		if i.compactionDone[key] {
			continue
		}
		out = append(out, i.emitCompactionDone(key, item)...)
		i.compactionDone[key] = true
	}
	return out
}

// compactionIndexFor maps one source item lifecycle key to a unique downstream
// output slot. Upstream output_index values are identities, not downstream
// slot numbers: allocating sequentially guarantees a no-index item and an
// upstream index-0 item never collide with an already-open message/tool slot.
func (i *ResponseInbound) compactionIndexFor(key string) int {
	if idx, ok := i.compactionOutputIdx[key]; ok {
		return idx
	}
	idx := i.allocOutputIndex()
	i.compactionOutputIdx[key] = idx
	return idx
}

func (i *ResponseInbound) emitCompactionAdded(key string, item ResponsesItem) [][]byte {
	var out [][]byte
	out = append(out, i.closeReasoningItem()...)
	out = append(out, i.closeMessageItem()...)
	idx := i.compactionIndexFor(key)
	i.compactionAnnounced[key] = true
	if compactionRawID(item.Raw) == "" {
		identity := compactionItemIdentity(item.Raw)
		if identity != "" {
			i.ensureCompactionState()
			i.compactionIdentityByKey[key] = identity
			i.compactionOpenAnon[identity] = append(i.compactionOpenAnon[identity], key)
		}
	}
	out = append(out, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.added",
		OutputIndex: &idx,
		Item:        &item,
	}))
	return out
}

func (i *ResponseInbound) emitCompactionDone(key string, item ResponsesItem) [][]byte {
	var out [][]byte
	if !i.compactionAnnounced[key] {
		out = append(out, i.closeReasoningItem()...)
		out = append(out, i.closeMessageItem()...)
		idx := i.compactionIndexFor(key)
		i.compactionAnnounced[key] = true
		added := item
		out = append(out, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.added",
			OutputIndex: &idx,
			Item:        &added,
		}))
	}
	idx := i.compactionIndexFor(key)
	out = append(out, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.done",
		OutputIndex: &idx,
		Item:        &item,
	}))
	i.dropOpenCompactionKey(key)
	return out
}
