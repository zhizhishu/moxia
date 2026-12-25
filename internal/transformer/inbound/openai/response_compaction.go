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

func inboundCompactionSlotKey(outputIndex int, hasOutputIndex bool, itemKey string) string {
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
		i.compactionAnnounced = make(map[string]bool)
		i.compactionDone = make(map[string]bool)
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
		key := inboundCompactionSlotKey(event.OutputIndex, event.OutputIndexPresent, identity)
		if key == "" {
			// No identity and no output_index presence: never silently merge it
			// with slot 0 or mark an ambiguous slot as completed.
			continue
		}
		if i.compactionDone[key] {
			continue
		}
		if event.Type == "output_item.done" {
			idx, hasIdx := event.OutputIndex, event.OutputIndexPresent
			if !hasIdx {
				if stored, storedOK := i.compactionOutputIdx[key]; storedOK {
					idx, hasIdx = stored, true
				}
			}
			out = append(out, i.emitCompactionDone(key, item, idx, hasIdx)...)
			i.compactionDone[key] = true
			continue
		}
		if !i.compactionAnnounced[key] {
			out = append(out, i.emitCompactionAdded(key, item, event.OutputIndex, event.OutputIndexPresent)...)
		}
	}
	for itemIndex, raw := range items {
		item, identity, ok := rawToCompactionItem(raw)
		if !ok {
			continue
		}
		hasIdx := false
		idx := 0
		if itemIndex < len(slots) && slots[itemIndex].HasOutputIndex {
			hasIdx = true
			idx = slots[itemIndex].OutputIndex
		}
		key := inboundCompactionSlotKey(idx, hasIdx, identity)
		if key == "" {
			continue
		}
		if i.compactionDone[key] {
			continue
		}
		if hasIdx {
			out = append(out, i.emitCompactionDone(key, item, idx, true)...)
		} else {
			out = append(out, i.emitCompactionDone(key, item, 0, false)...)
		}
		i.compactionDone[key] = true
	}
	return out
}

func (i *ResponseInbound) compactionIndexFor(key string, requested int, hasRequested bool) int {
	if hasRequested {
		idx := requested
		if idx+1 > i.nextOutputIndex {
			i.nextOutputIndex = idx + 1
		}
		i.compactionOutputIdx[key] = idx
		return idx
	}
	if idx, ok := i.compactionOutputIdx[key]; ok {
		return idx
	}
	idx := i.allocOutputIndex()
	i.compactionOutputIdx[key] = idx
	return idx
}

func (i *ResponseInbound) emitCompactionAdded(key string, item ResponsesItem, requested int, hasRequested bool) [][]byte {
	var out [][]byte
	out = append(out, i.closeReasoningItem()...)
	out = append(out, i.closeMessageItem()...)
	idx := i.compactionIndexFor(key, requested, hasRequested)
	i.compactionAnnounced[key] = true
	out = append(out, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.added",
		OutputIndex: &idx,
		Item:        &item,
	}))
	return out
}

func (i *ResponseInbound) emitCompactionDone(key string, item ResponsesItem, requested int, hasRequested bool) [][]byte {
	var out [][]byte
	if !i.compactionAnnounced[key] {
		out = append(out, i.closeReasoningItem()...)
		out = append(out, i.closeMessageItem()...)
		idx := i.compactionIndexFor(key, requested, hasRequested)
		i.compactionAnnounced[key] = true
		added := item
		out = append(out, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.added",
			OutputIndex: &idx,
			Item:        &added,
		}))
	}
	idx, ok := i.compactionOutputIdx[key]
	if !ok {
		idx = i.compactionIndexFor(key, requested, hasRequested)
	}
	out = append(out, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.done",
		OutputIndex: &idx,
		Item:        &item,
	}))
	return out
}
