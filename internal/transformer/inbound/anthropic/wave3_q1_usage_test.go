package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestWave3Q1TTLDerivedCacheWriteNotLockedByDerivedTotal(t *testing.T) {
	prev := &Usage{}
	if err := json.Unmarshal([]byte(`{"input_tokens":10,"output_tokens":1,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}`), prev); err != nil {
		t.Fatal(err)
	}
	if prev.CacheCreationInputTokens != 5 || !prev.CacheCreationInputTokensPresent || !prev.CacheCreationInputTokensDerived {
		t.Fatalf("initial derived total=%d present=%v derived=%v", prev.CacheCreationInputTokens, prev.CacheCreationInputTokensPresent, prev.CacheCreationInputTokensDerived)
	}
	delta := &Usage{}
	if err := json.Unmarshal([]byte(`{"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":4,"ephemeral_1h_input_tokens":6}}`), delta); err != nil {
		t.Fatal(err)
	}
	merged := MergeMessagesUsage(prev, delta)
	if merged.CacheCreationInputTokens != 10 || merged.CacheCreation5mInputTokens != 4 || merged.CacheCreation1hInputTokens != 6 {
		t.Fatalf("later TTL update did not recompute derived total: %+v", merged)
	}
	if !merged.CacheCreationInputTokensPresent || !merged.CacheCreationInputTokensDerived {
		t.Fatalf("recomputed total presence/derived lost: %+v", merged)
	}
	if merged.OutputTokens != 2 || merged.InputTokens != 10 {
		t.Fatalf("other fields drifted: %+v", merged)
	}

	explicitZero := &Usage{}
	if err := json.Unmarshal([]byte(`{"cache_creation_input_tokens":0}`), explicitZero); err != nil {
		t.Fatal(err)
	}
	locked := MergeMessagesUsage(merged, explicitZero)
	if locked.CacheCreationInputTokens != 0 || !locked.CacheCreationInputTokensPresent || locked.CacheCreationInputTokensDerived {
		t.Fatalf("explicit flat zero must lock total: %+v", locked)
	}
	splitOnly := &Usage{}
	if err := json.Unmarshal([]byte(`{"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}`), splitOnly); err != nil {
		t.Fatal(err)
	}
	stillLocked := MergeMessagesUsage(locked, splitOnly)
	if stillLocked.CacheCreationInputTokens != 0 || !stillLocked.CacheCreationInputTokensPresent {
		t.Fatalf("split-only frame overrode explicit flat zero: %+v", stillLocked)
	}
}

func TestWave3Q1MergeInboundStreamUsageRespectsExplicitZeros(t *testing.T) {
	prev := &model.Usage{
		PromptTokens: 11, PromptTokensPresent: true,
		CompletionTokens: 1, CompletionTokensReported: true,
		PromptTokensDetails:         &model.PromptTokensDetails{CachedTokens: 7},
		CacheReadInputTokensPresent: true,
		CacheCreationInputTokens:    5, CacheCreationInputTokensPresent: true,
		AnthropicUsage: true,
	}
	next := &model.Usage{
		PromptTokens: 0, PromptTokensPresent: true,
		CompletionTokens: 4, CompletionTokensReported: true,
		PromptTokensDetails:         &model.PromptTokensDetails{CachedTokens: 0},
		CacheReadInputTokensPresent: true,
		CacheCreationInputTokens:    5, CacheCreationInputTokensPresent: true,
		AnthropicUsage: true,
	}
	merged := mergeInboundStreamUsage(prev, next)
	if merged.PromptTokens != 0 || !merged.PromptTokensPresent {
		t.Fatalf("explicit zero input overwritten: %+v", merged)
	}
	if merged.PromptTokensDetails == nil || merged.PromptTokensDetails.CachedTokens != 0 || !merged.CacheReadInputTokensPresent {
		t.Fatalf("explicit zero cache read overwritten: %+v", merged)
	}
	if merged.CompletionTokens != 4 || merged.CacheCreationInputTokens != 5 {
		t.Fatalf("other usage fields drifted: %+v", merged)
	}
	if merged.TotalTokens != 9 {
		t.Fatalf("total=%d want 9", merged.TotalTokens)
	}

	absentZero := &model.Usage{CompletionTokens: 4, CompletionTokensReported: true, CacheCreationInputTokens: 5, CacheCreationInputTokensPresent: true}
	inherited := mergeInboundStreamUsage(prev, absentZero)
	if inherited.PromptTokens != 11 || inherited.PromptTokensDetails == nil || inherited.PromptTokensDetails.CachedTokens != 7 {
		t.Fatalf("absent fields did not inherit: %+v", inherited)
	}
}
