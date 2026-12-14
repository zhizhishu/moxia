package modeltest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestRecoveryNeedsDiscoveryAndArithmetic(t *testing.T) {
	const valid = `{"data":[{"id":"m"}]}`
	for _, tc := range []struct {
		name, discovery string
		wrong, only     bool
		get, post       int32
		recovered       bool
	}{
		{"both pass", valid, false, false, 1, 1, true},
		{"wrong answer", valid, true, false, 1, 1, false},
		{"error frame", `{"error":{"message":"denied"}}`, false, false, 1, 0, false},
		{"no models", `{"data":[]}`, false, false, 1, 0, false},
		{"arithmetic only", "", false, true, 0, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupModelTestDB(t)
			var get, post atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					get.Add(1)
					_, _ = w.Write([]byte(tc.discovery))
					return
				}
				post.Add(1)
				prompt, _ := circuitProbePromptFromChatBody(t, r)
				answer := circuitProbeExpectedFromPrompt(t, prompt)
				if tc.wrong {
					answer++
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(circuitProbeChatSSE(fmt.Sprint(answer))))
			}))
			defer server.Close()
			channel := circuitProbeChatChannel(server.URL, []dbmodel.ChannelKey{{ID: 1, Enabled: true, ChannelKey: "fixture"}})
			channel.CircuitMode, channel.DisableCircuitBreaker = dbmodel.CircuitModeGentle, true
			got := RunRecoveryProbe(ctx, channel, 1, "m", "openai_chat", "", tc.only)
			if (tc.wrong && !got.Attributable) || got.Recovered != tc.recovered || get.Load() != tc.get || post.Load() != tc.post {
				t.Fatalf("result=%q get=%d post=%d", got.Outcome, get.Load(), post.Load())
			}
		})
	}
}

func TestRecoverySkipsDiscoveryForExistingCLIChannel(t *testing.T) {
	ch := dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse}
	if !skipDiscovery(ch, "openai_responses") {
		t.Fatal("CLI channel must skip discovery")
	}
	ch.Cloak.Mode = "off"
	if skipDiscovery(ch, "openai_responses") {
		t.Fatal("disabled CLI mode should allow normal discovery")
	}
}
