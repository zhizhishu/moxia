package relay

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestWave3Q1TruncatedStreamRecordsRealUsageOnChannelKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-q1-truncated-billing-model"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20, CacheRead: 2, CacheWrite: 15})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for _, payload := range []string{
			`{"id":"chatcmpl_trunc_bill","object":"chat.completion.chunk","created":1,"model":"` + modelName + `","choices":[{"index":0,"delta":{"role":"assistant"}}]}`,
			`{"id":"chatcmpl_trunc_bill","object":"chat.completion.chunk","created":1,"model":"` + modelName + `","choices":[{"index":0,"delta":{"content":"partial"}}]}`,
			`{"id":"chatcmpl_trunc_bill","object":"chat.completion.chunk","created":1,"model":"` + modelName + `","choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}}`,
		} {
			_, _ = io.WriteString(w, "data: "+payload+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	t.Cleanup(upstream.Close)
	channel := createPathTestChannel(t, ctx, "wave3-q1-trunc-billing", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	keyID := reloaded.Keys[0].ID

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, modelName)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", key.ID)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeOpenAIChat, c)

	wire := rec.Body.String()
	if !strings.Contains(wire, "moxia_upstream_stream_truncated") {
		t.Fatalf("expected truncated failure frame, got %q", wire)
	}
	if strings.Contains(wire, `"finish_reason":"stop"`) {
		t.Fatalf("truncated stream must not look successful: %q", wire)
	}

	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if afterUser.Balance >= 100 {
		t.Fatalf("truncated delivered stream was not billed to user: balance=%v", afterUser.Balance)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	gotKey := afterChannel.Keys[0]
	if gotKey.ID != keyID || gotKey.TotalCost <= 0 {
		t.Fatalf("truncated stream channel key cost=%v status=%d, want positive real usage cost (key=%+v)",
			gotKey.TotalCost, gotKey.StatusCode, gotKey)
	}
	if math.Abs(gotKey.TotalCost-(100-afterUser.Balance)) > 1e-9 {
		t.Fatalf("channel key cost %v differs from user-billed usage %v", gotKey.TotalCost, 100-afterUser.Balance)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		logs, err := op.RelayLogList(ctx, nil, nil, 1, 20, nil)
		if err != nil {
			t.Fatalf("list relay logs: %v", err)
		}
		for i := range logs {
			if logs[i].RequestModelName != modelName {
				continue
			}
			if logs[i].ErrorCode != upstreamStreamTruncatedCode {
				t.Fatalf("truncated stream logged as success/other error: code=%q error=%q", logs[i].ErrorCode, logs[i].Error)
			}
			if op.RelayLogSeverityValue(logs[i]) == "success" {
				t.Fatal("truncated stream was recorded as success")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no relay log for %q", modelName)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
