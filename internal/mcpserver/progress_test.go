package mcpserver

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type recordingNotifier struct {
	mu     sync.Mutex
	notes  []*mcp.ProgressNotificationParams
	signal chan struct{}
}

func newRecordingNotifier() *recordingNotifier {
	return &recordingNotifier{signal: make(chan struct{}, 1)}
}

func (n *recordingNotifier) NotifyProgress(_ context.Context, params *mcp.ProgressNotificationParams) error {
	note := *params
	n.mu.Lock()
	n.notes = append(n.notes, &note)
	n.mu.Unlock()
	select {
	case n.signal <- struct{}{}:
	default:
	}
	return nil
}

func (n *recordingNotifier) snapshot() []*mcp.ProgressNotificationParams {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]*mcp.ProgressNotificationParams, len(n.notes))
	copy(out, n.notes)
	return out
}

func waitForNotes(t *testing.T, notifier *recordingNotifier, count int) []*mcp.ProgressNotificationParams {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		notes := notifier.snapshot()
		if len(notes) >= count {
			return notes
		}
		select {
		case <-notifier.signal:
		case <-timer.C:
			t.Fatalf("timed out waiting for %d progress notifications; got %+v", count, notes)
		}
	}
}

func TestProgressTokenPresence(t *testing.T) {
	if _, ok := progressToken(nil); ok {
		t.Fatal("nil params must not report a progress token")
	}
	cases := []struct {
		name   string
		meta   mcp.Meta
		token  any
		exists bool
	}{
		{"absent", mcp.Meta{}, nil, false},
		{"nil map", nil, nil, false},
		{"explicit null", mcp.Meta{progressTokenKey: nil}, nil, false},
		{"integer zero", mcp.Meta{progressTokenKey: 0}, 0, true},
		{"float zero", mcp.Meta{progressTokenKey: float64(0)}, float64(0), true},
		{"empty string", mcp.Meta{progressTokenKey: ""}, "", true},
		{"string", mcp.Meta{progressTokenKey: "tok"}, "tok", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token, ok := progressToken(&mcp.CallToolParamsRaw{Meta: tc.meta})
			if ok != tc.exists || token != tc.token {
				t.Fatalf("progressToken = %#v, %v; want %#v, %v", token, ok, tc.token, tc.exists)
			}
		})
	}
}

func TestProgressReporterHeartbeatAndCompletion(t *testing.T) {
	notifier := newRecordingNotifier()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reporter := newProgressReporter(ctx, notifier, "token", "probe", 2*time.Millisecond)
	notes := waitForNotes(t, notifier, 3)
	reporter.complete(context.Background(), "probe complete")
	notes = notifier.snapshot()
	if len(notes) < 3 {
		t.Fatalf("progress notes = %+v", notes)
	}
	if notes[0].Progress != progressStart || notes[0].Total != progressTotal {
		t.Fatalf("first progress = %+v, want 0/100", notes[0])
	}
	last := notes[len(notes)-1]
	if last.Progress != progressComplete || last.Total != progressTotal {
		t.Fatalf("completion = %+v, want 100/100", last)
	}
	heartbeats := 0
	for i, note := range notes[1 : len(notes)-1] {
		if note.Progress <= 0 || note.Progress > progressHeartbeatLimit || note.Total != progressTotal {
			t.Fatalf("heartbeat[%d] = %+v", i, note)
		}
		if i > 0 && note.Progress < notes[i].Progress {
			t.Fatalf("progress went backwards at %d: %+v", i, notes)
		}
		heartbeats++
	}
	if heartbeats == 0 {
		t.Fatalf("no heartbeat escaped before completion: %+v", notes)
	}
	select {
	case <-reporter.done:
	default:
		t.Fatal("complete returned before the heartbeat goroutine stopped")
	}
}

