package openai

import (
	"encoding/json"
	"fmt"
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
	if o.compactionOpenAnon == nil {
		o.compactionOpenAnon = make(map[string][]string)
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
	rawKey = compactionSemanticKey(raw)
	id := ""
	if streamEvent != nil && streamEvent.Item != nil {
		id = strings.TrimSpace(streamEvent.Item.ID)
	}
	if id != "" {
		if mapped, ok := o.compactionSourceByID[id]; ok {
			return mapped, rawKey
		}
		var key string
		if streamEvent != nil && streamEvent.OutputIndexPresent {
			key = fmt.Sprintf("idx:%d", streamEvent.OutputIndex)
		} else {
			key = "id:" + id
		}
		o.compactionSourceByID[id] = key
		return key, rawKey
	}
	isDone := streamEvent != nil && streamEvent.Type == "response.output_item.done"
	if !isDone {
		if streamEvent != nil && streamEvent.OutputIndexPresent {
			return fmt.Sprintf("idx:%d", streamEvent.OutputIndex), rawKey
		}
		key := o.allocateCompactionAnonSlot()
		if streamEvent != nil {
			pendingKey := compactionAnonPendingKey(rawKey, streamEvent.OutputIndex, streamEvent.OutputIndexPresent)
			o.compactionPendingAnon[pendingKey] = append(o.compactionPendingAnon[pendingKey], key)
		}
		return key, rawKey
	}
	if streamEvent != nil {
		var keys []string
		if streamEvent.OutputIndexPresent {
			keys = append(keys, compactionAnonPendingKey(rawKey, streamEvent.OutputIndex, true))
		}
		keys = append(keys, compactionAnonPendingKey(rawKey, 0, false))
		if key := o.popCompactionAnonPending(keys...); key != "" {
			return key, rawKey
		}
		if key := o.takeOpenCompactionAnon(rawKey); key != "" {
			o.removePendingCompactionAnonSlot(key)
			return key, rawKey
		}
		if streamEvent.OutputIndexPresent {
			return fmt.Sprintf("idx:%d", streamEvent.OutputIndex), rawKey
		}
	}
	return o.allocateCompactionAnonSlot(), rawKey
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
	id := strings.TrimSpace(streamEvent.Item.ID)
	lifecycle := compactionLifecycleKey(id, sourceSlot)
	isDone := streamEvent.Type == "response.output_item.done"
	if isDone {
		if o.compactionDone[lifecycle] {
			return nil, true
		}
	} else if o.compactionAnnounced[lifecycle] {
		return nil, true
	}
	if id == "" {
		if isDone {
			o.removeOpenCompactionAnon(rawKey, sourceSlot)
		} else {
			o.recordOpenCompactionAnon(rawKey, sourceSlot)
		}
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
		o.compactionDone[lifecycle] = true
		if id != "" {
			o.compactionDoneKeys[id] = true
		} else {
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
		o.compactionAnnounced[lifecycle] = true
	}
	resp.Choices = []model.Choice{{Index: 0, Delta: delta}}
	return resp, true
}

// keepUnfinishedCompactions drops terminal-snapshot copies of compaction items
// whose output_item.done already streamed, keeping only snapshot-only items.
// ID-bearing items match by ID; anonymous items match their raw content
// one-to-one, never by both raw content and display position.
func (o *ResponseOutbound) keepUnfinishedCompactions(output []ResponsesItem, message *model.Message) {
	o.ensureCompactionState()
	message.ResponsesCompactionItems = nil
	message.ResponsesCompactionItemSlots = nil

	// First pass: consume streamed anonymous done records one-to-one by raw
	// content, independent of the terminal snapshot's display positions.
	skipAnon := make(map[int]bool)
	remainingAnon := make(map[string]int, len(o.compactionDoneAnonRaw))
	for rawKey, count := range o.compactionDoneAnonRaw {
		if count > 0 {
			remainingAnon[rawKey] = count
		}
	}
	for index, item := range output {
		if !isResponsesCompactionItemType(item.Type) || strings.TrimSpace(item.ID) != "" {
			continue
		}
		raw := extractResponsesCompactionItemRaw(item)
		if len(raw) == 0 {
			continue
		}
		rawKey := compactionSemanticKey(raw)
		if remainingAnon[rawKey] > 0 {
			remainingAnon[rawKey]--
			skipAnon[index] = true
		}
	}
	o.compactionDoneAnonRaw = remainingAnon

	for index, item := range output {
		if !isResponsesCompactionItemType(item.Type) {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id != "" {
			if o.compactionDoneKeys[id] || o.compactionDone[compactionLifecycleKey(id, "")] {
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
			// Remember this snapshot-only item so a repeated terminal snapshot
			// does not emit the same compaction twice.
			o.compactionDoneKeys[id] = true
			o.compactionDone[compactionLifecycleKey(id, slotKey)] = true
			continue
		}
		if skipAnon[index] {
			continue
		}
		raw := extractResponsesCompactionItemRaw(item)
		if len(raw) == 0 {
			continue
		}
		rawKey := compactionSemanticKey(raw)
		slotKey := o.takeOpenCompactionAnon(rawKey)
		if slotKey == "" {
			slotKey = o.allocateCompactionAnonSlot()
		} else {
			o.removePendingCompactionAnonSlot(slotKey)
		}
		message.ResponsesCompactionItems = append(message.ResponsesCompactionItems, raw)
		message.ResponsesCompactionItemSlots = append(message.ResponsesCompactionItemSlots, model.ResponsesCompactionSlot{
			OutputIndex:    index,
			HasOutputIndex: true,
			ItemRaw:        cloneRawMessage(raw),
			SourceSlot:     slotKey,
		})
		o.compactionDoneAnonRaw[rawKey]++
		o.compactionDone[compactionLifecycleKey("", slotKey)] = true
	}
}
