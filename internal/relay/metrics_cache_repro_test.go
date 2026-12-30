package relay

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	anthropicInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

// The final Chat usage repeats the prompt but omits its cache breakdown.
// Exercise both adapters and the actual log projection without writing a row.
func sparseChatToMessagesCacheLog(t *testing.T) dbmodel.RelayLog {
	t.Helper()
	ctx := context.Background()
	out := &openaiOutbound.ChatOutbound{}
	in := &anthropicInbound.MessagesInbound{}
	for _, event := range []string{
		`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":7}}}`,
		`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`{"id":"c1","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105}}`,
	} {
		chunk, err := out.TransformStream(ctx, []byte(event))
		if err != nil || chunk == nil {
			t.Fatalf("parse stream: %v, chunk=%+v", err, chunk)
		}
		if _, err := in.TransformStream(ctx, chunk); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := in.GetInternalResponse(ctx)
	if err != nil || resp == nil || resp.Usage == nil {
		t.Fatalf("aggregate: %v, response=%+v", err, resp)
	}
	const name = "sparse-chat-messages-cache-test"
	price.SetLLMPrice(name, dbmodel.LLMPrice{Input: 10, Output: 20, CacheRead: 2})
	t.Cleanup(func() { price.SetLLMPrice(name, dbmodel.LLMPrice{}) })
	m := &RelayMetrics{RequestModel: name}
	m.SetInternalResponse(resp, name)
	return m.buildRelayLog(ctx, nil, 0, nil, 0, "")
}

func TestChatToMessagesSparseCacheLogTotal(t *testing.T) {
	row := sparseChatToMessagesCacheLog(t)
	var logged struct {
		Usage struct {
			Total int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(row.ResponseContent), &logged); err != nil {
		t.Fatal(err)
	}
	if logged.Usage.Total != 105 {
		t.Fatalf("logged total_tokens=%d, want 100 (including 7 cached) + 5", logged.Usage.Total)
	}
}

func TestChatToMessagesSparseCacheRateAndCost(t *testing.T) {
	row := sparseChatToMessagesCacheLog(t)
	if row.UsageSource != dbmodel.RelayLogUsageSourceUpstream || row.InputTokens != 100 || row.OutputTokens != 5 ||
		row.CacheHitTokens != 7 || row.CacheWriteTokens != 0 || row.CacheInputTokens != 100 || row.CacheHitRate != 0.07 {
		t.Fatalf("unexpected usage: source=%s in=%d out=%d hit=%d write=%d base=%d rate=%g", row.UsageSource,
			row.InputTokens, row.OutputTokens, row.CacheHitTokens, row.CacheWriteTokens, row.CacheInputTokens, row.CacheHitRate)
	}
	const wantCost = (93*10 + 7*2 + 5*20) * 1e-6
	if math.Abs(row.Cost-wantCost) > 1e-12 || math.Abs(row.FinalCacheReadCost-14e-6) > 1e-12 {
		t.Fatalf("cost=%g cache read=%g, want %g and 14e-6", row.Cost, row.FinalCacheReadCost, wantCost)
	}
}
