package openai

import (
	"encoding/json"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// responsesStreamSlotBuilder records the ordered output-item sequence of one
// streaming Responses response so SSE aggregation can preserve positions such
// as [message A, compaction, message B] instead of flattening text and moving
// compactions to the end.
type responsesStreamSlotBuilder struct {
	slots            []model.ResponsesOutputSlot
	builders         map[int]*strings.Builder
	lastReason       int
	seenTool         map[int]bool
	hasCompacted     bool
	pendingMessageID *string
	pendingPhase     *string
}

func newResponsesStreamSlotBuilder() *responsesStreamSlotBuilder {
	return &responsesStreamSlotBuilder{
		builders:   make(map[int]*strings.Builder),
		lastReason: -1,
		seenTool:   make(map[int]bool),
	}
}

func (b *responsesStreamSlotBuilder) appendSlot(slot model.ResponsesOutputSlot) int {
	b.slots = append(b.slots, slot)
	return len(b.slots) - 1
}

func cloneSlotStringPtr(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func (b *responsesStreamSlotBuilder) setMessageIdentity(id, phase *string) {
	if id != nil {
		if trimmed := strings.TrimSpace(*id); trimmed != "" {
			b.pendingMessageID = &trimmed
		}
	}
	if phase != nil {
		b.pendingPhase = cloneSlotStringPtr(phase)
	}
}

func (b *responsesStreamSlotBuilder) addText(text string) {
	n := len(b.slots)
	needNew := n == 0 || b.slots[n-1].Kind != "message"
	if !needNew && b.pendingMessageID != nil && b.slots[n-1].ItemID != nil {
		lastID := strings.TrimSpace(*b.slots[n-1].ItemID)
		pendingID := strings.TrimSpace(*b.pendingMessageID)
		if lastID != "" && pendingID != "" && lastID != pendingID {
			needNew = true
		}
	}
	if needNew {
		idx := b.appendSlot(model.ResponsesOutputSlot{
			Kind:   "message",
			ItemID: cloneSlotStringPtr(b.pendingMessageID),
			Phase:  cloneSlotStringPtr(b.pendingPhase),
		})
		b.builders[idx] = &strings.Builder{}
	} else {
		idx := len(b.slots) - 1
		if b.slots[idx].ItemID == nil && b.pendingMessageID != nil {
			b.slots[idx].ItemID = cloneSlotStringPtr(b.pendingMessageID)
		}
		if b.slots[idx].Phase == nil && b.pendingPhase != nil {
			b.slots[idx].Phase = cloneSlotStringPtr(b.pendingPhase)
		}
	}
	idx := len(b.slots) - 1
	if b.builders[idx] == nil {
		b.builders[idx] = &strings.Builder{}
	}
	b.builders[idx].WriteString(text)
	b.lastReason = -1
}

func (b *responsesStreamSlotBuilder) addReasoning(text string) {
	n := len(b.slots)
	if n == 0 || b.slots[n-1].Kind != "reasoning" {
		idx := b.appendSlot(model.ResponsesOutputSlot{Kind: "reasoning"})
		b.builders[idx] = &strings.Builder{}
		b.lastReason = idx
	}
	idx := len(b.slots) - 1
	if b.builders[idx] == nil {
		b.builders[idx] = &strings.Builder{}
	}
	b.builders[idx].WriteString(text)
	b.lastReason = idx
}

func (b *responsesStreamSlotBuilder) addReasoningSignature(signature string) {
	if b.lastReason < 0 || b.lastReason >= len(b.slots) {
		return
	}
	b.slots[b.lastReason].Signature = signature
}

func (b *responsesStreamSlotBuilder) addCompaction(raw json.RawMessage, slot model.ResponsesCompactionSlot) {
	b.hasCompacted = true
	if len(raw) == 0 {
		raw = slot.ItemRaw
	}
	b.appendSlot(model.ResponsesOutputSlot{
		Kind: "compaction",
		Raw:  append(json.RawMessage(nil), raw...),
	})
	b.lastReason = -1
}

func (b *responsesStreamSlotBuilder) addWebSearch(raw json.RawMessage) {
	b.appendSlot(model.ResponsesOutputSlot{
		Kind: "web_search",
		Raw:  append(json.RawMessage(nil), raw...),
	})
	b.lastReason = -1
}

func (b *responsesStreamSlotBuilder) addToolCall(position int) {
	if position < 0 || b.seenTool[position] {
		return
	}
	b.seenTool[position] = true
	b.appendSlot(model.ResponsesOutputSlot{Kind: "tool_call", Index: position})
	b.lastReason = -1
}

func (b *responsesStreamSlotBuilder) addImage(index int) {
	b.appendSlot(model.ResponsesOutputSlot{Kind: "image", Index: index})
	b.lastReason = -1
}

func cloneResponsesOutputSlots(slots []model.ResponsesOutputSlot) []model.ResponsesOutputSlot {
	if len(slots) == 0 {
		return nil
	}
	out := make([]model.ResponsesOutputSlot, len(slots))
	copy(out, slots)
	for i := range out {
		out[i].Raw = append(json.RawMessage(nil), out[i].Raw...)
		if len(out[i].Annotations) > 0 {
			annotations := make([]json.RawMessage, len(out[i].Annotations))
			for j := range out[i].Annotations {
				annotations[j] = append(json.RawMessage(nil), out[i].Annotations[j]...)
			}
			out[i].Annotations = annotations
		}
	}
	return out
}

func responsesOutputSlotsContainCompaction(slots []model.ResponsesOutputSlot) bool {
	for _, slot := range slots {
		if slot.Kind == "compaction" {
			return true
		}
	}
	return false
}

func (b *responsesStreamSlotBuilder) materialize(message *model.Message) []model.ResponsesOutputSlot {
	if b == nil || !b.hasCompacted {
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