// A slow image call must keep producing liveness heartbeats after the capped
// value reaches 90. The value is allowed to hold at 90, but the notifications
// must continue every interval until stop, never reaching 100 on their own.
func TestProgressReporterHeartbeatsContinueAtCeiling(t *testing.T) {
	notifier := newRecordingNotifier()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reporter := newProgressReporter(ctx, notifier, "token", "probe", 2*time.Millisecond)
	// 0 + nine rising heartbeats reaches 90; wait for several more intervals so
	// the "held at 90" liveness notifications are observed, not just one.
	notes := waitForNotes(t, notifier, 14)
	previous := -1.0
	firstAtCeiling := -1
	atCeiling := 0
	for i, note := range notes {
		if note.Total != progressTotal {
			t.Fatalf("heartbeat[%d] total = %v", i, note.Total)
		}
		if note.Progress > progressHeartbeatLimit {
			t.Fatalf("heartbeat[%d] exceeded the ceiling before completion: %+v", i, note)
		}
		if note.Progress < previous {
			t.Fatalf("progress went backwards at %d: %+v", i, notes)
		}
		if note.Progress == progressHeartbeatLimit {
			if firstAtCeiling < 0 {
				firstAtCeiling = i
			}
			atCeiling++
			wantMessage := "probe still running; waiting for the upstream call to finish"
			if note.Message != wantMessage {
				t.Fatalf("ceiling heartbeat[%d] message = %q, want %q", i, note.Message, wantMessage)
			}
		}
		previous = note.Progress
	}
	if firstAtCeiling < 0 || atCeiling < 5 {
		t.Fatalf("heartbeats did not persist at the 90 ceiling: first=%d count=%d notes=%+v", firstAtCeiling, atCeiling, notes)
	}

	reporter.stop()
	select {
	case <-reporter.done:
	default:
		t.Fatal("stop returned before the heartbeat goroutine stopped")
	}
	for _, note := range notifier.snapshot() {
		if note.Progress > progressHeartbeatLimit {
			t.Fatalf("notification above the ceiling after stop: %+v", note)
		}
	}
}

func TestProgressReporterErrorAndCancellationStopWithoutCompletion(t *testing.T) {
	t.Run("stop-without-complete", func(t *testing.T) {
		notifier := newRecordingNotifier()
		reporter := newProgressReporter(context.Background(), notifier, "token", "probe", time.Hour)
		waitForNotes(t, notifier, 1)
		reporter.stop()
		reporter.stop() // idempotent
		for _, note := range notifier.snapshot() {
			if note.Progress == progressComplete {
				t.Fatalf("error path claimed completion: %+v", note)
			}
		}
		select {
		case <-reporter.done:
		default:
			t.Fatal("stop returned before the heartbeat goroutine stopped")
		}
	})

	t.Run("canceled-context", func(t *testing.T) {
		notifier := newRecordingNotifier()
		ctx, cancel := context.WithCancel(context.Background())
		reporter := newProgressReporter(ctx, notifier, "token", "probe", 2*time.Millisecond)
		waitForNotes(t, notifier, 1)
		cancel()
		select {
		case <-reporter.done:
		case <-time.After(2 * time.Second):
			t.Fatal("heartbeat goroutine did not stop after cancellation")
		}
		for _, note := range notifier.snapshot() {
			if note.Progress == progressComplete {
				t.Fatalf("canceled request claimed completion: %+v", note)
			}
		}
	})
}

func TestProgressReporterConcurrentStopAndComplete(t *testing.T) {
	notifier := newRecordingNotifier()
	reporter := newProgressReporter(context.Background(), notifier, "token", "probe", time.Hour)
	waitForNotes(t, notifier, 1)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				reporter.complete(context.Background(), "probe complete")
			} else {
				reporter.stop()
			}
		}(i)
	}
	wg.Wait()
	completions := 0
	for _, note := range notifier.snapshot() {
		if note.Progress == progressComplete {
			completions++
		}
	}
	if completions != 1 {
		t.Fatalf("completions = %d, want exactly one: %+v", completions, notifier.snapshot())
	}
}

// connectProgressProbe builds an in-memory SDK server/client pair whose tools
// exercise the same progress reporter used by the production image handlers.
func connectProgressProbe(t *testing.T, interval, hold time.Duration, reporters chan<- *progressReporter) (*mcp.ClientSession, <-chan *mcp.ProgressNotificationParams) {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "progress-probe", Version: "1"}, nil)
	addProbeTool := func(name string, handler func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error)) {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, handler)
	}
	addProbeTool("progress_probe", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var reporter *progressReporter
		if token, ok := progressToken(req.Params); ok {
			reporter = newProgressReporter(ctx, req.Session, token, "probe", interval)
			if reporters != nil {
				reporters <- reporter
			}
			defer reporter.stop()
		}
		timer := time.NewTimer(hold)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return toolError(499, "canceled"), nil
		case <-timer.C:
		}
		if reporter != nil {
			reporter.complete(ctx, "probe complete")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	addProbeTool("progress_error", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if token, ok := progressToken(req.Params); ok {
			reporter := newProgressReporter(ctx, req.Session, token, "probe", interval)
			defer reporter.stop()
		}
		return toolError(502, "probe failure"), nil
	})
	addProbeTool("progress_block", func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if token, ok := progressToken(req.Params); ok {
			reporter := newProgressReporter(ctx, req.Session, token, "probe", interval)
			if reporters != nil {
				reporters <- reporter
			}
			defer reporter.stop()
		}
		<-ctx.Done()
		return toolError(499, "canceled"), nil
	})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	notes := make(chan *mcp.ProgressNotificationParams, 64)
	client := mcp.NewClient(&mcp.Implementation{Name: "progress-client", Version: "1"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			note := *req.Params
			select {
			case notes <- &note:
			default:
			}
		},
	})
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, notes
}

