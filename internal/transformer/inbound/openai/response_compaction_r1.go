package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

func compactionRawID(raw json.RawMessage) string {
	var header struct{ ID string }
	if json.Unmarshal(raw, &header) != nil {
		return ""
	}
	return strings.TrimSpace(header.ID)
}

// compactionItemIdentity is the content/ID identity of one opaque compaction
// item. Items with IDs identify by ID; anonymous items identify by canonical
// JSON bytes so field order differences do not split the same item.
func compactionItemIdentity(raw json.RawMessage) string {
	if id := compactionRawID(raw); id != "" {
		return "id:" + id
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var value any
	if json.Unmarshal(trimmed, &value) == nil {
		if canonical, err := json.Marshal(value); err == nil {
			return "raw:" + string(canonical)
		}
	}
	return "raw:" + string(trimmed)
}

// inboundCompactionLifecycleKey keeps item identity separate from display
// position: ID-bearing items use their ID, anonymous items use the outbound
// adapter's unique SourceSlot, and only legacy callers without either fall
// back to output_index / raw identity.
func inboundCompactionLifecycleKey(itemID, sourceSlot string, outputIndex int, hasOutputIndex bool, itemKey string) string {
	if id := strings.TrimSpace(itemID); id != "" {
		return "id:" + id
	}
	if source := strings.TrimSpace(sourceSlot); source != "" {
		return "slot:" + source
	}
	if hasOutputIndex {
		return fmt.Sprintf("idx:%d", outputIndex)
	}
	if itemKey != "" {
		return "item:" + itemKey
	}
	return ""
}
