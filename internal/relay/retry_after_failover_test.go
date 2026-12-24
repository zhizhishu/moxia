package relay

// 某个候选回 429 + Retry-After 时，本轮仍立即尝试其它候选：Retry-After 只给「下一救援轮」
// 设请求级下限，不让整个请求干等。用户要求的是自动救援先换渠道、不让客户端白等。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const retryAfterFailoverOKBody = `{"id":"chatcmpl-ra-failover","object":"chat.completion","created":1,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok after failover"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`

func retryAfterFailoverChannel(t *testing.T, name, url string, priority int) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:         name,
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		Model:        "upstream-model",
		ModelMapping: map[string]string{"request-model": "upstream-model"},
		Priority:     priority,
		BaseUrls:     []dbmodel.BaseUrl{{URL: url}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: name + "-key"}},
	}
	if err := op.ChannelCreate(&channel, context.Background()); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	balancer.ResetChannel(channel.ID)
	return channel
}

func TestRetryAfterOnOneChannelStillFailsOverImmediately(t *testing.T) {
	setupRescueDeadlineDB(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)

	var aHits, bHits atomic.Int32
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(a03TransientRateLimitBody))
	}))
	t.Cleanup(upA.Close)
	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(retryAfterFailoverOKBody))
	}))
	t.Cleanup(upB.Close)
	retryAfterFailoverChannel(t, "ra-failover-a", upA.URL, 1)
	retryAfterFailoverChannel(t, "ra-failover-b", upB.URL, 2)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
		"model":"request-model",
		"messages":[{"role":"user","content":"ping"}]
	}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	started := time.Now()
	Handler(inbound.InboundTypeOpenAIChat, c)
	elapsed := time.Since(started)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ok after failover") {
		t.Fatalf("request must fail over to channel B and succeed, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := bHits.Load(); got != 1 {
		t.Fatalf("channel B must serve the request exactly once, got %d", got)
	}
	if got := aHits.Load(); got > 1 {
		t.Fatalf("channel A must not be re-hit inside its Retry-After, got %d", got)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("a Retry-After on one channel must not delay failover to another: took %s", elapsed)
	}
}
