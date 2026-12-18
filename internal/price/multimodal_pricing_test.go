package price

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

func TestCatalogSplitRates(t *testing.T) {
	for _, id := range []string{"gpt-image-2", "gpt-image-2-2026-04-21", "gpt-image-2.5-flare-2026-09-08", "gpt-image-2.6-sunburst"} {
		p, ok := CatalogPrice(id)
		if !ok || p.Input != 5 || p.ImageInputPrice != 8 || p.CacheRead != 1.25 || p.ImageCacheReadPrice != 2 || p.ImageOutputPrice != 30 {
			t.Errorf("%s: %+v", id, p)
		}
	}
	if p, ok := CatalogPrice("gemini-nano-banana-3"); !ok || p.Input != 1.5 || p.TextOutputPrice != 7.5 || p.ImageOutputPrice != 30 {
		t.Errorf("banana 3: %+v", p)
	}
	if a, _ := CatalogPrice("anthropic/claude-opus-5.5"); a.Input != 4 || a.Output != 20 {
		t.Errorf("separator fallback: %+v", a)
	}
	if p, ok := CatalogPrice("gpt-image-1.5"); !ok || p.ImageInputPrice != 8 || p.ImageOutputPrice != 32 {
		t.Errorf("gpt-image-1.5: %+v", p)
	}
}

func TestOptionalSplitRateAndMatchedBase(t *testing.T) {
	a := model.LLMPrice{ImageOutputPrice: 30}
	if a.TokenPriceIsZero() || a.IsZero() || a.SameTokenPrice(model.LLMPrice{}) {
		t.Fatalf("split-only row lost: %+v", a)
	}
	p := model.LLMPrice{Input: 5, Output: 30}
	split := p
	split.ImageInputPrice = 8
	if got := withMatchingSplitRates(p, split); got != split {
		t.Fatal(got)
	}
	p.Input = 1
	if got := withMatchingSplitRates(p, split); got != p {
		t.Fatal("different upstream quote inherited split rates", got)
	}
}
