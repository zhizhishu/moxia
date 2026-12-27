package openai

import "encoding/json"

// ObserveNativeOutput keeps the rebuilding adapter in step with items actually
// delivered on a native Responses stream. The two encoders have different slot
// allocators (e.g. an empty reasoning item has no adapter slot) and tool item
// IDs. Never infer identity from repeated text, arguments or an ordinal alone.
func (i *ResponseInbound) ObserveNativeOutput(payload []byte) {
	var e struct {
		Type  string `json:"type"`
		Index *int   `json:"output_index"`
		Item  struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			CallID string `json:"call_id"`
		} `json:"item"`
	}
	if json.Unmarshal(payload, &e) != nil || e.Item.ID == "" {
		return
	}
	done := e.Type == "response.output_item.done"
	align := func(slot *int) {
		if e.Index != nil && *e.Index >= 0 {
			*slot = *e.Index
			i.nextOutputIndex = max(i.nextOutputIndex, *slot+1)
		}
	}
	switch e.Item.Type {
	case "message":
		if i.messageItemID != e.Item.ID {
			// An added event may precede the first text delta on a stream
			// committed by an earlier item. Text opens its slot on that delta.
			if !done && i.messageItemID == "" && i.messageUpstreamID == e.Item.ID && e.Index != nil {
				i.nextOutputIndex = max(i.nextOutputIndex, *e.Index)
			}
			return
		}
		align(&i.messageOutputIdx)
		if done {
			// Retain the normalized snapshot for response.completed, not the
			// encoded close events: the client already received those natively.
			i.closeMessageItem()
			i.messagePhase = nil
		}
	case "function_call", "custom_tool_call", "mcp_tool_call":
		callID := e.Item.CallID
		if callID == "" {
			callID = e.Item.ID
		}
		for idx, tc := range i.toolCalls {
			if tc.ID != callID {
				continue
			}
			slot := i.toolCallOutputIndex[idx]
			align(&slot)
			i.toolCallOutputIndex[idx] = slot
			i.toolCallItemID[idx] = e.Item.ID
			if done {
				i.closeToolItem(idx)
			}
			return
		}
	}
}
