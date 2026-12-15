package openai

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Keep an owned copy, including unknown fields and exact JSON numbers. Do not
// reconstruct search items from Action: its compatibility view is a string.
func compactResponsesRaw(data []byte) json.RawMessage {
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		return nil
	}
	return buf.Bytes()
}

func extractResponsesOutputAnnotations(item ResponsesItem) []json.RawMessage {
	if item.Type != "message" || item.Content == nil {
		return nil
	}
	var annotations []json.RawMessage
	for _, part := range item.Content.Items {
		if part.Type != "output_text" {
			continue
		}
		for _, annotation := range part.Annotations {
			raw, err := annotation.MarshalJSON()
			if err == nil && len(raw) > 0 && raw[0] == '{' {
				annotations = append(annotations, cloneRawMessage(raw))
			}
		}
	}
	return annotations
}

func extractResponsesWebSearchItemRaw(item ResponsesItem) json.RawMessage {
	if item.Type != "web_search_call" {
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

func handleWebSearchStreamEvent(o *ResponseOutbound, streamEvent *ResponsesStreamEvent, resp *model.InternalLLMResponse) (*model.InternalLLMResponse, bool) {
	event := model.ResponsesWebSearchEvent{Type: streamEvent.Type, OutputIndex: streamEvent.OutputIndex}
	switch streamEvent.Type {
	case "response.web_search_call.in_progress", "response.web_search_call.searching", "response.web_search_call.completed":
		if streamEvent.ItemID != nil {
			event.ItemID = *streamEvent.ItemID
		}
	case "response.output_item.added", "response.output_item.done":
		if streamEvent.Item == nil || streamEvent.Item.Type != "web_search_call" {
			return nil, false
		}
		event.Type = strings.TrimPrefix(streamEvent.Type, "response.")
		event.ItemID = streamEvent.Item.ID
	default:
		return nil, false
	}
	if o.skipResponseMetadata {
		return nil, true
	}
	o.hasWebSearchStream = true
	delta := &model.Message{Role: "assistant"}
	if event.Type == "output_item.added" || event.Type == "output_item.done" {
		event.ItemRaw = extractResponsesWebSearchItemRaw(*streamEvent.Item)
		if event.Type == "output_item.done" {
			if !o.firstSearchDone(event.ItemID, event.OutputIndex) {
				return nil, true
			}
			delta.ResponsesWebSearchItems = []json.RawMessage{event.ItemRaw}
		}
	}
	delta.ResponsesWebSearchEvents = []model.ResponsesWebSearchEvent{event}
	resp.Choices = []model.Choice{{Delta: delta}}
	return resp, true
}

func (o *ResponseOutbound) firstSearchDone(id string, index int) bool {
	if o.webSearchDone == nil {
		o.webSearchDone = make(map[string]bool)
	}
	if id == "" {
		id = "#" + strconv.Itoa(index)
	}
	if o.webSearchDone[id] {
		return false
	}
	o.webSearchDone[id] = true
	return true
}

// A progress event (even web_search_call.completed) does not carry results.
// Only suppress items for which an actual output_item.done was delivered.
func (o *ResponseOutbound) keepUnfinishedSearches(output []ResponsesItem, message *model.Message) {
	message.ResponsesWebSearchItems = nil
	for index, item := range output {
		if item.Type != "web_search_call" || !o.firstSearchDone(item.ID, index) {
			continue
		}
		raw := extractResponsesWebSearchItemRaw(item)
		message.ResponsesWebSearchItems = append(message.ResponsesWebSearchItems, raw)
		message.ResponsesWebSearchEvents = append(message.ResponsesWebSearchEvents, model.ResponsesWebSearchEvent{
			Type:        "output_item.done",
			ItemID:      item.ID,
			OutputIndex: index,
			ItemRaw:     raw,
		})
	}
}

func handleAnnotationStreamEvent(o *ResponseOutbound, streamEvent *ResponsesStreamEvent, resp *model.InternalLLMResponse) (*model.InternalLLMResponse, bool) {
	if streamEvent.Type != "response.output_text.annotation.added" {
		return nil, false
	}
	if o.skipResponseMetadata {
		return nil, true
	}
	raw := compactResponsesRaw(streamEvent.Annotation)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, true
	}
	o.hasAnnotationsStream = true
	resp.Choices = []model.Choice{{Delta: &model.Message{
		Role:                 "assistant",
		ResponsesItemID:      streamEvent.ItemID,
		ResponsesAnnotations: []json.RawMessage{raw},
	}}}
	return resp, true
}
