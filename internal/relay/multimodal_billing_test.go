package relay

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestImagesSplitCachedInputAndAggregateOutput(t *testing.T) {
	const wire = `{"input_tokens":100,"output_tokens":210,"input_tokens_details":{"text_tokens":40,"image_tokens":60,"cached_tokens":30,"cached_tokens_details":{"image_tokens":20}},"output_tokens_details":{"image_tokens":180,"text_tokens":30}}`
	var u ImagesUsage
	if err := json.Unmarshal([]byte(wire), &u); err != nil {
		t.Fatal(err)
	}
	p := model.LLMPrice{Input: 5, ImageInputPrice: 8, CacheRead: 1.25, ImageCacheReadPrice: 2, Output: 30, ImageOutputPrice: 30, TextOutputPrice: 7.5}
	s := model.AccessPlanBillingSnapshot{BaseInputPrice: p.Input, BaseCacheReadPrice: p.CacheRead, BaseOutputPrice: p.Output, FinalMultiplier: 2}
	applyImagesUsageCost(&s, &u)
	applyImageRates(&s, p, u.modalities(), int64(imagesBillableInput(&u)), int64(u.CacheReadTokenCount()), int64(u.OutputTokenCount()), false)
	check := func(cost, expected float64) {
		if math.Abs(cost-expected*2e-6) > 1e-12 {
			t.Errorf("got %g, want %g", cost, expected*2e-6)
		}
	}
	check(s.FinalInputCost, 30*5+40*8)
	check(s.FinalCacheReadCost, 10*1.25+20*2)
	check(s.FinalOutputCost, 30*7.5+180*30)
}

func TestGeminiThinkingIsPartOfCombinedTotalExactlyOnce(t *testing.T) {
	u := ImagesUsage{InputTextTokens: 8, OutputImageTokens: 1120, OutputTextTokens: 9, ThinkingTokens: 11}
	if u.InputTokenCount() != 8 || u.OutputTokenCount() != 1140 {
		t.Fatal("missing aggregate fallback")
	}
	u.OutputTokens = 1140
	if u.OutputTokenCount() != 1140 {
		t.Fatal("double-counted thinking")
	}
	internal := &transformerModel.Usage{
		CompletionTokens: 1129, CompletionTokensDetails: &transformerModel.CompletionTokensDetails{ReasoningTokens: 11},
		SeparateReasoningTokens:        true,
		CompletionModalityTokenDetails: []transformerModel.ModalityTokenCount{{Modality: "IMAGE", TokenCount: 1120}, {Modality: "TEXT", TokenCount: 9}},
	}
	if d := chatImageModalities(internal); d.outputText != 20 || d.outputImage != 1120 {
		t.Fatal(d)
	}
	p := model.LLMPrice{Input: 1.5, Output: 7.5, ImageOutputPrice: 30, TextOutputPrice: 7.5}
	s := model.AccessPlanBillingSnapshot{FinalMultiplier: 1}
	applyImageRates(&s, p, u.modalities(), 8, 0, 1140, false)
	if math.Abs(s.FinalOutputCost-(1120*30+20*7.5)*1e-6) > 1e-12 {
		t.Fatal(s.FinalOutputCost)
	}
}

func TestIncompleteImageCacheSplitPreservesBaseRate(t *testing.T) {
	s := model.AccessPlanBillingSnapshot{FinalInputCost: 0.25, FinalOutputCost: 0.5, FinalCacheReadCost: 0.75, FinalMultiplier: 1}
	old := s
	p := model.LLMPrice{Input: 5, ImageInputPrice: 8, ImageOutputPrice: 30, ImageCacheReadPrice: 2}
	applyImageRates(&s, p, imageModalities{inputImage: 20}, 30, 10, 40, false)
	if s.FinalInputCost != old.FinalInputCost || s.FinalCacheReadCost != old.FinalCacheReadCost || s.FinalOutputCost != old.FinalOutputCost {
		t.Fatalf("fabricated modality breakdown: %+v", s)
	}
}
