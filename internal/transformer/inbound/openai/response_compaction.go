package openai

import (
	"bytes"
	"encoding/json"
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

func (i *ResponseInbound) handleCompactionEvents(events []model.ResponsesCompactionEvent, items []json.RawMessage) [][]byte {
	if i.compactionOutputIdx == nil {
		i.compactionOutputIdx = make(map[string]int)
		i.compactionAnnounced = make(map[string]bool)
		i.compactionDone = make(map[string]bool)
	}
	var out [][]byte
	for _, event := range events {
		if event.Type != "output_item.added" && event.Type != "output_item.done" {
			continue
		}
		item, key, ok := rawToCompactionItem(event.ItemRaw)
		if !ok || i.compactionDone[key] {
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
	for _, raw := range items {
		item, key, ok := rawToCompactionItem(raw)
		if !ok || i.compactionDone[key] {
			continue
		}
		out = append(out, i.emitCompactionDone(key, item)...)
		i.compactionDone[key] = true
	}
	return out
}

func (i *ResponseInbound) emitCompactionAdded(key string, item ResponsesItem) [][]byte {
	var out [][]byte
	out = append(out, i.closeReasoningItem()...)
	out = append(out, i.closeMessageItem()...)
	idx := i.allocOutputIndex()
	i.compactionOutputIdx[key] = idx
	i.compactionAnnounced[key] = true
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
		idx := i.allocOutputIndex()
		i.compactionOutputIdx[key] = idx
		i.compactionAnnounced[key] = true
		added := item
		out = append(out, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.added",
			OutputIndex: &idx,
			Item:        &added,
		}))
	}
	idx := i.compactionOutputIdx[key]
	out = append(out, i.enqueueEvent(&ResponsesStreamEvent{
		Type:        "response.output_item.done",
		OutputIndex: &idx,
		Item:        &item,
	}))
	return out
}
