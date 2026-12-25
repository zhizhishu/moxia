package relay

import (
	"context"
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
	anthropicInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
	"github.com/zhizhishu/moxia/internal/utils/tokenizer"
)

func TestWave3R2ExplicitZeroPromptNotEstimatedAndBillsAbsoluteAmount(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-prompt-zero"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20, CacheRead: 2, CacheWrite: 15})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	reqText := "this prompt must not be estimated back into input tokens"
	respText := "hello world"
	req := &transformerModel.InternalLLMRequest{
		Model: modelName,
		Messages: []transformerModel.Message{{
			Role:    "user",
			Content: transformerModel.MessageContent{Content: &reqText},
		}},
	}
	resp := &transformerModel.InternalLLMResponse{
		Choices: []transformerModel.Choice{{
			Index: 0,
			Message: &transformerModel.Message{
				Role:    "assistant",
				Content: transformerModel.MessageContent{Content: &respText},
			},
		}},
		Usage: &transformerModel.Usage{
			PromptTokens:        0,
			PromptTokensPresent: true,
			CompletionTokens:    0,
		},
	}
	m := &RelayMetrics{
		UserID:          user.ID,
		APIKeyID:        key.ID,
		RequestIP:       "127.0.0.1",
		StartTime:       time.Now(),
		RequestModel:    modelName,
		InternalRequest: req,
	}
	m.SetInternalResponse(resp, modelName)

	expectedOutputTokens := int64(tokenizer.CountTokens(respText+"\n", modelName))
	if expectedOutputTokens <= 0 {
		t.Fatal("test fixture produced zero estimated output tokens")
	}
	if m.Stats.InputToken != 0 || m.Stats.InputCost != 0 {
		t.Fatalf("explicit prompt=0 was estimated back to input=%d cost=%v", m.Stats.InputToken, m.Stats.InputCost)
	}
	if m.Stats.OutputToken != expectedOutputTokens {
		t.Fatalf("estimated output tokens=%d want %d", m.Stats.OutputToken, expectedOutputTokens)
	}
	expectedOutputCost := float64(expectedOutputTokens) * 20e-6
	if math.Abs(m.Stats.OutputCost-expectedOutputCost) > 1e-12 {
		t.Fatalf("output cost=%v want %v", m.Stats.OutputCost, expectedOutputCost)
	}

	m.Save(ctx, true, nil, nil)
	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	charged := 100 - after.Balance
	if math.Abs(charged-expectedOutputCost) > 1e-9 {
		t.Fatalf("user charged=%v want absolute output-only amount %v (explicit zero prompt billed?)", charged, expectedOutputCost)
	}
}

