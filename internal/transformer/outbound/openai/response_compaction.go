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

// responsesCompactionItemKey is the content/identity key used only when the
// upstream event carries no output_index presence. With an ID it is the ID;
// without one it is the exact JSON bytes (never a reconstructed field order).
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
	itemKey := responsesCompactionItemKey(*streamEvent.Item)
	slotKey := responsesCompactionSlotKey(streamEvent.OutputIndex, streamEvent.OutputIndexPresent, itemKey)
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
	isDone := streamEvent.Type == "response.output_item.done"
	if isDone {
		if slotKey != "" && o.compactionDone[slotKey] {
			return nil, true
		}
	} else if slotKey != "" && o.compactionAnnounced[slotKey] {
		return nil, true
	}

	delta := &model.Message{Role: "assistant"}
	delta.ResponsesCompactionEvents = []model.ResponsesCompactionEvent{{
		Type:               strings.TrimPrefix(streamEvent.Type, "response."),
		OutputIndex:        streamEvent.OutputIndex,
		OutputIndexPresent: streamEvent.OutputIndexPresent,
		ItemRaw:            raw,
	}}
	if isDone {
		if slotKey != "" {
			o.compactionDone[slotKey] = true
		}
		if streamEvent.OutputIndexPresent {
			o.compactionDoneSlots[streamEvent.OutputIndex] = true
		} else if itemKey != "" {
			o.compactionDoneKeys[itemKey] = true
		}
		delta.ResponsesCompactionItems = []json.RawMessage{raw}
		delta.ResponsesCompactionItemSlots = []model.ResponsesCompactionSlot{{
			OutputIndex:    streamEvent.OutputIndex,
			HasOutputIndex: streamEvent.OutputIndexPresent,
			ItemRaw:        cloneRawMessage(raw),
		}}
	} else if slotKey != "" {
		o.compactionAnnounced[slotKey] = true
	}
	resp.Choices = []model.Choice{{Index: 0, Delta: delta}}
	return resp, true
}

// keepUnfinishedCompactions drops terminal-snapshot copies of compaction items
// whose output_item.done already streamed, keeping only snapshot-only items.
// Snapshot positions are output_index values; distinct slots with identical
// content are still kept as separate items.
func (o *ResponseOutbound) keepUnfinishedCompactions(output []ResponsesItem, message *model.Message) {
	message.ResponsesCompactionItems = nil
	message.ResponsesCompactionItemSlots = nil
	for index, item := range output {
		if !isResponsesCompactionItemType(item.Type) {
			continue
		}
		itemKey := responsesCompactionItemKey(item)
		if o.compactionDoneSlots != nil && o.compactionDoneSlots[index] {
			continue
		}
		if o.compactionDoneKeys != nil && itemKey != "" && o.compactionDoneKeys[itemKey] {
			continue
		}
		raw := extractResponsesCompactionItemRaw(item)
		if len(raw) == 0 {
			continue
		}
		message.ResponsesCompactionItems = append(message.ResponsesCompactionItems, raw)
		message.ResponsesCompactionItemSlots = append(message.ResponsesCompactionItemSlots, model.ResponsesCompactionSlot{
			OutputIndex:    index,
			HasOutputIndex: true,
			ItemRaw:        cloneRawMessage(raw),
		})
	}
}
