package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestWave3Q1TerminalOnlyCompactionWithIDStreamingRelayDoesNotPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-q1-compaction-stream-model"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_q1_relay_compact","object":"response","created_at":1,"model":"` + modelName + `","status":"in_progress","output":[]}}`,
			`data: {"type":"response.completed","response":{"id":"resp_q1_relay_compact","object":"response","created_at":1,"model":"` + modelName + `","status":"completed","output":[{"id":"cmp_q1_relay","type":"compaction","encrypted_content":"gAAAArelay_terminal"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			`data: [DONE]`,
			"",
		}, "\n\n"))
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-q1-compaction-stream", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","stream":true,"input":"hi"}`, nil, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "gAAAArelay_terminal") || !strings.Contains(rec.Body.String(), `"type":"compaction"`) {
		t.Fatalf("terminal-only compaction lost from relay stream: %s", rec.Body.String())
	}
}