func TestWave3R2ChatToAnthropicExplicitZeroCacheReadStaysZeroAndBills(t *testing.T) {
	const modelName = "wave3-r2-chat-anthropic-cache-zero"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20, CacheRead: 2, CacheWrite: 15})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	ctx := context.Background()
	out := &openaiOutbound.ChatOutbound{}
	in := &anthropicInbound.MessagesInbound{}
	events := []string{
		`{"id":"chatcmpl_r2_cache","object":"chat.completion.chunk","created":1,"model":"gpt-5.5","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":1,"total_tokens":101,"prompt_tokens_details":{"cached_tokens":7}}}`,
		`{"id":"chatcmpl_r2_cache","object":"chat.completion.chunk","created":1,"model":"gpt-5.5","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"id":"chatcmpl_r2_cache","object":"chat.completion.chunk","created":1,"model":"gpt-5.5","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"cached_tokens":0}}}`,
	}
	for _, event := range events {
		internal, err := out.TransformStream(ctx, []byte(event))
		if err != nil {
			t.Fatalf("chat outbound TransformStream: %v", err)
		}
		if internal == nil {
			continue
		}
		if _, err := in.TransformStream(ctx, internal); err != nil {
			t.Fatalf("anthropic inbound TransformStream: %v", err)
		}
	}
	internalResp, err := in.GetInternalResponse(ctx)
	if err != nil || internalResp == nil || internalResp.Usage == nil {
		t.Fatalf("aggregate response: %v %#v", err, internalResp)
	}
	u := internalResp.Usage
	if u.PromptTokensDetails == nil || u.PromptTokensDetails.CachedTokens != 0 || !u.CacheReadInputTokensPresent {
		t.Fatalf("explicit cache_read=0 fell back to stale cached tokens: %+v", u.PromptTokensDetails)
	}
	if u.CompletionTokens != 5 || u.PromptTokens != 100 {
		t.Fatalf("other usage drifted: %+v", u)
	}

	m := &RelayMetrics{RequestModel: modelName}
	m.SetInternalResponse(internalResp, modelName)
	if m.Stats.CacheHitToken != 0 || m.Stats.InputToken != 100 || m.Stats.OutputToken != 5 {
		t.Fatalf("stats drifted: input=%d output=%d cacheHit=%d", m.Stats.InputToken, m.Stats.OutputToken, m.Stats.CacheHitToken)
	}
	if math.Abs(m.Stats.InputCost-100*10e-6) > 1e-12 ||
		math.Abs(m.Stats.OutputCost-5*20e-6) > 1e-12 ||
		math.Abs(m.BillingSnapshot.FinalCacheReadCost) > 1e-12 {
		t.Fatalf("billing used stale cache read: %+v", m.BillingSnapshot)
	}
}

func TestWave3R2AnthropicStreamTTLZeroLogsConsistentBuckets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")
	const modelName = "wave3-r2-ttl-log"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_r2_log\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":1,\"cache_creation\":{\"ephemeral_5m_input_tokens\":2,\"ephemeral_1h_input_tokens\":3}}}}\n\n" +
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2,\"cache_creation\":{\"ephemeral_5m_input_tokens\":0,\"ephemeral_1h_input_tokens\":6}}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-r2-ttl-log", outbound.OutboundTypeAnthropic, upstream.URL, modelName, nil)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"`+modelName+`","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"ping"}]}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeAnthropic, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
		if err != nil {
			t.Fatalf("list relay logs: %v", err)
		}
		for i := range logs {
			if logs[i].RequestModelName != modelName {
				continue
			}
			if logs[i].CacheWriteTokens != 6 || logs[i].CacheWrite5mTokens != 0 || logs[i].CacheWrite1hTokens != 6 {
				t.Fatalf("TTL log buckets inconsistent: write=%d 5m=%d 1h=%d",
					logs[i].CacheWriteTokens, logs[i].CacheWrite5mTokens, logs[i].CacheWrite1hTokens)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no relay log for %s", modelName)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWave3R2LogExplicitZeroFlatCacheWriteClearsStaleTTL(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	const modelName = "wave3-r2-log-ttl-zero"
	m := &RelayMetrics{RequestModel: modelName, StartTime: time.Now()}
	m.SetInternalResponse(&transformerModel.InternalLLMResponse{
		Usage: &transformerModel.Usage{
			PromptTokens:                    11,
			CompletionTokens:                4,
			AnthropicUsage:                  true,
			CacheCreationInputTokens:        0,
			CacheCreationInputTokensPresent: true,
			CacheCreation5mInputTokens:      2,
			CacheCreation1hInputTokens:      3,
			PromptTokensDetails:             &transformerModel.PromptTokensDetails{CachedTokens: 7},
		},
	}, modelName)
	row := m.buildRelayLog(ctx, nil, 0, nil, 0, "")
	if row.CacheWriteTokens != 0 || row.CacheWrite5mTokens != 0 || row.CacheWrite1hTokens != 0 {
		t.Fatalf("explicit zero cache write logged stale TTL buckets: write=%d 5m=%d 1h=%d",
			row.CacheWriteTokens, row.CacheWrite5mTokens, row.CacheWrite1hTokens)
	}
}
