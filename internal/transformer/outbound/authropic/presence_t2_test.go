package authropic

import (
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestMergeAnthropicStreamUsageMissingCachedKeyKeepsPreviousAndExplicitZeroClears(t *testing.T) {
	prev := &model.Usage{
		PromptTokens:                100,
		PromptTokensPresent:         true,
		CompletionTokens:            1,
		PromptTokensDetails:         &model.PromptTokensDetails{CachedTokens: 7, CachedTokensPresent: true},
		CacheReadInputTokensPresent: true,
		AnthropicUsage:              true,
	}

	missingKey := &model.Usage{
		PromptTokens:        100,
		PromptTokensPresent: true,
		CompletionTokens:    5,
		PromptTokensDetails: &model.PromptTokensDetails{AudioTokens: 3},
		AnthropicUsage:      false,
	}
	inherited := mergeAnthropicStreamUsage(prev, missingKey)
	if inherited.PromptTokensDetails == nil || inherited.PromptTokensDetails.CachedTokens != 7 || inherited.PromptTokensDetails.AudioTokens != 3 {
		t.Fatalf("audio-only details lost previous cached count: %+v", inherited.PromptTokensDetails)
	}
	if !inherited.CacheReadInputTokensPresent {
		t.Fatalf("inherited cached count lost presence: %+v", inherited)
	}

	explicitZero := &model.Usage{
		PromptTokens:                100,
		PromptTokensPresent:         true,
		CompletionTokens:            5,
		PromptTokensDetails:         &model.PromptTokensDetails{CachedTokens: 0, CachedTokensPresent: true},
		CacheReadInputTokensPresent: true,
	}
	cleared := mergeAnthropicStreamUsage(prev, explicitZero)
	if cleared.PromptTokensDetails == nil || cleared.PromptTokensDetails.CachedTokens != 0 || !cleared.CacheReadInputTokensPresent {
		t.Fatalf("explicit cached_tokens=0 did not clear previous count: %+v", cleared.PromptTokensDetails)
	}
}