func TestProgressReporterActualSDKNotifications(t *testing.T) {
	t.Run("token-heartbeat-success", func(t *testing.T) {
		session, notes := connectProgressProbe(t, 2*time.Millisecond, 25*time.Millisecond, nil)
		params := &mcp.CallToolParams{Name: "progress_probe"}
		params.SetProgressToken("sdk-token")
		result, err := session.CallTool(context.Background(), params)
		if err != nil || result.IsError {
			t.Fatalf("probe call = %+v %v", result, err)
		}
		var got []*mcp.ProgressNotificationParams
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		for {
			select {
			case note := <-notes:
				got = append(got, note)
				if note.Progress == progressComplete {
					goto complete
				}
			case <-timer.C:
				t.Fatalf("no completion notification; got %+v", got)
			}
		}
	complete:
		if got[0].Progress != progressStart || got[0].Total != progressTotal {
			t.Fatalf("first SDK progress = %+v", got[0])
		}
		last := got[len(got)-1]
		if last.Progress != progressComplete || last.Total != progressTotal {
			t.Fatalf("last SDK progress = %+v", last)
		}
		heartbeats := 0
		for _, note := range got[1 : len(got)-1] {
			if note.Progress > progressStart && note.Progress <= progressHeartbeatLimit {
				heartbeats++
			}
		}
		if heartbeats == 0 {
			t.Fatalf("SDK transport delivered no heartbeat: %+v", got)
		}
	})

	t.Run("no-token-stays-silent", func(t *testing.T) {
		session, notes := connectProgressProbe(t, 2*time.Millisecond, 10*time.Millisecond, nil)
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "progress_probe"})
		if err != nil || result.IsError {
			t.Fatalf("probe call = %+v %v", result, err)
		}
		select {
		case note := <-notes:
			t.Fatalf("no-token probe sent progress: %+v", note)
		default:
		}
	})

	t.Run("error-does-not-complete", func(t *testing.T) {
		session, notes := connectProgressProbe(t, 2*time.Millisecond, 10*time.Millisecond, nil)
		params := &mcp.CallToolParams{Name: "progress_error"}
		params.SetProgressToken("sdk-error-token")
		result, err := session.CallTool(context.Background(), params)
		if err != nil || !result.IsError {
			t.Fatalf("probe error call = %+v %v", result, err)
		}
		for {
			select {
			case note := <-notes:
				if note.Progress == progressComplete {
					t.Fatalf("error probe claimed completion: %+v", note)
				}
			default:
				return
			}
		}
	})

	t.Run("cancel-stops-reporter", func(t *testing.T) {
		reporters := make(chan *progressReporter, 1)
		session, notes := connectProgressProbe(t, 2*time.Millisecond, time.Minute, reporters)
		params := &mcp.CallToolParams{Name: "progress_block"}
		params.SetProgressToken("sdk-cancel-token")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		if _, err := session.CallTool(ctx, params); err == nil {
			t.Fatal("canceled tool call returned no error")
		}
		// Closing the session guarantees the in-memory server observes the
		// disconnect even if the cancellation notification races the timeout.
		_ = session.Close()
		var reporter *progressReporter
		select {
		case reporter = <-reporters:
		case <-time.After(2 * time.Second):
			t.Fatal("tool handler never started the reporter")
		}
		select {
		case <-reporter.done:
		case <-time.After(2 * time.Second):
			t.Fatal("reporter goroutine survived client cancellation")
		}
		for {
			select {
			case note := <-notes:
				if note.Progress == progressComplete {
					t.Fatalf("canceled call claimed completion: %+v", note)
				}
			default:
				return
			}
		}
	})
}
