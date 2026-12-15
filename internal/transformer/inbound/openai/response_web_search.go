package openai

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"

	"github.com/samber/lo"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// Keep provider extensions and nested citations intact when rebuilding output_text.
func (a ResponsesAnnotation) MarshalJSON() ([]byte, error) {
	if len(a.Raw) > 0 {
		return a.Raw, nil
	}
	type fields ResponsesAnnotation
	return json.Marshal(fields(a))
}

func (a *ResponsesAnnotation) UnmarshalJSON(data []byte) error {
	type fields ResponsesAnnotation
	var parsed struct {
		fields
		Citation *fields `json:"url_citation"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	*a = ResponsesAnnotation(parsed.fields)
	if parsed.Citation != nil {
		if a.URL == nil {
			a.URL = parsed.Citation.URL
		}
		if a.Title == nil {
			a.Title = parsed.Citation.Title
		}
	}
	a.Raw = bytes.Clone(data)
	return nil
}

func rawToResponsesAnnotations(raws []json.RawMessage) []ResponsesAnnotation {
	annotations := make([]ResponsesAnnotation, 0, len(raws))
	for _, raw := range raws {
		data := bytes.TrimSpace(raw)
		var a ResponsesAnnotation
		if len(data) > 0 && data[0] == '{' && json.Unmarshal(data, &a) == nil {
			annotations = append(annotations, a)
		}
	}
	return annotations
}

func rawToWebSearchItem(raw json.RawMessage) (ResponsesItem, bool) {
	var header struct{ ID, Type string }
	if json.Unmarshal(raw, &header) != nil || header.Type != "web_search_call" {
		return ResponsesItem{}, false
	}
	return ResponsesItem{ID: header.ID, Type: header.Type, Raw: bytes.Clone(raw)}, true
}

func (i *ResponseInbound) handleAnnotations(raws []json.RawMessage) [][]byte {
	i.messageAnnotations = append(i.messageAnnotations, rawToResponsesAnnotations(raws)...)
	if i.messageItemID == "" || !i.contentPartOpen {
		return nil
	}
	var events [][]byte
	for i.messageAnnotationIndex < len(i.messageAnnotations) {
		index := i.messageAnnotationIndex
		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:            "response.output_text.annotation.added",
			ItemID:          lo.ToPtr(i.messageItemID),
			OutputIndex:     lo.ToPtr(i.messageOutputIdx),
			ContentIndex:    lo.ToPtr(0),
			AnnotationIndex: &index,
			Annotation:      i.messageAnnotations[index].Raw,
		}))
		i.messageAnnotationIndex++
	}
	return events
}

func (i *ResponseInbound) handleWebSearchEvents(events []model.ResponsesWebSearchEvent, items []json.RawMessage) [][]byte {
	if i.webSearchOutputIdx == nil {
		i.webSearchOutputIdx = make(map[string]int)
		i.webSearchItemIDByIdx = make(map[int]string)
		i.webSearchAnnounced = make(map[string]bool)
		i.webSearchDone = make(map[string]bool)
	}
	var out [][]byte
	for _, event := range events {
		var item ResponsesItem
		switch event.Type {
		case "output_item.added", "output_item.done":
			var ok bool
			item, ok = rawToWebSearchItem(event.ItemRaw)
			if !ok {
				continue
			}
			if item.ID != "" {
				event.ItemID = item.ID
			}
		case "response.web_search_call.in_progress", "response.web_search_call.searching", "response.web_search_call.completed":
		default:
			continue
		}
		id := i.webSearchID(event.ItemID, event.OutputIndex)
		out = append(out, i.emitWebSearch(event.Type, id, item)...)
	}

	// A terminal snapshot can be the only source of a completed search. A live
	// done also carries its item for aggregation, so never replay that pair.
	for n, raw := range items {
		if lo.ContainsBy(events, func(e model.ResponsesWebSearchEvent) bool {
			return e.Type == "output_item.done" && bytes.Equal(e.ItemRaw, raw)
		}) {
			continue
		}
		item, ok := rawToWebSearchItem(raw)
		if !ok {
			continue
		}
		id := item.ID
		if id == "" {
			id = i.webSearchID("", n)
		}
		out = append(out, i.emitWebSearch("output_item.done", id, item)...)
	}
	return out
}

// An upstream index identifies a search when progress omits its id. If the
// real id first arrives on done, retain the slot already shown to the client.
func (i *ResponseInbound) webSearchID(id string, upstream int) string {
	previous, known := i.webSearchItemIDByIdx[upstream]
	if id == "" {
		id = previous
	}
	i.webSearchItemIDByIdx[upstream] = id
	if id == "" {
		return "ws_" + strconv.Itoa(upstream)
	}
	if known && previous == "" {
		key := "ws_" + strconv.Itoa(upstream)
		if index, ok := i.webSearchOutputIdx[key]; ok && !i.webSearchAnnounced[id] {
			i.webSearchOutputIdx[id] = index
			i.webSearchAnnounced[id] = true
			i.webSearchDone[id] = i.webSearchDone[key]
		}
	}
	return id
}

func (i *ResponseInbound) emitWebSearch(kind, id string, item ResponsesItem) [][]byte {
	if i.webSearchDone[id] {
		return nil
	}
	var events [][]byte
	if !i.webSearchAnnounced[id] {
		// As for function calls, close commentary before a new search. A late
		// done-only snapshot must not close text still awaiting its citations.
		if kind != "output_item.done" {
			events = append(events, i.closeReasoningItem()...)
			events = append(events, i.closeMessageItem()...)
		}
		i.webSearchOutputIdx[id] = i.allocOutputIndex()
		i.webSearchAnnounced[id] = true
		added := item
		if kind != "output_item.added" {
			added = ResponsesItem{Type: "web_search_call", ID: id, Status: lo.ToPtr("in_progress")}
		}
		events = append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.added",
			OutputIndex: lo.ToPtr(i.webSearchOutputIdx[id]),
			Item:        &added,
		}))
	}
	index := i.webSearchOutputIdx[id]
	switch kind {
	case "output_item.added":
		return events
	case "output_item.done":
		i.webSearchDone[id] = true
		return append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        "response.output_item.done",
			OutputIndex: &index,
			Item:        &item,
		}))
	default:
		return append(events, i.enqueueEvent(&ResponsesStreamEvent{
			Type:        kind,
			OutputIndex: &index,
			ItemID:      &id,
		}))
	}
}

// Aggregation groups chunks per choice. Deduplicate snapshots without changing
// citation order, and keep parallel searches in announcement (not finish) order.
func (i *ResponseInbound) orderSearchResults(msg *model.Message) {
	if len(msg.ResponsesAnnotations) > 1 {
		msg.ResponsesAnnotations = lo.UniqBy(msg.ResponsesAnnotations, func(raw json.RawMessage) string {
			return string(bytes.TrimSpace(raw))
		})
	}
	if len(msg.ResponsesWebSearchItems) < 2 {
		return
	}
	seen := make(map[string]bool)
	slots := make(map[int]json.RawMessage)
	var indexes []int
	for n, raw := range msg.ResponsesWebSearchItems {
		var header struct{ ID string }
		if json.Unmarshal(raw, &header) != nil {
			continue
		}
		key := header.ID
		if key == "" {
			key = string(bytes.TrimSpace(raw))
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		index, ok := i.webSearchOutputIdx[header.ID]
		if !ok {
			index = i.nextOutputIndex + n
		}
		slots[index] = raw
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	msg.ResponsesWebSearchItems = msg.ResponsesWebSearchItems[:0]
	for _, index := range indexes {
		msg.ResponsesWebSearchItems = append(msg.ResponsesWebSearchItems, slots[index])
	}
}
