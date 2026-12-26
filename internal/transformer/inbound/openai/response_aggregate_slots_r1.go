package openai

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func deltaCarriesStreamedContent(delta *model.Message) bool {
	if delta == nil {
		return false
	}
	if delta.Content.Content != nil && *delta.Content.Content != "" {
		return true
	}
	if len(delta.Content.MultipleContent) > 0 {
		return true
	}
	if delta.GetReasoningContent() != "" || (delta.ReasoningSignature != nil && *delta.ReasoningSignature != "") {
		return true
	}
	if len(delta.ToolCalls) > 0 || len(delta.ResponsesAnnotations) > 0 ||
		len(delta.ResponsesWebSearchItems) > 0 || len(delta.ResponsesWebSearchEvents) > 0 ||
		len(delta.ResponsesCompactionItems) > 0 || len(delta.ResponsesCompactionEvents) > 0 {
		return true
	}
	return false
}

func cloneResponsesOutputSlot(slot model.ResponsesOutputSlot) model.ResponsesOutputSlot {
	out := slot
	out.Raw = append(json.RawMessage(nil), slot.Raw...)
	if len(slot.Annotations) > 0 {
		out.Annotations = make([]json.RawMessage, len(slot.Annotations))
		for i := range slot.Annotations {
			out.Annotations[i] = append(json.RawMessage(nil), slot.Annotations[i]...)
		}
	}
	return out
}

// materializeAll exposes the builder's ordered slots even when no compaction
// was streamed, so a sparse terminal compaction snapshot can merge with the
// already-streamed message/reasoning/tool slots instead of replacing them.
func (b *responsesStreamSlotBuilder) materializeAll(message *model.Message) []model.ResponsesOutputSlot {
	if b == nil {
		return nil
	}
	out := make([]model.ResponsesOutputSlot, len(b.slots))
	copy(out, b.slots)
	for idx := range out {
		if builder := b.builders[idx]; builder != nil {
			out[idx].Text = builder.String()
		}
		if out[idx].Kind == "message" && message != nil {
			if out[idx].ItemID == nil {
				out[idx].ItemID = message.ResponsesItemID
			}
			if out[idx].Phase == nil {
				out[idx].Phase = message.ResponsesPhase
			}
		}
	}
	return out
}

func slotItemID(slot model.ResponsesOutputSlot) string {
	if slot.ItemID == nil {
		return ""
	}
	return strings.TrimSpace(*slot.ItemID)
}

func responsesOutputSlotMatches(a, b model.ResponsesOutputSlot) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case "message":
		ida, idb := slotItemID(a), slotItemID(b)
		if ida != "" && idb != "" {
			return ida == idb
		}
		return a.Text == b.Text
	case "reasoning":
		if a.Signature != "" && b.Signature != "" {
			return a.Signature == b.Signature
		}
		if a.Text != "" || b.Text != "" {
			return a.Text == b.Text
		}
		return a.Signature == b.Signature
	case "compaction", "web_search":
		return compactionItemIdentity(a.Raw) == compactionItemIdentity(b.Raw)
	case "tool_call", "image":
		return a.Index == b.Index
	default:
		return a.Text == b.Text && bytes.Equal(bytes.TrimSpace(a.Raw), bytes.TrimSpace(b.Raw))
	}
}

// rawJSONSemanticallyEqual reports whether two JSON documents decode to the
// same canonical value (ignoring whitespace and object key order).
func rawJSONSemanticallyEqual(a, b json.RawMessage) bool {
	canonical := func(raw json.RawMessage) ([]byte, bool) {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			return nil, false
		}
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		out, err := json.Marshal(value)
		if err != nil {
			return nil, false
		}
		return out, true
	}
	ca, okA := canonical(a)
	if !okA {
		return false
	}
	cb, okB := canonical(b)
	if !okB {
		return false
	}
	return bytes.Equal(ca, cb)
}

func mergeResponsesOutputSlot(existing, snapshot model.ResponsesOutputSlot) model.ResponsesOutputSlot {
	out := cloneResponsesOutputSlot(snapshot)
	if out.Kind == "message" || out.Kind == "reasoning" {
		if out.Text == "" {
			out.Text = existing.Text
		}
		if out.Signature == "" {
			out.Signature = existing.Signature
		}
		if out.ItemID == nil {
			out.ItemID = existing.ItemID
		}
		if out.Phase == nil {
			out.Phase = existing.Phase
		}
		if len(out.Annotations) == 0 && len(existing.Annotations) > 0 {
			out.Annotations = cloneResponsesOutputSlot(existing).Annotations
		}
	}
	if len(out.Raw) == 0 {
		out.Raw = append(json.RawMessage(nil), existing.Raw...)
	}
	if (out.Kind == "compaction" || out.Kind == "web_search") &&
		len(existing.Raw) > 0 && len(snapshot.Raw) > 0 &&
		rawJSONSemanticallyEqual(existing.Raw, snapshot.Raw) {
		// Same opaque item already delivered in another field order: keep the
		// original streamed bytes instead of rewriting them. A snapshot that
		// changed any field under the same ID must keep its updated Raw.
		out.Raw = append(json.RawMessage(nil), existing.Raw...)
	}
	return out
}

// mergeResponsesOutputSlots reconciles a terminal snapshot with the slots that
// were already streamed. When the snapshot covers every existing slot it is
// authoritative for order (terminal-only [A, compaction, B]); when it is sparse
// it preserves existing slots and appends only genuinely new snapshot items.
func mergeResponsesOutputSlots(existing, snapshot []model.ResponsesOutputSlot) []model.ResponsesOutputSlot {
	if len(snapshot) == 0 {
		return cloneResponsesOutputSlots(existing)
	}
	if len(existing) == 0 {
		return cloneResponsesOutputSlots(snapshot)
	}
	used := make([]bool, len(existing))
	match := make([]int, len(snapshot))
	for i := range match {
		match[i] = -1
	}
	for i, s := range snapshot {
		for j, e := range existing {
			if used[j] {
				continue
			}
			if responsesOutputSlotMatches(e, s) {
				used[j] = true
				match[i] = j
				break
			}
		}
	}
	allMatched := true
	for _, u := range used {
		if !u {
			allMatched = false
			break
		}
	}
	if allMatched {
		out := make([]model.ResponsesOutputSlot, len(snapshot))
		for i, s := range snapshot {
			if match[i] >= 0 {
				out[i] = mergeResponsesOutputSlot(existing[match[i]], s)
			} else {
				out[i] = cloneResponsesOutputSlot(s)
			}
		}
		return out
	}
	mergedExisting := make(map[int]model.ResponsesOutputSlot, len(existing))
	newBefore := make(map[int][]model.ResponsesOutputSlot)
	for i, s := range snapshot {
		if match[i] >= 0 {
			mergedExisting[match[i]] = mergeResponsesOutputSlot(existing[match[i]], s)
			continue
		}
		anchor := len(existing)
		for k := i + 1; k < len(snapshot); k++ {
			if match[k] >= 0 {
				anchor = match[k]
				break
			}
		}
		newBefore[anchor] = append(newBefore[anchor], cloneResponsesOutputSlot(s))
	}
	out := make([]model.ResponsesOutputSlot, 0, len(existing)+len(snapshot))
	for pos := 0; pos < len(existing); pos++ {
		out = append(out, newBefore[pos]...)
		if merged, ok := mergedExisting[pos]; ok {
			out = append(out, merged)
		} else {
			out = append(out, cloneResponsesOutputSlot(existing[pos]))
		}
	}
	out = append(out, newBefore[len(existing)]...)
	return out
}
