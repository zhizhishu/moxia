package relay

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestLiveViewSnapshotBoundaryAndScopedCapacityEviction(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withFinishedRetentionForTest(t, 60)
	prev := maxFinishedTerminalStates
	maxFinishedTerminalStates = 1
	t.Cleanup(func() { maxFinishedTerminalStates = prev })

	a := newRequestState("mine", "chat", 1, 2)
	a.markSuccess()
	other := newRequestState("other", "chat", 2, 3)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows, updates := SubscribeLiveView(ctx, func(s *RequestState) bool { return s.UserID == 1 })
	defer UnsubscribeRequestState(updates)
	if len(rows) != 1 || rows[0].ID != a.ID || rows[0].RowVersion == 0 {
		t.Fatalf("snapshot = %+v", rows)
	}
	other.markSuccess() // evicts a; its own status must not enter this scope
	evicted := waitFrame(t, updates)
	if !evicted.RemovedFromLiveView() || evicted.ID != a.ID || evicted.RowVersion <= rows[0].RowVersion {
		t.Fatalf("eviction = %+v", evicted)
	}
	after := newRequestState("later", "chat", 1, 2)
	next := waitFrame(t, updates)
	if next.ID != after.ID || next.RemovedFromLiveView() {
		t.Fatalf("post-snapshot delta = %+v", next)
	}
}

func TestLiveViewFreezesExpiryEvenWhenNewerRowExpiresFirst(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	now := time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC)
	withLiveStateClock(t, &now)
	withFinishedRetentionForTest(t, 60)
	a := newRequestState("a", "chat", 1, 1)
	a.markSuccess()
	withFinishedRetentionForTest(t, 30)
	now = now.Add(time.Second)
	b := newRequestState("b", "chat", 1, 1)
	b.markSuccess()
	now = now.Add(30 * time.Second)
	rows := GetRequestStateSnapshot()
	if len(rows) != 1 || rows[0].ID != a.ID || rows[0].ExpiresAt.Sub(now) != 29*time.Second {
		t.Fatalf("frozen TTL mismatch: %+v", rows)
	}
}

func TestLiveViewSemanticBytesAndExplicitUsage(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	now := time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC)
	withLiveStateClock(t, &now)
	withLiveProgressInterval(t, 0)
	a := newRequestState("a", "chat", 1, 1)
	b := newRequestState("b", "chat", 1, 1)
	a.observeDeliveredStreamChunk(liveTextChunk("abcdefghi"))
	for _, ch := range "abcdefghi" {
		b.observeDeliveredStreamChunk(liveTextChunk(string(ch)))
	}
	for _, s := range []*RequestState{a, b} {
		v := RedactRequestState(s, false)
		if v.OutputTokens != 3 || v.FirstOutputMs != 0 || !v.FirstOutputKnown {
			t.Fatalf("aggregate / sub-millisecond first output: %+v", v)
		}
	}

	c := newRequestState("c", "chat", 1, 1)
	c.observeDeliveredStreamChunk(liveTextChunk(""))
	usage := func(raw string) {
		var u transformerModel.Usage
		if err := json.Unmarshal([]byte(raw), &u); err != nil {
			t.Fatal(err)
		}
		c.observeDeliveredStreamChunk(&transformerModel.InternalLLMResponse{Usage: &u})
	}
	usage(`{"prompt_tokens":20}`)
	if v := RedactRequestState(c, false); v.FirstOutputKnown || v.OutputTokenSource != "" {
		t.Fatalf("empty/prompt-only not unknown: %+v", v)
	}
	for _, raw := range []string{`{"completion_tokens":0}`, `{"output_tokens":0}`} {
		usage(raw)
		if v := RedactRequestState(c, false); v.FirstOutputKnown || v.OutputTokens != 0 || v.OutputTokenSource != liveOutputSourceUpstream {
			t.Fatalf("explicit usage-only zero: %+v", v)
		}
	}
	usage(`{"completion_tokens":12}`)
	if RedactRequestState(c, false).FirstOutputKnown {
		t.Fatal("usage-only frame invented first content")
	}
	now = now.Add(400 * time.Microsecond)
	c.observeDeliveredStreamChunk(liveTextChunk("a"))
	if v := RedactRequestState(c, false); !v.FirstOutputKnown || v.FirstOutputMs != 0 || v.OutputTokens != 12 {
		t.Fatalf("first content after usage: %+v", v)
	}
}

func TestLiveViewFlushesQuietTailWithoutAnotherChunk(t *testing.T) {
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	withLiveProgressInterval(t, 60*time.Millisecond)
	s := newRequestState("m", "chat", 1, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, updates := SubscribeLiveView(ctx, func(*RequestState) bool { return true })
	defer UnsubscribeRequestState(updates)
	s.observeDeliveredStreamChunk(liveTextChunk("abcd"))
	if got := waitFrame(t, updates); got.OutputTokens != 1 {
		t.Fatalf("first = %+v", got)
	}
	s.observeDeliveredStreamChunk(liveTextChunk("efgh"))
	if got := waitFrame(t, updates); got.OutputTokens != 2 || got.Status != "running" {
		t.Fatalf("quiet tail = %+v", got)
	}
	s.markSuccess()
	if got := waitFrame(t, updates); got.OutputTokens != 2 || got.Status != "success" {
		t.Fatalf("terminal flush = %+v", got)
	}
}
