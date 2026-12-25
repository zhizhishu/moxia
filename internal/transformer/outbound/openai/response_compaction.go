package openai

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func isResponsesCompactionItemType(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "compaction", "compaction_summary":
		return true
	default:
		return false
	}
}

// extractResponsesCompactionItemRaw keeps the complete opaque compaction item
// (encrypted_content plus any provider extension) without rebuilding it.
func extractResponsesCompactionItemRaw(item ResponsesItem) json.RawMessage {
	if !isResponsesCompactionItemType(item.Type) {
		return nil
	}
	if len(item.Raw) != 0 {
		return cloneRawMessage(item.Raw)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return nil
	}
	return raw
}

// responsesCompactionItemKey is the content/identity key used only as a legacy
// fallback when an event carries no SourceSlot. With an ID it is the ID; without
// one it is the exact JSON bytes.
func responsesCompactionItemKey(item ResponsesItem) string {
	if id := strings.TrimSpace(item.ID); id != "" {
		return "id:" + id
	}
	if len(item.Raw) != 0 {
		return "raw:" + string(item.Raw)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return ""
	}
	return "raw:" + string(raw)
}

func responsesCompactionSlotKey(outputIndex int, hasOutputIndex bool, itemKey string) string {
	if hasOutputIndex {
		return fmt.Sprintf("idx:%d", outputIndex)
	}
	if itemKey != "" {
		return "item:" + itemKey
	}
	return ""
}

// ResetResponseState clears per-response streaming state while preserving the
// request-time serialization flag. Serial key rotation reuses one outbound
// adapter for a channel, so every actual response starts with an empty dedup
// table and item lifecycle map.
func (o *ResponseOutbound) ResetResponseState() {
	if o == nil {
		return
	}
	skip := o.skipResponseMetadata
	*o = ResponseOutbound{skipResponseMetadata: skip}
}

func (o *ResponseOutbound) ensureCompactionState() {
	if o.compactionDone == nil {
		o.compactionDone = make(map[string]bool)
	}
	if o.compactionAnnounced == nil {
		o.compactionAnnounced = make(map[string]bool)
	}
	if o.compactionDoneSlots == nil {
		o.compactionDoneSlots = make(map[int]bool)
	}
	if o.compactionDoneKeys == nil {
		o.compactionDoneKeys = make(map[string]bool)
	}
	if o.compactionSourceByID == nil {
		o.compactionSourceByID = make(map[string]string)
	}
	if o.compactionPendingAnon == nil {
		o.compactionPendingAnon = make(map[string][]string)
	}
	if o.compactionDoneAnonRaw == nil {
		o.compactionDoneAnonRaw = make(map[string]int)
	}
}

func (o *ResponseOutbound) allocateCompactionAnonSlot() string {
	o.compactionAnonSeq++
	return fmt.Sprintf("anon:%d", o.compactionAnonSeq)
}

// resolveCompactionSourceSlot assigns a stable one-to-one source lifecycle key
// to one upstream compaction item. Explicit output_index, item ID and occurrence
// order are kept separate: a no-index item never aliases upstream index 0, and
// two distinct anonymous items with identical content are never merged.
func (o *ResponseOutbound) resolveCompactionSourceSlot(streamEvent *ResponsesStreamEvent, raw []byte) (sourceSlot, rawKey string) {
	o.ensureCompactionState()
	rawKey = string(raw)
	id := ""
	if streamEvent != nil && streamEvent.Item != nil {
		id = strings.TrimSpace(streamEvent.Item.ID)
	}
	if id != "" {
		if mapped, ok := o.compactionSourceByID[id]; ok {
			return mapped, rawKey
		}
	}
	if streamEvent != nil && streamEvent.OutputIndexPresent {
		key := fmt.Sprintf("idx:%d", streamEvent.OutputIndex)
		if id != "" {
			o.compactionSourceByID[id] = key
		}
		return key, rawKey
	}
	if id != "" {
		key := "id:" + id
		o.compactionSourceByID[id] = key
		return key, rawKey
	}
	isDone := streamEvent != nil && streamEvent.Type == "response.output_item.done"
	if isDone {
		if pending := o.compactionPendingAnon[rawKey]; len(pending) > 0 {
			key := pending[0]
			o.compactionPendingAnon[rawKey] = pending[1:]
			return key, rawKey
		}
		return o.allocateCompactionAnonSlot(), rawKey
	}
	key := o.allocateCompactionAnonSlot()
	o.compactionPendingAnon[rawKey] = append(o.compactionPendingAnon[rawKey], key)
	return key, rawKey
}

