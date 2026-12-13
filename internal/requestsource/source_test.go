package requestsource

import (
	"context"
	"sync"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestMCPLogSlotOnlyOneConsumer(t *testing.T) {
	parent := context.Background()
	slot := NewMCPLogSlot()
	ctx := WithMCP(WithMCPLogSlot(parent, slot))
	if MCPLogSlotFromContext(parent) != nil || FromContext(parent) != nil || MCPLogSlotFromContext(ctx) != slot || *FromContext(ctx) != "mcp" {
		t.Fatal("slot or source leaked across requests")
	}
	row := &model.RelayLog{ImageCount: 1, Cost: 0.25}
	if !slot.Capture(row) {
		t.Fatal("capture rejected")
	}
	var wg sync.WaitGroup
	results := make(chan *model.RelayLog, 16)
	for range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := slot.Finalize(); got != nil {
				results <- got
			}
		}()
	}
	wg.Wait()
	if len(results) != 1 || <-results != row || slot.Capture(row) || NewMCPLogSlot().Finalize() != nil {
		t.Fatal("finalization did not deliver the captured row exactly once")
	}
}
