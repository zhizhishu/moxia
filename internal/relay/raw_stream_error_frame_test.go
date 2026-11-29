package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// raw 链共用 proxySSEWithOptions 读取器：上游「无事件名、多行 data 的错误 JSON」也必须按
// 完整帧识别，客户端只拿到 clientSafeUpstreamMessage 打码后的一句，上游 key/URL 原文
// 一个字母都不许泄给客户端（Fusion 预审第 4 条，用户 11-28 15:32/15:45 收尾欠债）。
func TestRawProtocolMultiLineErrorFrameIsRedactedForTheClient(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	const upstreamKey = "sk-raw-redact-secret"
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// 一帧错误 JSON 拆成两行 data、没有 event: 名；原文里埋 key 和上游地址。
		_, _ = w.Write([]byte("data: {\"error\":\n" +
			`data: {"message":"upstream rejected the key ` + upstreamKey + ` at ` + upstreamURL + `/v1","type":"invalid_request_error"}}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(upstream.Close)
	upstreamURL = upstream.URL

	channel := dbmodel.Channel{
		Name:         "raw-redact-frame",
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: upstreamKey}},
		Model:        "raw-redact-model",
		ModelMapping: map[string]string{"raw-redact-alias": "raw-redact-model"},
		Priority:     1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/completions",
		strings.NewReader(`{"model":"raw-redact-alias","stream":true,"prompt":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)

	body := rec.Body.String()
	if strings.Contains(body, upstreamKey) {
		t.Fatalf("client stream must not contain the upstream key, got %q", body)
	}
	if strings.Contains(body, upstreamURL) {
		t.Fatalf("client stream must not contain the upstream URL, got %q", body)
	}
	if !strings.Contains(body, "data:") {
		t.Fatalf("client must receive a safe error frame, got %q", body)
	}
	if got := strings.Count(body, "\ndata: "); got != 0 || !strings.HasPrefix(body, "data: ") {
		t.Fatalf("exactly one safe error data frame expected, got %q", body)
	}
	if !strings.Contains(body, "upstream_error") {
		t.Fatalf("safe frame must carry upstream_error type, got %q", body)
	}
}
