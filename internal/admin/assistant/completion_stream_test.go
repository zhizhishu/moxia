package assistant

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay"
)

func assistantTestStreamWriter(t *testing.T, tools bool, delta func(string) error) *assistantStreamWriter {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &assistantStreamWriter{ctx: ctx, cancel: cancel, header: http.Header{}, tools: tools, delta: delta}
}

func TestAssistantStreamRequiresTerminalAndReceipt(t *testing.T) {
	var got strings.Builder
	w := assistantTestStreamWriter(t, false, func(text string) error {
		got.WriteString(text)
		return nil
	})
	wire := ": keepalive\r\n\r\n" + `data: {"choices":[{"delta":{"role":"assistant","reasoning":"hidden"}}]}` + "\r\n\r\n" +
		`data: {"choices":[{"delta":{"content":"中文"}}]}` + "\n\n" + `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	for i := 0; i < len(wire); i++ { // even a split UTF-8 code point must survive
		if n, err := w.Write([]byte{wire[i]}); err != nil || n != 1 {
			t.Fatalf("fragment %d: %v", i, err)
		}
	}
	resp := agentTestResponse("中文")
	paid := &relay.ChannelTestReceipt{Settled: true, Success: true, Stream: true}
	if got.String() != "中文" || w.complete(paid, resp) {
		t.Fatal("expected only provisional visible text before [DONE]")
	}
	if _, err := w.Write([]byte("data: [DONE]\n\n")); err != nil || !w.complete(paid, resp) {
		t.Fatal("complete relay turn rejected")
	}
	for _, receipt := range []*relay.ChannelTestReceipt{nil, {Success: true, Stream: true}, {Settled: true, Stream: true}, {Settled: true, Success: true}} {
		if w.complete(receipt, resp) {
			t.Fatal("unsettled, failed or non-stream receipt accepted")
		}
	}
	*resp.Choices[0].FinishReason = "length"
	if w.complete(paid, resp) {
		t.Fatal("contradictory final response accepted")
	}
	if _, err := w.Write([]byte("data: [DONE]\n\n")); err == nil || w.complete(paid, agentTestResponse("中文")) {
		t.Fatal("duplicate terminal accepted")
	}
}

func TestAssistantStreamRejectsInvalidToolFragments(t *testing.T) {
	chunk := func(delta string) string {
		return `data: {"choices":[{"index":0,"delta":` + delta + `}]}` + "\n\n"
	}
	start := chunk(`{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{"}}]}`)
	for _, tc := range []struct {
		name  string
		tools bool
		wire  string
	}{
		{"plain", false, start},
		{"legacy", true, chunk(`{"function_call":{"name":"lookup","arguments":"{}"}}`)},
		{"parallel", true, chunk(`{"tool_calls":[{"index":0},{"index":1}]}`)},
		{"next index", true, start + chunk(`{"tool_calls":[{"index":1}]}`)},
		{"identity swap", true, start + chunk(`{"tool_calls":[{"index":0,"id":"call_2"}]}`)},
		{"name swap", true, start + chunk(`{"tool_calls":[{"index":0,"function":{"name":"draft"}}]}`)},
		{"type swap", true, start + chunk(`{"tool_calls":[{"index":0,"type":"custom"}]}`)},
		{"mixed", true, start + chunk(`{"content":"hidden"}`)},
		{"native", true, chunk(`{"content":[{"type":"server_tool_use","text":"hidden"}]}`)},
		{"too large", true, start + chunk(`{"tool_calls":[{"function":{"arguments":"`+strings.Repeat("x", maxAgentArgumentBytes)+`"}}]}`)},
		{"wrong finish", true, start + `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n"},
		{"no finish", true, start + "data: [DONE]\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := assistantTestStreamWriter(t, tc.tools, func(string) error {
				t.Error("tool data reached visible output")
				return nil
			})
			if _, err := w.Write([]byte(tc.wire)); err == nil || w.ctx.Err() == nil || !w.failed {
				t.Fatal("bad tool turn did not stop the relay")
			}
		})
	}
}

func TestAssistantStreamStopsOnWriteFailure(t *testing.T) {
	calls := 0
	w := assistantTestStreamWriter(t, true, func(string) error {
		calls++
		return errors.New("private transport error")
	})
	chunk := `data: {"choices":[{"delta":{"content":"text"}}]}` + "\n\n"
	if _, err := w.Write([]byte(chunk + chunk)); err != errCompletionFailed || calls != 1 || w.ctx.Err() == nil {
		t.Fatal("write failure leaked, retried or did not cancel upstream")
	}
}

func TestAssistantStreamNoPaidFallback(t *testing.T) {
	original := dbmodel.Channel{Type: dbmodel.ChannelTypeOpenAIChat, ThinkingToContent: true,
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "fixture-a"}, {Enabled: true, ChannelKey: "fixture-b"}}}
	local := original
	if err := prepareAssistantStream(&local); err != nil || len(local.Keys) != 1 || local.ThinkingToContent || len(original.Keys) != 2 || !original.ThinkingToContent {
		t.Fatal("expected a single-key, reasoning-isolated run without touching the original target")
	}
	local.Type = dbmodel.ChannelTypeAnthropic
	if err := prepareAssistantStream(&local); err != ErrTargetUnavailable {
		t.Fatal("same-key stream downgrade cannot be disabled on this channel")
	}
}
