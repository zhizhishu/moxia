package mcpserver_test

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testProgressNotifications(t *testing.T, e *environment) {
	t.Helper()
	collector := newProgressCollector()
	session := connectWith(t, e, e.keys[0], connectOptions{mcpOptions: &mcp.ClientOptions{ProgressNotificationHandler: collector.handle}})
	params := &mcp.CallToolParams{Name: "generate_image", Arguments: map[string]any{"prompt": "a fake octopus", "n": 1}}
	params.SetProgressToken("mcp-progress-token")
	result, err := callParams(session, params)
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("progress generate = %+v %v", result, err)
	}
	notes := collector.waitFor(t, 2)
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
		if note.Total != 100 {
			t.Fatalf("progress total[%d] = %v", i, note.Total)
		}
		if i > 0 && note.Progress < notes[i-1].Progress {
			t.Fatalf("progress went backwards at %d: %+v", i, notes)
		}
	}

	// An error result must never be followed by a 100/100 completion.
	collector.reset()
	params = &mcp.CallToolParams{Name: "generate_image", Arguments: map[string]any{"prompt": "fake", "model": "not-in-key-whitelist"}}
	params.SetProgressToken("mcp-progress-error")
	result, err = callParams(session, params)
	if err != nil || !result.IsError {
		t.Fatalf("progress error call = %+v %v", result, err)
	}
	for _, note := range collector.snapshot() {
		if note.Progress == 100 {
			t.Fatalf("error call claimed completion: %+v", note)
		}
	}

	// Without a token there must be no progress notifications at all.
	collector.reset()
	result = mustCallTool(t, session, map[string]any{"prompt": "a fake octopus", "n": 1}, "generate_image")
	if result.IsError {
		t.Fatalf("no-token generate = %+v", result)
	}
	if notes := collector.snapshot(); len(notes) != 0 {
		t.Fatalf("no-token call emitted progress: %+v", notes)
	}
}
