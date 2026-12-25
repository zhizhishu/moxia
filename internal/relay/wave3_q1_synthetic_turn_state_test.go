package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestWave3Q1CompatibilityTimerCompletionDoesNotCommitTurnStateOrHistory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-q1-synthetic-completion-model"

	var (
		mu    sync.Mutex
		calls int
		seen  []string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		seen = append(seen, r.Header.Get(codexTurnStateHeader))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			w.Header().Set(codexTurnStateHeader, "opaque-synth")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			for _, event := range []string{
				`{"type":"response.created","response":{"id":"resp_synth_q1","object":"response","created_at":1,"model":"` + modelName + `","status":"in_progress","output":[]}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_synth","type":"function_call","call_id":"call_synth","name":"shell_command","arguments":"","status":"in_progress"}}`,
				`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"command\":\"pwd\"}"}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_synth","type":"function_call","call_id":"call_synth","name":"shell_command","arguments":"{\"command\":\"pwd\"}","status":"completed"}}`,
			} {
				_, _ = io.WriteString(w, "data: "+event+"\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
			// Keep the upstream open past the one-second compatibility grace
			// period so the relay's timer synthesizes the completion.
			time.Sleep(1300 * time.Millisecond)
			return
		}
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_synth_q1_second","object":"response","created_at":1,"model":"` + modelName + `","status":"in_progress","output":[]}}`,
			`data: {"type":"response.completed","response":{"id":"resp_synth_q1_second","object":"response","created_at":1,"model":"` + modelName + `","status":"completed","output":[{"id":"msg_ok","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			`data: [DONE]`,
			"",
		}, "\n\n"))
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-q1-synth-completion", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	headers := map[string]string{
		"Session-Id":            "wave3-q1-synth-session",
		"X-Codex-Turn-Metadata": `{"turn_id":"turn-synth","session_id":"wave3-q1-synth-session"}`,
	}
	body := `{"model":"` + modelName + `","stream":true,"parallel_tool_calls":false,"input":"hi"}`
	first := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses", body, headers, key.ID, user.ID)
	if first.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	if !strings.Contains(first.Body.String(), "response.completed") {
		t.Fatalf("compatibility completion should still produce a client terminal: %s", first.Body.String())
	}
	if _, ok := responsesSessionOwner("resp_synth_q1"); ok {
		t.Fatal("compatibility timer completion recorded half history/session for resp_synth_q1")
	}
	second := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses", body, headers, key.ID, user.ID)
	if second.Code != http.StatusOK {
		t.Fatalf("second status=%d body=%s", second.Code, second.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 2 {
		t.Fatalf("upstream calls=%d want >=2", len(seen))
	}
	if seen[1] != "" {
		t.Fatalf("compatibility timer completion committed turn-state to the next turn: %q", seen[1])
	}
}
