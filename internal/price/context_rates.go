package price

import (
	"sort"

	"github.com/zhizhishu/moxia/internal/model"
)

type libraryCost struct {
	model.LLMPrice
	Tiers  []tierQuote `json:"tiers"`
	Legacy *tierQuote  `json:"context_over_200k"`
}

// A missing cache rate inherits the base. A quoted zero really is zero.
type tierQuote struct {
	Tier struct {
		Type string `json:"type"`
		Size int64  `json:"size"`
	} `json:"tier"`
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

func (q tierQuote) price(base model.LLMPrice) model.LLMPrice {
	if q.Input != nil {
		base.Input = *q.Input
	}
	if q.Output != nil {
		base.Output = *q.Output
	}
	if q.CacheRead != nil {
		base.CacheRead = *q.CacheRead
	}
	if q.CacheWrite != nil {
		base.CacheWrite = *q.CacheWrite
	}
	base.PerCall = 0
	return base
}

// Only exact models whose published pricing specifies both > and whole-request.
// https://developers.openai.com/api/docs/models/{id}
// https://ai.google.dev/gemini-api/docs/pricing#gemini-3.1-pro-preview
func verifiedThreshold(provider, id string) int64 {
	switch provider + "/" + id {
	case "openai/gpt-6-astra", "openai/gpt-6-sol", "openai/gpt-6-luna",
		"openai/gpt-6.1-sol", "openai/gpt-6.1-terra", "openai/gpt-6.2-sol",
		"openai/gpt-6.2-astra", "openai/gpt-6.3-astra":
		return 272000
	case "google/gemini-3.1-pro-preview", "google/gemini-3.1-pro-preview-customtools":
		return 200000
	}
	return 0
}

func (c libraryCost) contextRates(provider, id string) string {
	var rates []model.ContextRate
	for _, q := range c.Tiers {
		if q.Tier.Type != "context" || q.Tier.Size <= 0 {
			continue
		}
		rates = append(rates, model.ContextRate{Over: q.Tier.Size, LLMPrice: q.price(c.LLMPrice)})
	}
	// Some providers mirror the explicit 272K tier under the old 200K key.
	// Never invent a second band from an identical mirror; a conflict is review-only.
	if c.Legacy != nil {
		legacy := c.Legacy.price(c.LLMPrice)
		if len(rates) != 1 || !rates[0].SameTokenPrice(legacy) {
			rates = append(rates, model.ContextRate{Over: 200000, LLMPrice: legacy})
		}
	}
	sort.SliceStable(rates, func(i, j int) bool { return rates[i].Over < rates[j].Over })
	if len(rates) == 1 && rates[0].Over == verifiedThreshold(provider, id) {
		p := &rates[0]
		p.FullRequest = p.Input > 0 && p.Output > 0 && p.CacheRead >= 0 && p.CacheWrite >= 0 &&
			p.Input == 2*c.Input && p.Output == 1.5*c.Output && p.CacheRead == 2*c.CacheRead && p.CacheWrite == 2*c.CacheWrite
	}
	return model.EncodeContextRates(rates)
}
