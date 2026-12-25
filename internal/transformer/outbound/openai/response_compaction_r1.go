package openai

import (
	"bytes"
	"encoding/json"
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

func compactionSemanticKey(raw []byte) string {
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

func (o *ResponseOutbound) recordOpenCompactionAnon(identity, slotKey string) {
	if identity == "" || slotKey == "" {
		return
	}
	o.ensureCompactionState()
	list := o.compactionOpenAnon[identity]
	for _, existing := range list {
		if existing == slotKey {
			return
		}
	}
	o.compactionOpenAnon[identity] = append(list, slotKey)
}

func (o *ResponseOutbound) takeOpenCompactionAnon(identity string) string {
	if identity == "" {
		return ""
	}
	o.ensureCompactionState()
	list := o.compactionOpenAnon[identity]
	if len(list) == 0 {
		return ""
	}
	slotKey := list[0]
	if len(list) == 1 {
		delete(o.compactionOpenAnon, identity)
	} else {
		o.compactionOpenAnon[identity] = list[1:]
	}
	return slotKey
}

func (o *ResponseOutbound) removeOpenCompactionAnon(identity, slotKey string) {
	if identity == "" {
		return
	}
	o.ensureCompactionState()
	list := o.compactionOpenAnon[identity]
	if len(list) == 0 {
		return
	}
	remove := -1
	for idx, candidate := range list {
		if candidate == slotKey {
			remove = idx
			break
		}
	}
	if remove < 0 {
		remove = 0
	}
	list = append(list[:remove], list[remove+1:]...)
	if len(list) == 0 {
		delete(o.compactionOpenAnon, identity)
	} else {
		o.compactionOpenAnon[identity] = list
	}
}

func (o *ResponseOutbound) removePendingCompactionAnonSlot(slotKey string) {
	if slotKey == "" {
		return
	}
	for key, pending := range o.compactionPendingAnon {
		for idx, candidate := range pending {
			if candidate != slotKey {
				continue
			}
			pending = append(pending[:idx], pending[idx+1:]...)
			if len(pending) == 0 {
				delete(o.compactionPendingAnon, key)
			} else {
				o.compactionPendingAnon[key] = pending
			}
			return
		}
	}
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
