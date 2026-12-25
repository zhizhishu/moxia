package relay

import (
	"math"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/price"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestWave3P2ExplicitZeroCacheWriteBillingStaysZero(t *testing.T) {
	const modelName = "wave3-p2-cache-zero"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20, CacheRead: 2, CacheWrite: 15})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	usage := &transformerModel.Usage{
		PromptTokens:                    11,
		CompletionTokens:                4,
		AnthropicUsage:                  true,
		CacheCreationInputTokens:        0,
		CacheCreationInputTokensPresent: true,
		// Stale TTL breakdown from an earlier frame must not be billed.
		CacheCreation5mInputTokens: 2,
		CacheCreation1hInputTokens: 3,
		PromptTokensDetails:        &transformerModel.PromptTokensDetails{CachedTokens: 7},
	}
	hit, write, _ := usageCacheStats(usage)
	if hit != 7 || write != 0 {
		t.Fatalf("cache stats hit=%d write=%d, want 7/0", hit, write)
	}
	snapshot := (&RelayMetrics{RequestModel: modelName}).buildBillingSnapshot(modelName, usage)
	if math.Abs(snapshot.FinalCacheWriteCost) > 1e-12 {
		t.Fatalf("explicit zero cache write charged %v", snapshot.FinalCacheWriteCost)
	}
	if math.Abs(snapshot.FinalCacheReadCost-7*2e-6) > 1e-12 ||
		math.Abs(snapshot.FinalInputCost-11*10e-6) > 1e-12 ||
		math.Abs(snapshot.FinalOutputCost-4*20e-6) > 1e-12 {
		t.Fatalf("other billing components changed: %+v", snapshot)
	}
}
