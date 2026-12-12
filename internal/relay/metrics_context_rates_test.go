package relay

import (
	"math"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	tmodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestBillingApprovedContextRateCountsCacheOnce(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	const name = "test-approved-context"
	base := model.LLMPrice{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5}
	base.ContextRates = model.EncodeContextRates([]model.ContextRate{{Over: 272000, FullRequest: true,
		LLMPrice: model.LLMPrice{Input: 4, Output: 15, CacheRead: 0.2, CacheWrite: 5}}})
	price.SetLLMPrice(name, base)
	t.Cleanup(func() { price.SetLLMPrice(name, model.LLMPrice{}) })
	m := &RelayMetrics{RequestModel: name}
	usage := &tmodel.Usage{PromptTokens: 272001, CompletionTokens: 2, CacheCreationInputTokens: 100, PromptTokensDetails: &tmodel.PromptTokensDetails{CachedTokens: 600}}
	if got := m.buildBillingSnapshot(name, usage); got.BaseInputPrice != 2 {
		t.Fatal("unapproved catalog triggered tier")
	}
	if err := op.LLMCreate(model.LLMInfo{Name: name, LLMPrice: base, Source: model.LLMSourceManual}, ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.buildBillingSnapshot(name, usage); got.BaseInputPrice != 2 {
		t.Fatal("manual price triggered tier")
	}
	err := op.LLMApplyLibraryPrices(ctx, []op.LLMLibraryChange{{Name: name, ExpectedExists: true, ExpectedSource: model.LLMSourceManual, ExpectedPrice: base, Next: base}})
	if err != nil {
		t.Fatal(err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	m.usageEstimated = true
	if got := m.buildBillingSnapshot(name, usage); got.BaseInputPrice != 2 {
		t.Fatal("a local estimate must not trigger a higher price")
	}
	m.usageEstimated = false
	usage.PromptTokens = 272000
	if got := m.buildBillingSnapshot(name, usage); got.BaseInputPrice != 2 {
		t.Fatal("inclusive cache counted twice")
	}
	usage.PromptTokens, usage.SeparateCacheInputTokens = 271301, true
	got := m.buildBillingSnapshot(name, usage)
	if got.BaseInputPrice != 4 || math.Abs(got.FinalInputCost-271301*4e-6) > 1e-9 || math.Abs(got.FinalCacheReadCost-600*0.2e-6) > 1e-9 || math.Abs(got.FinalCacheWriteCost-100*5e-6) > 1e-9 || math.Abs(got.FinalOutputCost-30e-6) > 1e-9 {
		t.Fatal(got)
	}
}
