package price

import (
	"encoding/json"
	"testing"
)

func TestLimitsIndependentOfPriceAndAmbiguousIDs(t *testing.T) {
	var cat modelsDevCatalog
	if err := json.Unmarshal([]byte(`{"openai":{"models":{"gpt-x":{"limit":{"context":800000,"output":128000}}}},"proxy":{"models":{"gpt-x":{"limit":{"context":100000}}}}}`), &cat); err != nil {
		t.Fatal(err)
	}
	limits := indexLimits(collectLimits(cat))
	if len(parseLibrary(cat)) != 0 || limits["gpt-x"].Context != 0 || limits["openai/gpt-x"].Context != 800000 {
		t.Fatal(limits)
	}
}

func TestContextRatesRequireConfirmedThreshold(t *testing.T) {
	var cat modelsDevCatalog
	err := json.Unmarshal([]byte(`{
		"openai":{"models":{"gpt-6.2-sol":{"cost":{"input":2,"output":10,"cache_read":0.1,
			"tiers":[{"tier":{"type":"context","size":272000},"input":4,"output":15,"cache_read":0.2}],
			"context_over_200k":{"input":4,"output":15,"cache_read":0.2}}}}},
		"google":{"models":{"gemini-3.1-pro-preview":{"cost":{"input":2,"output":12,"cache_read":0.2,
			"context_over_200k":{"input":4,"output":18,"cache_read":0.4}}}}},
		"meta":{"models":{"muse-x":{"cost":{"input":1,"context_over_200k":{"input":2,"cache_read":0}}}}}
	}`), &cat)
	if err != nil {
		t.Fatal(err)
	}
	lib := parseLibrary(cat)
	for id, edge := range map[string]int64{"gpt-6.2-sol": 272000, "gemini-3.1-pro-preview": 200000} {
		p := lib[id]
		if p.ForPrompt(edge-1).Input != 2 || p.ForPrompt(edge).Input != 2 || p.ForPrompt(edge+1).Input != 4 {
			t.Fatal(id, p)
		}
		edit := toSyncPrice(p)
		edit.ContextRates[0].Input++
		if edit.llm().SameTokenPrice(p) {
			t.Fatal("tier-only change lost")
		}
		p.PerCall = 5
		if p.ForPrompt(edge+1).Input != 2 {
			t.Fatal("changed per-call row")
		}
	}
	if p := lib["muse-x"]; p.ContextRates == "" || p.ForPrompt(300000).Input != 1 {
		t.Fatal(p)
	}
}

func TestConflictingContextRatesRemainUnbillable(t *testing.T) {
	var c libraryCost
	if err := json.Unmarshal([]byte(`{"input":2,"output":10,
		"tiers":[{"tier":{"type":"context","size":272000},"input":4,"output":15}],
		"context_over_200k":{"input":8,"output":20}}`), &c); err != nil {
		t.Fatal(err)
	}
	base := c.LLMPrice
	base.ContextRates = c.contextRates("openai", "gpt-6.2-sol")
	if len(base.Rates()) != 2 || base.ForPrompt(300000).Input != 2 {
		t.Fatal(base)
	}
}
