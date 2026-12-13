package requestsource

import (
	"context"
	"sync"

	"github.com/zhizhishu/moxia/internal/model"
)

type key struct{}

func WithMCP(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, "mcp")
}

func FromContext(ctx context.Context) *string {
	if source, ok := ctx.Value(key{}).(string); ok {
		return &source
	}
	return nil
}

// MCPLogSlot hands the final Images row back to its tools/call. The relay
// still settles usage; only publishing the log waits for tool packaging.
type MCPLogSlot struct {
	mu     sync.Mutex
	row    *model.RelayLog
	closed bool
	path   string
}

type slotKey struct{}

func NewMCPLogSlot() *MCPLogSlot { return &MCPLogSlot{} }

func WithMCPLogSlot(ctx context.Context, slot *MCPLogSlot) context.Context {
	return context.WithValue(ctx, slotKey{}, slot)
}

func MCPLogSlotFromContext(ctx context.Context) *MCPLogSlot {
	slot, _ := ctx.Value(slotKey{}).(*MCPLogSlot)
	return slot
}

// MarkLoopback distinguishes preflight failures from rejections before
// the image handler has started metrics (for instance, a model allow-list).
func (s *MCPLogSlot) MarkLoopback(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path = path
}

func (s *MCPLogSlot) LoopbackPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.path
}

func (s *MCPLogSlot) Capture(row *model.RelayLog) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || row == nil {
		return false
	}
	s.row = row
	return true
}

func (s *MCPLogSlot) Finalize() *model.RelayLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.row
	s.row, s.closed = nil, true
	return row
}
