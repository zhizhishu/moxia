package anthropic

import (
	"encoding/json"
	"fmt"
)

func (i *MessagesInbound) closeOpenContentBlock(events *[][]byte) error {
	if !i.hasTextContentStarted && !i.hasThinkingContentStarted && !i.hasToolContentStarted {
		return nil
	}
	i.hasTextContentStarted = false
	i.hasThinkingContentStarted = false
	i.hasToolContentStarted = false
	stopEvent := StreamEvent{
		Type:  "content_block_stop",
		Index: &i.contentIndex,
	}
	data, err := json.Marshal(stopEvent)
	if err != nil {
		return fmt.Errorf("failed to marshal content_block_stop event: %w", err)
	}
	*events = append(*events, formatSSEEvent("content_block_stop", data))
	return nil
}
