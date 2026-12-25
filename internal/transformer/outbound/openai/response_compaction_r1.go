package openai

import (
	"fmt"
	"strings"
)

// compactionLifecycleKey is the outbound adapter's stable one-to-one identity
// for one upstream compaction item. Item IDs are identities; anonymous items
// use the unique anon:N source slot allocated by resolveCompactionSourceSlot.
func compactionLifecycleKey(id, sourceSlot string) string {
	if id = strings.TrimSpace(id); id != "" {
		return "id:" + id
	}
	return "slot:" + sourceSlot
}

func compactionAnonPendingKey(rawKey string, outputIndex int, hasOutputIndex bool) string {
	if hasOutputIndex {
		return fmt.Sprintf("idx:%d", outputIndex)
	}
	return "raw:" + rawKey
}

func (o *ResponseOutbound) popCompactionAnonPending(keys ...string) string {
	for _, key := range keys {
		if key == "" {
			continue
		}
		pending := o.compactionPendingAnon[key]
		if len(pending) == 0 {
			continue
		}
		slot := pending[0]
		if len(pending) == 1 {
			delete(o.compactionPendingAnon, key)
		} else {
			o.compactionPendingAnon[key] = pending[1:]
		}
		return slot
	}
	return ""
}
