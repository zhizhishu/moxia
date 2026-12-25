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

// resolveAnonymousCompactionKey maps a done/snapshot copy of an anonymous
// compaction item onto an already-announced open slot with the same semantic
// identity (one-to-one, in announcement order) so the original slot closes in
// place instead of opening a duplicate added/done pair.
func (i *ResponseInbound) resolveAnonymousCompactionKey(baseKey, identity string) string {
	i.ensureCompactionState()
	if baseKey != "" && (i.compactionAnnounced[baseKey] || i.compactionDone[baseKey]) {
		return baseKey
	}
	if identity == "" {
		return baseKey
	}
	if open := i.compactionOpenAnon[identity]; len(open) > 0 {
		return open[0]
	}
	return baseKey
}

func (i *ResponseInbound) dropOpenCompactionKey(key string) {
	identity := i.compactionIdentityByKey[key]
	if identity == "" {
		return
	}
	open := i.compactionOpenAnon[identity]
	for idx, candidate := range open {
		if candidate != key {
			continue
		}
		open = append(open[:idx], open[idx+1:]...)
		break
	}
	if len(open) == 0 {
		delete(i.compactionOpenAnon, identity)
	} else {
		i.compactionOpenAnon[identity] = open
	}
}
