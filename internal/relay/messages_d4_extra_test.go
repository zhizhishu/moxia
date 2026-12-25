package relay

import (
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestMessagesStreamABCServerToolArgumentsDoNotCross(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupRelayChannelGateDB(t)
	upstream := newMessagesCaptureUpstream(t, func(w http.ResponseWriter) {
		events := []string{
			anthropicSSEMessageStart(),
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_A","name":"A","input":{}}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}` + "\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","id":"srvu_B","name":"web_search","input":{}}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"x\"}"}}` + "\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_C","name":"C","input":{}}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"c\":3}"}}` + "\n\n",
			`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":2}` + "\n\n",
			anthropicSSEMessageDelta(`{"stop_reason":"tool_use"}`),
			anthropicSSEMessageStop(),
		}
		writeAnthropicSSE(w, events...)
	})
	createMessagesD4Channel(t, upstream.baseURL(), "claude-opus-5-5", nil)
	body := `{"model":"claude-opus-5-5","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	rec := doMessagesD4Request(t, body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	events := parseAnthropicClientSSE(t, rec.Body.String())
	starts := events["content_block_start"]
	if len(starts) != 3 {
		t.Fatalf("content_block_start count=%d body=%s", len(starts), rec.Body.String())
	}
	wantTypes := []string{"tool_use", "server_tool_use", "tool_use"}
	wantIDs := []string{"toolu_A", "srvu_B", "toolu_C"}
	for i, start := range starts {
		block, _ := start["content_block"].(map[string]any)
		if block["type"] != wantTypes[i] || block["id"] != wantIDs[i] {
			t.Fatalf("start[%d]=%v, want type=%s id=%s", i, start, wantTypes[i], wantIDs[i])
		}
	}
	argsByIndex := map[int]string{}
	for _, deltaEvent := range events["content_block_delta"] {
		idx := int(deltaEvent["index"].(float64))
		delta, _ := deltaEvent["delta"].(map[string]any)
		if delta["type"] == "input_json_delta" {
			argsByIndex[idx] += delta["partial_json"].(string)
		}
	}
	if argsByIndex[0] != `{"a":1}` || argsByIndex[1] != `{"query":"x"}` || argsByIndex[2] != `{"c":3}` {
		t.Fatalf("tool arguments crossed: %#v", argsByIndex)
	}
	if strings.Contains(rec.Body.String(), `"type":"tool_use","id":"srvu_B"`) {
		t.Fatalf("server_tool_use became a client tool task: %s", rec.Body.String())
	}
}

func TestMessagesUsageWriteBilledOnceWithoutTTLDoubleCount(t *testing.T) {
	const modelName = "d4-usage-billing-test"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20, CacheRead: 2, CacheWrite: 15})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	usage := &transformerModel.Usage{
		PromptTokens:               11,
		CompletionTokens:           4,
		TotalTokens:                27,
		AnthropicUsage:             true,
		CacheCreationInputTokens:   5,
		CacheCreation5mInputTokens: 2,
		CacheCreation1hInputTokens: 3,
		PromptTokensDetails:        &transformerModel.PromptTokensDetails{CachedTokens: 7},
	}
	hit, write, input := usageCacheStats(usage)
	if hit != 7 || write != 5 || input != 23 {
		t.Fatalf("cache stats hit=%d write=%d input=%d, want 7/5/23", hit, write, input)
	}
	snapshot := (&RelayMetrics{RequestModel: modelName}).buildBillingSnapshot(modelName, usage)
	if math.Abs(snapshot.FinalCacheWriteCost-5*15e-6) > 1e-12 {
		t.Fatalf("cache write cost=%v, want 5*15e-6 (TTL split must not double count)", snapshot.FinalCacheWriteCost)
	}
	if math.Abs(snapshot.FinalInputCost-11*10e-6) > 1e-12 ||
		math.Abs(snapshot.FinalOutputCost-4*20e-6) > 1e-12 ||
		math.Abs(snapshot.FinalCacheReadCost-7*2e-6) > 1e-12 {
		t.Fatalf("other billing components changed: %+v", snapshot)
	}

	// Split-only usage (no flat total) derives the write count from 5m + 1h once.
	splitOnly := &transformerModel.Usage{
		PromptTokens:               11,
		CompletionTokens:           4,
		AnthropicUsage:             true,
		CacheCreation5mInputTokens: 2,
		CacheCreation1hInputTokens: 3,
		PromptTokensDetails:        &transformerModel.PromptTokensDetails{CachedTokens: 7},
	}
	snapshot = (&RelayMetrics{RequestModel: modelName}).buildBillingSnapshot(modelName, splitOnly)
	if math.Abs(snapshot.FinalCacheWriteCost-5*15e-6) > 1e-12 {
		t.Fatalf("split-only cache write cost=%v, want 5*15e-6", snapshot.FinalCacheWriteCost)
	}
}
