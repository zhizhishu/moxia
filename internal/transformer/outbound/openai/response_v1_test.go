package openai

import "testing"

func w3v1OutboundStringPtr(s string) *string { return &s }

func TestW3V1StreamedTextForTerminalMessageRejectsCrossIDFallback(t *testing.T) {
	itemB := ResponsesItem{ID: "msg_v1_B", Type: "message"}
	itemA := ResponsesItem{ID: "msg_v1_A", Type: "message"}
	itemNoID := ResponsesItem{Type: "message"}

	recordIndexed := func(index int, itemID *string, delta string) *ResponseOutbound {
		o := &ResponseOutbound{}
		o.recordStreamedText(&ResponsesStreamEvent{
			Type:               "response.output_text.delta",
			OutputIndex:        index,
			OutputIndexPresent: true,
			ItemID:             itemID,
			Delta:              delta,
		})
		return o
	}
	recordItemOnly := func(itemID *string, delta string) *ResponseOutbound {
		o := &ResponseOutbound{}
		o.recordStreamedText(&ResponsesStreamEvent{
			Type:   "response.output_text.delta",
			ItemID: itemID,
			Delta:  delta,
		})
		return o
	}
	recordUnkeyed := func(delta string) *ResponseOutbound {
		o := &ResponseOutbound{}
		o.recordStreamedText(&ResponsesStreamEvent{
			Type:  "response.output_text.delta",
			Delta: delta,
		})
		return o
	}

	// Same output index, different non-empty item IDs: never borrow by text.
	o := recordIndexed(0, w3v1OutboundStringPtr("msg_v1_A"), "SAME")
	if got := o.streamedTextForTerminalMessage(0, itemB, "SAME"); got != "" {
		t.Fatalf("cross-ID output-index fallback borrowed another item's text: %q", got)
	}
	if got := o.streamedTextForTerminalMessage(0, itemA, "SAME"); got != "SAME" {
		t.Fatalf("same-ID streamed text lookup regressed: %q", got)
	}
	if got := o.streamedTextForTerminalMessage(0, itemNoID, "SAME"); got != "SAME" {
		t.Fatalf("terminal item without ID must still fall back to text: %q", got)
	}

	// Single recorded output-index record at another index, different IDs: no borrowing.
	oOtherIndex := recordIndexed(5, w3v1OutboundStringPtr("msg_v1_A"), "SAME")
	if got := oOtherIndex.streamedTextForTerminalMessage(0, itemB, "SAME"); got != "" {
		t.Fatalf("cross-ID single output-index fallback borrowed another item's text: %q", got)
	}
	if got := oOtherIndex.streamedTextForTerminalMessage(0, itemNoID, "SAME"); got != "SAME" {
		t.Fatalf("terminal item without ID must still use single output-index text fallback: %q", got)
	}

	// Single recorded item-ID record (no output index), different IDs: no borrowing.
	oItemOnly := recordItemOnly(w3v1OutboundStringPtr("msg_v1_A"), "SAME")
	if got := oItemOnly.streamedTextForTerminalMessage(0, itemB, "SAME"); got != "" {
		t.Fatalf("cross-ID single item-ID fallback borrowed another item's text: %q", got)
	}
	if got := oItemOnly.streamedTextForTerminalMessage(0, itemNoID, "SAME"); got != "SAME" {
		t.Fatalf("terminal item without ID must still use single item-ID text fallback: %q", got)
	}

	// Recorded side has no ID (output-index-only): text fallback remains allowed.
	oNoID := recordIndexed(0, nil, "SAME")
	if got := oNoID.streamedTextForTerminalMessage(0, itemB, "SAME"); got != "SAME" {
		t.Fatalf("recorded text without ID must still allow text fallback: %q", got)
	}

	// Recorded side is unkeyed: text fallback remains allowed even with terminal ID.
	oUnkeyed := recordUnkeyed("SAME")
	if got := oUnkeyed.streamedTextForTerminalMessage(0, itemB, "SAME"); got != "SAME" {
		t.Fatalf("unkeyed recorded text must still allow text fallback: %q", got)
	}
}
