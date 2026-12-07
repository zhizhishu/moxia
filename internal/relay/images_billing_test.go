package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay/bodycache"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// 同步与异步生图共用一份计费口径（images_billing.go）。

func TestImageRequestCountDefaultsAndClamps(t *testing.T) {
	cases := []struct {
		payload map[string]any
		want    int
	}{
		{nil, 1},
		{map[string]any{}, 1},
		{map[string]any{"n": float64(3)}, 3},
		{map[string]any{"n": "4"}, 4},
		{map[string]any{"n": float64(0)}, 1},
		{map[string]any{"n": float64(-2)}, 1},
		{map[string]any{"n": "abc"}, 1},
		{map[string]any{"n": float64(100000)}, imageRequestCountMax},
	}
	for _, c := range cases {
		if got := imageRequestCount(c.payload); got != c.want {
			t.Fatalf("imageRequestCount(%v) = %d, want %d", c.payload, got, c.want)
		}
	}
}

func TestMultipartImageCountReadsN(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("model", "m")
	fw, _ := w.CreateFormFile("image", "a.png")
	_, _ = fw.Write(bytes.Repeat([]byte{0x89}, 4096))
	_ = w.WriteField("n", "2")
	_ = w.Close()
	bc, err := bodycache.New(io.NopCloser(bytes.NewReader(buf.Bytes())))
	if err != nil {
		t.Fatalf("bodycache: %v", err)
	}
	defer bc.Close()
	if got := multipartImageCount(bc, w.Boundary()); got != 2 {
		t.Fatalf("multipart n = %d, want 2", got)
	}
}

// 配了按张价：同步生图按「单价 × n × 倍率」收，token 费用不再计入（token 数保留展示）。
func TestApplyImagePricingPerImageOverridesTokenCost(t *testing.T) {
	const modelName = "img-billing-perimage-model"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 5, Output: 40, PerCall: 0.25})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	m := newImagesRelayMetrics(1, 1, "", modelName, "images_generations", "/v1/images/generations")
	m.SetUsageFromImages(modelName, imagesUsage{InputTokens: 1000, OutputTokens: 4000})
	m.ApplyImagePricing(modelName, func() int { return 3 })

	if m.Stats.InputCost != 0 || m.Stats.OutputCost != 0.75 {
		t.Fatalf("cost = in %v out %v, want 0 / 0.75", m.Stats.InputCost, m.Stats.OutputCost)
	}
	if m.Stats.OutputToken != 4000 || m.BillingSnapshot.FinalOutputCost != 0.75 || m.BillingSnapshot.FinalInputCost != 0 {
		t.Fatalf("snapshot/tokens = %+v tokens %d", m.BillingSnapshot, m.Stats.OutputToken)
	}
}

// 没配按张价：保持原来的 token 计费，n 读都不读。
func TestApplyImagePricingKeepsTokenCostWithoutPerCall(t *testing.T) {
	const modelName = "img-billing-token-model"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 5, Output: 40})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	m := newImagesRelayMetrics(1, 1, "", modelName, "images_generations", "/v1/images/generations")
	m.SetUsageFromImages(modelName, imagesUsage{InputTokens: 1000, OutputTokens: 4000})
	m.ApplyImagePricing(modelName, func() int { t.Fatal("n must not be read for token pricing"); return 0 })

	want := 1000*5e-6 + 4000*40e-6
	if got := m.Stats.InputCost + m.Stats.OutputCost; math.Abs(got-want) > 1e-12 {
		t.Fatalf("cost = %v, want %v", got, want)
	}
}

// 端到端：同步 /v1/images/generations 配了按张价时，真的从余额里扣「单价 × n」，只扣一次。
// 删掉 ImagesHandler 里的 ApplyImagePricing 调用，这条会红（会按 token 价扣）。
func TestImagesHandlerChargesPerImagePrice(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"https://img.example/a.png"},{"url":"https://img.example/b.png"}],` +
			`"usage":{"input_tokens":1000,"output_tokens":4000}}`))
	}))
	t.Cleanup(upstream.Close)

	const modelName = "img-billing-sync-model"
	ch := dbmodel.Channel{
		Name:     "img-billing-channel",
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    modelName,
		Priority: 1,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "img-billing-secret"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 5, Output: 40, PerCall: 0.25})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-billing-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations",
		strings.NewReader(`{"model":"`+modelName+`","prompt":"two cats","n":2}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")

	ImagesHandler("/images/generations", c)

	if rec.Code != http.StatusOK {
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		t.Fatalf("images failed: %d %v", rec.Code, body)
	}
	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 10 - after.Balance; math.Abs(charged-0.5) > 1e-9 {
		t.Fatalf("charged %v, want 0.5 (0.25 × 2 images, not the token price)", charged)
	}
}

