package relay

import (
	"math"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	tmodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestBillingVanityFallback(t *testing.T) {
	const alias, wire, override = "vanity-alias-fixture", "vanity-wire-fixture", "vanity-override-fixture"
	for _, name := range []string{alias, wire, override} {
		t.Cleanup(func() {
			price.SetLLMPrice(name, model.LLMPrice{})
			unpricedRawProtocolWarned.Delete(name)
			unpricedRawProtocolWarnCount.Delete(name)
		})
	}
	plan := &model.AccessPlan{BillingProfile: &model.AccessBillingProfile{
		DefaultMultiplier: 2,
		ModelRules: []model.AccessBillingModelRule{
			{ModelName: alias, Multiplier: 3, Enabled: true},
			{ModelName: wire, Multiplier: 5, Enabled: true},
		},
	}}
	rule := &model.AccessRouteRule{BillingModelOverride: override}
	chat := &RelayMetrics{RequestModel: alias, AccessPlan: plan, AccessRouteRule: rule}
	raw := &rawProtocolRelayMetrics{RequestModel: alias, AccessPlan: plan, AccessRouteRule: rule, Protocol: "fixture"}
	img := &imagesRelayMetrics{RequestModel: alias, AccessPlan: plan, AccessRouteRule: rule}
	check := func(source model.AccessBillingModelSource, name string, rate, factor float64) {
		t.Helper()
		rule.BillingModelSource = source
		u := imagesUsage{InputTokens: 101}
		raw.SetUsage(wire, u)
		img.SetUsageFromImages(wire, u)
		if raw.ActualModel != wire || img.ActualModel != wire || img.Stats.InputToken != 101 || raw.Stats.InputToken != 101 {
			t.Fatal("billing changed usage or actual model")
		}
		for path, s := range map[string]model.AccessPlanBillingSnapshot{
			"chat": chat.buildBillingSnapshot(wire, &tmodel.Usage{PromptTokens: 101}),
			"raw":  raw.BillingSnapshot, "images": img.BillingSnapshot,
		} {
			if s.BillingModelName != name || s.BillingModelSource != source || s.BaseInputPrice != rate ||
				s.FinalMultiplier != factor || math.Abs(s.FinalInputCost-101*rate*factor*1e-6) > 1e-12 {
				t.Fatalf("%s %s: %+v", path, source, s)
			}
		}
	}
	price.SetLLMPrice(alias, model.LLMPrice{Input: 2})
	price.SetLLMPrice(wire, model.LLMPrice{Input: 3})
	price.SetLLMPrice(override, model.LLMPrice{Input: 4})
	check(model.AccessBillingModelSourceRequest, alias, 2, 6)
	check(model.AccessBillingModelSourceOverride, override, 4, 2)
	check(model.AccessBillingModelSourceUpstream, wire, 3, 10)
	price.SetLLMPrice(override, model.LLMPrice{})
	check(model.AccessBillingModelSourceOverride, override, 0, 2)
	price.SetLLMPrice(wire, model.LLMPrice{})
	check(model.AccessBillingModelSourceUpstream, alias, 2, 10)
	price.SetLLMPrice(wire, model.LLMPrice{PerCall: .25})
	check(model.AccessBillingModelSourceUpstream, wire, 0, 10)
	if img.BillDeliveredOnFailure(wire, nil) {
		t.Fatal("undelivered image billed")
	}
	img.SetDeliveredImages(2)
	if !img.BillDeliveredOnFailure(wire, nil) || img.Stats.OutputCost != 5 {
		t.Fatalf("per-image partial delivery: %+v", img.Stats)
	}
	price.SetLLMPrice(alias, model.LLMPrice{})
	price.SetLLMPrice(wire, model.LLMPrice{})
	chat.buildBillingSnapshot(wire, nil)
	raw.buildBillingSnapshot(wire, &imagesUsage{})
	img.buildBillingSnapshot(wire, nil)
	if rawProtocolUnpricedWarningCount(wire) != 0 {
		t.Fatal("empty usage or a valid fallback caused an unpriced warning")
	}
	check(model.AccessBillingModelSourceUpstream, wire, 0, 10)
	if rawProtocolUnpricedWarningCount(wire) != 1 {
		t.Fatal("expected a shared warning for the missing upstream price")
	}
	chat.buildBillingSnapshot(alias, &tmodel.Usage{
		SeparateReasoningTokens: true, CompletionTokensDetails: &tmodel.CompletionTokensDetails{ReasoningTokens: 5},
	})
	if rawProtocolUnpricedWarningCount(alias) != 1 {
		t.Fatal("separate reasoning usage did not warn")
	}
}

func TestBypassPromptThreshold(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	const alias, wire = "tier-alias-fixture", "tier-wire-fixture"
	base := model.LLMPrice{Input: 2, Output: 8, CacheRead: 1, CacheWrite: 3}
	tier := model.LLMPrice{Input: 4, Output: 12, CacheRead: 2, CacheWrite: 6}
	base.ContextRates = model.EncodeContextRates([]model.ContextRate{{Over: 272000, FullRequest: true, LLMPrice: tier}})
	unverified := base
	unverified.ContextRates = model.EncodeContextRates([]model.ContextRate{{Over: 272000, LLMPrice: tier}})
	if err := op.LLMApplyLibraryPrices(ctx, []op.LLMLibraryChange{
		{Name: alias, Next: base}, {Name: alias + "-unverified", Next: unverified},
	}); err != nil {
		t.Fatal(err)
	}
	rule := &model.AccessRouteRule{BillingModelSource: model.AccessBillingModelSourceUpstream}
	raw := &rawProtocolRelayMetrics{RequestModel: alias, AccessRouteRule: rule}
	img := &imagesRelayMetrics{RequestModel: alias, AccessRouteRule: rule}
	for _, tc := range []struct {
		usage    imagesUsage
		uncached int
		rate     model.LLMPrice
	}{
		{imagesUsage{InputTokens: 272000, OutputTokens: 9}, 272000, base},
		{imagesUsage{InputTokens: 272001, OutputTokens: 9}, 272001, tier},
		{imagesUsage{InputTokens: 271301, CacheReadInputTokens: 600, CacheCreationInputTokens: 100, OutputTokens: 9}, 271301, tier},
		{imagesUsage{InputTokens: 272000, InputTokensDetails: &imagesInputTokensDetails{CachedTokens: 600}}, 271400, base},
		{imagesUsage{InputTokens: 271000, InputTokensDetails: &imagesInputTokensDetails{CachedTokens: 272001}}, 0, tier},
		{imagesUsage{OutputTokens: 300000}, 0, base},
	} {
		u, p := tc.usage, tc.rate
		raw.SetUsage(wire, u)
		img.SetUsageFromImages(wire, u)
		near := func(x, y float64) bool { return math.Abs(x-y) < 1e-10 }
		in := float64(tc.uncached) * p.Input * 1e-6
		out := float64(u.OutputTokenCount()) * p.Output * 1e-6
		read := float64(u.CacheReadTokenCount()) * p.CacheRead * 1e-6
		write := float64(u.CacheWriteTokenCount()) * p.CacheWrite * 1e-6
		for _, s := range []model.AccessPlanBillingSnapshot{raw.BillingSnapshot, img.BillingSnapshot} {
			if s.BillingModelName != alias || s.BaseInputPrice != p.Input || s.BaseOutputPrice != p.Output ||
				s.BaseCacheReadPrice != p.CacheRead || s.BaseCacheWritePrice != p.CacheWrite ||
				!near(s.FinalInputCost, in) || !near(s.FinalOutputCost, out) ||
				!near(s.FinalCacheReadCost, read) || !near(s.FinalCacheWriteCost, write) {
				t.Fatalf("wrong charge for %+v: %+v", u, s)
			}
		}
		for _, stats := range []model.StatsMetrics{raw.Stats, img.Stats} {
			if !near(stats.InputCost, in+read+write) || !near(stats.OutputCost, out) || stats.CacheInputToken != int64(u.CacheInputTokenCount()) {
				t.Fatalf("wrong usage for %+v: %+v", u, stats)
			}
		}
	}
	chat := &RelayMetrics{RequestModel: alias, AccessRouteRule: rule, usageEstimated: true}
	if chat.buildBillingSnapshot(wire, &tmodel.Usage{PromptTokens: 272001}).BaseInputPrice != 2 ||
		img.buildBillingSnapshot(wire, nil).BaseInputPrice != 2 || raw.buildBillingSnapshot(wire, nil).BaseInputPrice != 2 {
		t.Fatal("missing/estimated usage activated a schedule")
	}
	img.RequestModel, raw.RequestModel = alias+"-unverified", alias+"-unverified"
	u := &imagesUsage{InputTokens: 272001}
	if img.buildBillingSnapshot(wire, u).BaseInputPrice != 2 || raw.buildBillingSnapshot(wire, u).BaseInputPrice != 2 {
		t.Fatal("unverified schedule activated")
	}
}
