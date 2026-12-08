package mcpserver_test

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testProgressNotifications(t *testing.T, e *environment) {
	t.Helper()
	const successToken = "mcp-progress-token"
	const errorToken = "mcp-progress-error"

	// Step 1: a token-carrying call reports 0/100 first and 100/100 last, and
	// every notification must carry the token this call asked for. The step owns
	// its collector and session, so it cannot observe another call's
	// notifications.
	successCollector := newProgressCollector()
	successSession := connectWith(t, e, e.keys[0], connectOptions{mcpOptions: &mcp.ClientOptions{ProgressNotificationHandler: successCollector.handle}})
	params := &mcp.CallToolParams{Name: "generate_image", Arguments: map[string]any{"prompt": "a fake octopus", "n": 1}}
	params.SetProgressToken(successToken)
	result, err := callParams(successSession, params)
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("progress generate = %+v %v", result, err)
	}
	// Wait for the terminal 100/100 notification instead of a note count: a slow
	// call emits 10/20/... heartbeats first, so stopping at two notes would check
	// "last progress" before the call had completed.
	completed := func(notes []*mcp.ProgressNotificationParams) bool {
		return len(notes) >= 2 && notes[len(notes)-1].Progress == 100
	}
	notes := successCollector.waitFor(t, completed)
	if len(notes) < 2 {
		t.Fatalf("progress notifications = %+v", notes)
	}
	if notes[0].Progress != 0 || notes[0].Total != 100 {
		t.Fatalf("first progress = %+v, want 0/100", notes[0])
	}
	last := notes[len(notes)-1]
	if last.Progress != 100 || last.Total != 100 {
		t.Fatalf("last progress = %+v, want 100/100", last)
	}
	for i, note := range notes {
		if note.ProgressToken != successToken {
			t.Fatalf("progress token[%d] = %#v, want %q", i, note.ProgressToken, successToken)
		}
		if note.Total != 100 {
			t.Fatalf("progress total[%d] = %v", i, note.Total)
		}
		if i > 0 && note.Progress < notes[i-1].Progress {
			t.Fatalf("progress went backwards at %d: %+v", i, notes)
		}
	}

	// Step 2: an error result must never be followed by a 100/100 completion.
	// Progress notifications are delivered asynchronously, so a collector shared
	// with step 1 could still receive step 1's terminal 100/100 after its call
	// returned and turn this assertion into a false failure. The error call gets
	// its own session and collector, and every notification it produces must
	// carry the error token.
	errorCollector := newProgressCollector()
	errorSession := connectWith(t, e, e.keys[0], connectOptions{mcpOptions: &mcp.ClientOptions{ProgressNotificationHandler: errorCollector.handle}})
	params = &mcp.CallToolParams{Name: "generate_image", Arguments: map[string]any{"prompt": "fake", "model": "not-in-key-whitelist"}}
	params.SetProgressToken(errorToken)
	result, err = callParams(errorSession, params)
	if err != nil || !result.IsError {
		t.Fatalf("progress error call = %+v %v", result, err)
	}
	// The error path still reports its 0/100 start, so wait for that event and
	// then check every notification this call produced.
	started := func(notes []*mcp.ProgressNotificationParams) bool { return len(notes) > 0 }
	errorNotes := errorCollector.waitFor(t, started)
	if len(errorNotes) == 0 {
		t.Fatal("error call emitted no progress notification")
	}
	for i, note := range errorNotes {
		if note.ProgressToken != errorToken {
			t.Fatalf("error progress token[%d] = %#v, want %q", i, note.ProgressToken, errorToken)
		}
		if note.Progress == 100 {
			t.Fatalf("error call claimed completion: %+v", note)
		}
	}

	// Step 3: without a token there must be no progress notifications at all.
	// The no-token path never starts a reporter, so this needs no waiting; a
	// fresh session and collector keep earlier calls' in-flight notifications
	// out of the assertion.
	noTokenCollector := newProgressCollector()
	noTokenSession := connectWith(t, e, e.keys[0], connectOptions{mcpOptions: &mcp.ClientOptions{ProgressNotificationHandler: noTokenCollector.handle}})
	result = mustCallTool(t, noTokenSession, map[string]any{"prompt": "a fake octopus", "n": 1}, "generate_image")
	if result.IsError {
		t.Fatalf("no-token generate = %+v", result)
	}
	if notes := noTokenCollector.snapshot(); len(notes) != 0 {
		t.Fatalf("no-token call emitted progress: %+v", notes)
	}
}