// imagesHandlerLatestLog 起一次同步图片请求（单一渠道 + 单一用户），回读它落下的那条日志。
//
// 【为什么要回读日志】按张计费时 Stats 上的费用是对的、扣钱也是对的，错的只有
// relay_logs 里那一列 Cost —— 它原来被 token 闸门包住，上游不回 usage 时永远写 0。
// 只看余额的用例（TestImagesHandlerChargesPerImagePrice）看不出这一列坏掉。
func imagesHandlerLatestLog(t *testing.T, modelName string, llmPrice *dbmodel.LLMPrice, upstreamBody string) dbmodel.RelayLog {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstreamBody))
	}))
	t.Cleanup(upstream.Close)

	ch := dbmodel.Channel{
		Name:     "img-log-" + modelName,
		Type:     outbound.OutboundTypeOpenAIChat,
		Enabled:  true,
		Model:    modelName,
		Priority: 1,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "img-log-secret"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	if llmPrice != nil {
		price.SetLLMPrice(modelName, *llmPrice)
		t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })
	}
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-log-user-" + modelName, Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations",
		strings.NewReader(`{"model":"`+modelName+`","prompt":"two cats","n":2}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")

	ImagesHandler("/images/generations", c)
	if rec.Code != http.StatusOK {
		t.Fatalf("images handler failed: %d %s", rec.Code, rec.Body.String())
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 5, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("relay log missing: %v (n=%d)", err, len(logs))
	}
	return logs[0]
}

// 同步按张出图：上游一个 token 都不回时，日志里的 Cost 必须是按张收的那笔钱。
// 这就是「按张图片报表 Cost 永远是 0」的回归：把 Cost 写回 token 闸门里，这条会红。
func TestSyncPerImageRelayLogWritesCostWithoutTokens(t *testing.T) {
	l := imagesHandlerLatestLog(t, "img-log-perimage-model",
		&dbmodel.LLMPrice{Input: 5, Output: 40, PerCall: 0.25},
		`{"created":1,"data":[{"url":"https://img.example/a.png"},{"url":"https://img.example/b.png"}]}`)
	if math.Abs(l.Cost-0.5) > 1e-12 {
		t.Fatalf("log cost = %v, want 0.5 (0.25 × 2 images): a per-image request charges money without tokens", l.Cost)
	}
	if l.InputTokens != 0 || l.OutputTokens != 0 {
		t.Fatalf("log tokens = %d/%d, want 0/0 (upstream sent no usage)", l.InputTokens, l.OutputTokens)
	}
	if math.Abs(l.FinalOutputCost-0.5) > 1e-12 {
		t.Fatalf("log final output cost = %v, want 0.5", l.FinalOutputCost)
	}
}

// 按 token 计费：费用与 token 两列都照旧写。
func TestSyncTokenPricedRelayLogKeepsCostAndTokens(t *testing.T) {
	l := imagesHandlerLatestLog(t, "img-log-token-model",
		&dbmodel.LLMPrice{Input: 5, Output: 40},
		`{"created":1,"data":[{"url":"https://img.example/a.png"}],`+
			`"usage":{"input_tokens":1000,"output_tokens":4000}}`)
	want := 1000*5e-6 + 4000*40e-6
	if math.Abs(l.Cost-want) > 1e-12 {
		t.Fatalf("log cost = %v, want %v", l.Cost, want)
	}
	if l.InputTokens != 1000 || l.OutputTokens != 4000 {
		t.Fatalf("log tokens = %d/%d, want 1000/4000", l.InputTokens, l.OutputTokens)
	}
}

// 没定价的模型：token 照记，费用仍是 0（未定价行为不因这次修复变样）。
func TestSyncUnpricedImagesRelayLogKeepsZeroCost(t *testing.T) {
	l := imagesHandlerLatestLog(t, "img-log-unpriced-model", nil,
		`{"created":1,"data":[{"url":"https://img.example/a.png"}],`+
			`"usage":{"input_tokens":1000,"output_tokens":4000}}`)
	if l.Cost != 0 {
		t.Fatalf("log cost = %v, want 0 (this model has no price row)", l.Cost)
	}
	if l.InputTokens != 1000 || l.OutputTokens != 4000 {
		t.Fatalf("log tokens = %d/%d, want 1000/4000 (tokens are still recorded)", l.InputTokens, l.OutputTokens)
	}
}
