package openai

import (
	"encoding/json"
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

func responsesCompactionItemKey(item ResponsesItem) string {
	if id := strings.TrimSpace(item.ID); id != "" {
		return id
	}
	if len(item.Raw) != 0 {
		return string(item.Raw)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return ""
	}
	return string(raw)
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
	delta := &model.Message{Role: "assistant"}
	delta.ResponsesCompactionEvents = []model.ResponsesCompactionEvent{{
		Type:        strings.TrimPrefix(streamEvent.Type, "response."),
		OutputIndex: streamEvent.OutputIndex,
		ItemRaw:     raw,
	}}
	if streamEvent.Type == "response.output_item.done" {
		if o.compactionDone == nil {
			o.compactionDone = make(map[string]bool)
		}
		o.compactionDone[responsesCompactionItemKey(*streamEvent.Item)] = true
		delta.ResponsesCompactionItems = []json.RawMessage{raw}
	}
	resp.Choices = []model.Choice{{Index: 0, Delta: delta}}
	return resp, true
}

// keepUnfinishedCompactions drops terminal-snapshot copies of compaction items
// whose output_item.done already streamed, keeping only snapshot-only items.
func (o *ResponseOutbound) keepUnfinishedCompactions(output []ResponsesItem, message *model.Message) {
	message.ResponsesCompactionItems = nil
	for _, item := range output {
		if !isResponsesCompactionItemType(item.Type) {
			continue
		}
		if o.compactionDone != nil && o.compactionDone[responsesCompactionItemKey(item)] {
			continue
		}
		raw := extractResponsesCompactionItemRaw(item)
		if len(raw) == 0 {
			continue
		}
		message.ResponsesCompactionItems = append(message.ResponsesCompactionItems, raw)
	}
}
