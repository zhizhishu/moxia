package openai

import (
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

// streamedOutputOwnerPrefix marks internal metadata entries stored in
// streamedTextByItemID so each output_index remembers which non-empty item IDs
// contributed its streamed text. The NUL prefix cannot collide with a real
// trimmed item ID.
const streamedOutputOwnerPrefix = "\x00owner:"

func streamedOutputOwnerKey(index int, id string) string {
	return streamedOutputOwnerPrefix + strconv.Itoa(index) + "\x00" + id
}

func (o *ResponseOutbound) markStreamedOutputOwner(index int, id string) {
	if id == "" {
		return
	}
	o.streamedTextByItemID[streamedOutputOwnerKey(index, id)] = "\x00"
}

func (o *ResponseOutbound) outputIndexBelongsToDifferentID(index int, terminalID string) bool {
	if terminalID == "" {
		return false
	}
	prefix := streamedOutputOwnerPrefix + strconv.Itoa(index) + "\x00"
	for key := range o.streamedTextByItemID {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		if owner := key[len(prefix):]; owner != "" && owner != terminalID {
			return true
		}
	}
	return false
}

func (o *ResponseOutbound) singleStreamedItemText() (string, string, bool) {
	key, text := "", ""
	found := 0
	for candidate, value := range o.streamedTextByItemID {
		if strings.HasPrefix(candidate, streamedOutputOwnerPrefix) {
			continue
		}
		key, text = candidate, value
		found++
		if found > 1 {
			return "", "", false
		}
	}
	if found != 1 {
		return "", "", false
	}
	return key, text, true
}

func (o *ResponseOutbound) ensureStreamTextTracking() {
	if o.streamedTextByOutputIndex == nil {
		o.streamedTextByOutputIndex = make(map[int]string)
	}
	if o.streamedTextByItemID == nil {
		o.streamedTextByItemID = make(map[string]string)
	}
}

func (o *ResponseOutbound) recordStreamedText(event *ResponsesStreamEvent) {
	if o == nil || event == nil || event.Delta == "" {
		return
	}
	o.ensureStreamTextTracking()
	recorded := false
	if event.OutputIndexPresent {
		o.streamedTextByOutputIndex[event.OutputIndex] += event.Delta
		recorded = true
	}
	if event.ItemID != nil {
		if id := strings.TrimSpace(*event.ItemID); id != "" {
			o.streamedTextByItemID[id] += event.Delta
			if event.OutputIndexPresent {
				o.markStreamedOutputOwner(event.OutputIndex, id)
			}
			recorded = true
		}
	}
	if !recorded {
		o.streamedTextUnkeyed += event.Delta
	}
}

func (o *ResponseOutbound) streamedTextForTerminalMessage(index int, item ResponsesItem, fullText string) string {
	if o == nil {
		return ""
	}
	terminalID := strings.TrimSpace(item.ID)
	if terminalID != "" {
		if text, ok := o.streamedTextByItemID[terminalID]; ok {
			return text
		}
	}
	if text, ok := o.streamedTextByOutputIndex[index]; ok {
		if !o.outputIndexBelongsToDifferentID(index, terminalID) {
			return text
		}
	}
	if len(o.streamedTextByOutputIndex) == 1 {
		for recordedIndex, text := range o.streamedTextByOutputIndex {
			if text == "" || !strings.HasPrefix(fullText, text) {
				continue
			}
			if o.outputIndexBelongsToDifferentID(recordedIndex, terminalID) {
				continue
			}
			return text
		}
	}
	if recordedID, text, ok := o.singleStreamedItemText(); ok {
		if (terminalID == "" || recordedID == terminalID) &&
			text != "" && strings.HasPrefix(fullText, text) {
			return text
		}
	}
	if o.streamedTextUnkeyed != "" && strings.HasPrefix(fullText, o.streamedTextUnkeyed) {
		return o.streamedTextUnkeyed
	}
	return ""
}

func terminalTextSuffix(fullText, streamedText string) string {
	if streamedText == "" {
		return fullText
	}
	if fullText == streamedText {
		return ""
	}
	if strings.HasPrefix(fullText, streamedText) {
		return fullText[len(streamedText):]
	}
	return fullText
}

func responsesOutputItemText(item ResponsesItem) string {
	if item.Type == "output_text" {
		if item.Text != nil {
			return *item.Text
		}
		return ""
	}
	if item.Type != "message" || item.Content == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range item.Content.Items {
		if part.Type == "output_text" && part.Text != nil {
			b.WriteString(*part.Text)
		}
	}
	return b.String()
}

// terminalMessageDelivery reports the text from the terminal snapshot that was
// not streamed already, plus one undelivered flag per converted message slot
// (in source order), so emptiness checks judge delivered state per slot.
func (o *ResponseOutbound) terminalMessageDelivery(response *ResponsesResponse) (string, []bool) {
	if o == nil || response == nil {
		return "", nil
	}
	var undelivered strings.Builder
	var slotUndelivered []bool
	for index, item := range response.Output {
		if item.Type != "message" && item.Type != "output_text" {
			continue
		}
		fullText := responsesOutputItemText(item)
		if fullText == "" {
			continue
		}
		streamed := o.streamedTextForTerminalMessage(index, item, fullText)
		suffix := terminalTextSuffix(fullText, streamed)
		slotUndelivered = append(slotUndelivered, suffix != "")
		undelivered.WriteString(suffix)
	}
	return undelivered.String(), slotUndelivered
}

func outboundSlotsContainCompaction(slots []model.ResponsesOutputSlot) bool {
	for _, slot := range slots {
		if slot.Kind == "compaction" {
			return true
		}
	}
	return false
}

func terminalSlotsHaveUndelivered(slotUndelivered []bool) bool {
	for _, undelivered := range slotUndelivered {
		if undelivered {
			return true
		}
	}
	return false
}

func cloneStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