func handleCompactionStreamEvent(o *ResponseOutbound, streamEvent *ResponsesStreamEvent, resp *model.InternalLLMResponse) (*model.InternalLLMResponse, bool) {
	if streamEvent.Type != "response.output_item.added" && streamEvent.Type != "response.output_item.done" {
		return nil, false
	}
	if streamEvent.Item == nil || !isResponsesCompactionItemType(streamEvent.Item.Type) {
		return nil, false
	}
	if o.skipResponseMetadata {
		return nil, true
	}
	raw := extractResponsesCompactionItemRaw(*streamEvent.Item)
	if len(raw) == 0 {
		return nil, true
	}
	sourceSlot, rawKey := o.resolveCompactionSourceSlot(streamEvent, raw)
	if sourceSlot == "" {
		return nil, true
	}
	isDone := streamEvent.Type == "response.output_item.done"
	if isDone {
		if o.compactionDone[sourceSlot] {
			return nil, true
		}
	} else if o.compactionAnnounced[sourceSlot] {
		return nil, true
	}

	delta := &model.Message{Role: "assistant"}
	delta.ResponsesCompactionEvents = []model.ResponsesCompactionEvent{{
		Type:               strings.TrimPrefix(streamEvent.Type, "response."),
		OutputIndex:        streamEvent.OutputIndex,
		OutputIndexPresent: streamEvent.OutputIndexPresent,
		ItemRaw:            raw,
		SourceSlot:         sourceSlot,
	}}
	if isDone {
		o.compactionDone[sourceSlot] = true
		id := strings.TrimSpace(streamEvent.Item.ID)
		if id != "" {
			o.compactionDoneKeys[id] = true
		}
		switch {
		case strings.HasPrefix(sourceSlot, "idx:"):
			if id == "" {
				if idx, err := strconv.Atoi(strings.TrimPrefix(sourceSlot, "idx:")); err == nil {
					o.compactionDoneSlots[idx] = true
				}
				o.compactionDoneAnonRaw[rawKey]++
			}
		case strings.HasPrefix(sourceSlot, "id:"):
			o.compactionDoneKeys[strings.TrimPrefix(sourceSlot, "id:")] = true
		default:
			o.compactionDoneAnonRaw[rawKey]++
		}
		delta.ResponsesCompactionItems = []json.RawMessage{raw}
		delta.ResponsesCompactionItemSlots = []model.ResponsesCompactionSlot{{
			OutputIndex:    streamEvent.OutputIndex,
			HasOutputIndex: streamEvent.OutputIndexPresent,
			ItemRaw:        cloneRawMessage(raw),
			SourceSlot:     sourceSlot,
		}}
	} else {
		o.compactionAnnounced[sourceSlot] = true
	}
	resp.Choices = []model.Choice{{Index: 0, Delta: delta}}
	return resp, true
}

// keepUnfinishedCompactions drops terminal-snapshot copies of compaction items
// whose output_item.done already streamed, keeping only snapshot-only items.
// Matching is one-to-one: explicit index slots, item IDs and anonymous raw
// occurrences are consumed exactly once, never collapsed by content alone.
func (o *ResponseOutbound) keepUnfinishedCompactions(output []ResponsesItem, message *model.Message) {
	o.ensureCompactionState()
	message.ResponsesCompactionItems = nil
	message.ResponsesCompactionItemSlots = nil
	for index, item := range output {
		if !isResponsesCompactionItemType(item.Type) {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id != "" {
			// Stable ID is the identity; the terminal output array may prepend or
			// reorder items, so the old streaming index is not comparable here.
			if mapped, ok := o.compactionSourceByID[id]; ok && o.compactionDone[mapped] {
				continue
			}
			if o.compactionDoneKeys != nil && o.compactionDoneKeys[id] {
				continue
			}
		} else {
			raw := extractResponsesCompactionItemRaw(item)
			if len(raw) == 0 {
				continue
			}
			rawKey := string(raw)
			if o.compactionDoneAnonRaw != nil && o.compactionDoneAnonRaw[rawKey] > 0 {
				o.compactionDoneAnonRaw[rawKey]--
				continue
			}
			// Anonymous items have no stable ID; only they may fall back to a
			// one-to-one positional match against a streamed explicit index.
			if o.compactionDoneSlots != nil && o.compactionDoneSlots[index] {
				delete(o.compactionDoneSlots, index)
				continue
			}
			slotKey := fmt.Sprintf("idx:%d", index)
			message.ResponsesCompactionItems = append(message.ResponsesCompactionItems, raw)
			message.ResponsesCompactionItemSlots = append(message.ResponsesCompactionItemSlots, model.ResponsesCompactionSlot{
				OutputIndex:    index,
				HasOutputIndex: true,
				ItemRaw:        cloneRawMessage(raw),
				SourceSlot:     slotKey,
			})
			continue
		}
		raw := extractResponsesCompactionItemRaw(item)
		if len(raw) == 0 {
			continue
		}
		slotKey := fmt.Sprintf("idx:%d", index)
		if mapped, ok := o.compactionSourceByID[id]; ok {
			slotKey = mapped
		} else {
			o.compactionSourceByID[id] = slotKey
		}
		message.ResponsesCompactionItems = append(message.ResponsesCompactionItems, raw)
		message.ResponsesCompactionItemSlots = append(message.ResponsesCompactionItemSlots, model.ResponsesCompactionSlot{
			OutputIndex:    index,
			HasOutputIndex: true,
			ItemRaw:        cloneRawMessage(raw),
			SourceSlot:     slotKey,
		})
	}
}
