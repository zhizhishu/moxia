package relay

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRoutingTraceSeqMonotonicAndSnapshotIsolation(t *testing.T) {
	ResetRoutingTraceForTest()
	t.Cleanup(ResetRoutingTraceForTest)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := SubscribeRoutingTrace(ctx)
	defer UnsubscribeRoutingTrace(sub)

	first := &RoutingTrace{
		ID:          10,
		StartedAt:   formatRoutingTime(time.Now().Add(-2 * time.Second)),
		Status:      "running",
		UserID:      1,
		UserName:    "alice",
		ClientLabel: "Claude Code",
		Endpoint:    "/v1/messages",
		Model:       "claude-sonnet-4-6",
		Tries: []RoutingTry{
			{Round: 1, ChannelID: 101, ChannelName: "ch-a", Done: true, Status: "error", HTTPStatus: 429, ErrorMsg: "rate limit"},
			{Round: 2, ChannelID: 102, ChannelName: "ch-b", Done: true, Status: "success", HTTPStatus: 200},
		},
		Done: true,
	}
	first.Status = "success"
	routingTraceState.insert(first)

	second := &RoutingTrace{
		ID:          11,
		StartedAt:   formatRoutingTime(time.Now().Add(-time.Second)),
		Status:      "failed",
		Done:        true,
		UserID:      2,
		UserName:    "bob",
		ClientLabel: "Codex",
		Endpoint:    "/v1/responses",
		Model:       "gpt-5.4",
		Tries: []RoutingTry{
			{Round: 1, ChannelID: 101, ChannelName: "ch-a", Done: true, Status: "error", HTTPStatus: 503},
		},
	}
	routingTraceState.insert(second)

	third := &RoutingTrace{
		ID:          12,
		StartedAt:   formatRoutingTime(time.Now()),
		Status:      "running",
		UserID:      1,
		UserName:    "alice",
		ClientLabel: "Cursor",
		Endpoint:    "/v1/chat/completions",
		Model:       "claude-sonnet-4-6",
	}
	routingTraceState.insert(third)

	// Drain initial 3 inserts and assert Seq starts at 1.
	for i := 0; i < 3; i++ {
		select {
		case got := <-sub:
			if got.Seq != 1 {
				t.Fatalf("insert #%d seq=%d, want 1", i, got.Seq)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for insert #%d", i)
		}
	}

	// Progress update increments Seq monotonically on trace 12.
	ReportRoutingStreamProgress(12, 128, 85)
	select {
	case got := <-sub:
		if got.ID != 12 || got.Seq != 2 {
			t.Fatalf("progress event id=%d seq=%d, want id=12 seq=2", got.ID, got.Seq)
		}
		if got.BytesSent != 128 || got.EstOutputTokens != 32 || got.TTFTMs != 85 || got.ContentAt <= 0 {
			t.Fatalf("unexpected progress fields: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for progress event")
	}

	// Global snapshot includes all 3 routes; UsersSeen ranks alice (2) before bob (1).
	all := GetRoutingSnapshot(0, 60)
	if len(all.Routes) != 3 || all.Routes[0].ID != 12 || all.Routes[2].ID != 10 {
		t.Fatalf("global routes order=%+v", all.Routes)
	}
	if all.Summary.Total != 3 || all.Summary.Rerouted != 1 || all.Summary.Errors != 1 {
		t.Fatalf("global summary=%+v, want total=3 rerouted=1 errors=1", all.Summary)
	}
	if len(all.UsersSeen) != 2 || all.UsersSeen[0].UserID != 1 || all.UsersSeen[0].RequestCount != 2 || all.UsersSeen[1].UserID != 2 {
		t.Fatalf("usersSeen=%+v, want alice(2) then bob(1)", all.UsersSeen)
	}

	// Single-user snapshot filters routes and summary strictly to user 2, while preserving global UsersSeen.
	bobOnly := GetRoutingSnapshot(2, 60)
	if len(bobOnly.Routes) != 1 || bobOnly.Routes[0].UserID != 2 {
		t.Fatalf("user 2 routes=%+v, want only user 2", bobOnly.Routes)
	}
	if bobOnly.Summary.Total != 1 || bobOnly.Summary.Rerouted != 0 || bobOnly.Summary.Errors != 1 {
		t.Fatalf("user 2 summary=%+v, want total=1 rerouted=0 errors=1", bobOnly.Summary)
	}
	if len(bobOnly.UsersSeen) != 2 {
		t.Fatalf("user 2 UsersSeen len=%d, want global 2", len(bobOnly.UsersSeen))
	}
}

func TestRoutingTraceEvictionKeepsRunningTraces(t *testing.T) {
	ResetRoutingTraceForTest()
	t.Cleanup(ResetRoutingTraceForTest)

	// Insert one running trace with ID 1, then exceed routingTraceLimit with completed traces.
	routingTraceState.insert(&RoutingTrace{ID: 1, Status: "running", Done: false, UserID: 1, Model: "m"})
	for id := uint64(2); id <= routingTraceLimit+20; id++ {
		routingTraceState.insert(&RoutingTrace{ID: id, Status: "success", Done: true, UserID: 1, Model: "m"})
	}

	snap := GetRoutingSnapshot(0, routingTraceLimit+50)
	if len(snap.Routes) != routingTraceLimit {
		t.Fatalf("len(routes)=%d, want %d", len(snap.Routes), routingTraceLimit)
	}
	foundRunning := false
	for _, r := range snap.Routes {
		if r.ID == 1 && !r.Done {
			foundRunning = true
			break
		}
	}
	if !foundRunning {
		t.Fatal("running trace ID 1 was evicted by completed traces")
	}
}

func TestRoutingTraceStreamProgressThrottle(t *testing.T) {
	ResetRoutingTraceForTest()
	t.Cleanup(ResetRoutingTraceForTest)

	sub := SubscribeRoutingTrace(context.Background())
	defer UnsubscribeRoutingTrace(sub)

	routingTraceState.insert(&RoutingTrace{ID: 99, Status: "running", Done: false, UserID: 3, Model: "m"})
	<-sub // insert

	// First progress broadcasts immediately; second within 350ms accumulates silently.
	ReportRoutingStreamProgress(99, 40, 120)
	first := <-sub
	if first.BytesSent != 40 || first.TTFTMs != 120 {
		t.Fatalf("first progress=%+v", first)
	}

	ReportRoutingStreamProgress(99, 60, 0)
	select {
	case unexpected := <-sub:
		t.Fatalf("expected second progress within 350ms to be throttled, got %+v", unexpected)
	case <-time.After(40 * time.Millisecond):
	}

	snap := GetRoutingSnapshot(0, 10)
	if len(snap.Routes) != 1 || snap.Routes[0].BytesSent != 100 || snap.Routes[0].EstOutputTokens != 25 {
		t.Fatalf("accumulated bytes=%+v, want 100 bytes / 25 est tokens", snap.Routes)
	}
}

func TestRoutingTraceSubscribeCancelAndDoubleUnsubscribe(t *testing.T) {
	ResetRoutingTraceForTest()
	t.Cleanup(ResetRoutingTraceForTest)

	ctx, cancel := context.WithCancel(context.Background())
	sub := SubscribeRoutingTrace(ctx)
	cancel()

	select {
	case _, open := <-sub:
		if open {
			t.Fatal("expected channel closed on ctx cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for channel close on ctx cancel")
	}
	// Must be idempotent and never panic.
	UnsubscribeRoutingTrace(sub)
}

func TestParseClientLabelAndNoSecretJSON(t *testing.T) {
	cases := map[string]string{
		"claude-cli/2.1.12": "Claude Code",
		"codex_cli_rs/0.9":  "Codex",
		"Cursor/0.48":       "Cursor",
		"OpenCode/1.0":      "OpenCode",
		"Cherry Studio":     "Cherry Studio",
		"Roo-Code/3.0":      "Roo Code",
		"Cline/2.0":         "Cline",
		"Antigravity/1.0":   "Antigravity",
		"python-httpx/0.27": "API",
		"":                  "API",
	}
	for ua, want := range cases {
		if got := ParseClientLabel(ua); got != want {
			t.Errorf("ParseClientLabel(%q)=%q, want %q", ua, got, want)
		}
	}

	payload, err := json.Marshal(RoutingTrace{
		ID:          1,
		Seq:         1,
		Status:      "success",
		Done:        true,
		UserID:      1,
		UserName:    "u",
		ClientLabel: "API",
		Endpoint:    "/v1/chat/completions",
		Model:       "gpt-5.4",
	})
	if err != nil {
		t.Fatalf("marshal RoutingTrace: %v", err)
	}
	text := string(payload)
	for _, forbidden := range []string{"request_content", "response_content", "upstream_request_body", "authorization"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("serialized RoutingTrace leaked forbidden field %q: %s", forbidden, text)
		}
	}
}
