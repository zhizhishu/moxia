package gemini

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestU1GeminiUsageExplicitPromptAndCachedPresence(t *testing.T) {
	cases := []struct {
		name              string
		wire              string
		wantPrompt        int64
		wantPromptPresent bool
		wantCached        int64
		wantCachedPresent bool
		wantCacheReadPres bool
	}{
		{
			name:              "missing prompt token count",
			wire:              `{"candidatesTokenCount":1}`,
			wantPromptPresent: false,
		},
		{
			name:              "explicit zero prompt token count",
			wire:              `{"promptTokenCount":0,"candidatesTokenCount":1}`,
			wantPromptPresent: true,
		},
		{
			name:              "null prompt token count is missing",
			wire:              `{"promptTokenCount":null,"candidatesTokenCount":1}`,
			wantPromptPresent: false,
		},
		{
			name:              "positive prompt token count",
			wire:              `{"promptTokenCount":10,"candidatesTokenCount":1}`,
			wantPrompt:        10,
			wantPromptPresent: true,
		},
		{
			name:              "missing cached content token count",
			wire:              `{"promptTokenCount":10}`,
			wantPrompt:        10,
			wantPromptPresent: true,
		},
		{
			name:              "explicit zero cached content token count",
			wire:              `{"promptTokenCount":10,"cachedContentTokenCount":0}`,
			wantPrompt:        10,
			wantPromptPresent: true,
			wantCachedPresent: true,
			wantCacheReadPres: true,
		},
		{
			name:              "null cached content token count is missing",
			wire:              `{"promptTokenCount":10,"cachedContentTokenCount":null}`,
			wantPrompt:        10,
			wantPromptPresent: true,
		},
		{
			name:              "positive cached content token count",
			wire:              `{"promptTokenCount":10,"cachedContentTokenCount":7}`,
			wantPrompt:        10,
			wantPromptPresent: true,
			wantCached:        7,
			wantCachedPresent: true,
			wantCacheReadPres: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var meta model.GeminiUsageMetadata
			if err := json.Unmarshal([]byte(tc.wire), &meta); err != nil {
				t.Fatalf("unmarshal usage metadata: %v", err)
			}
			got := convertGeminiToLLMResponse(&model.GeminiGenerateContentResponse{UsageMetadata: &meta}, false).Usage
			if got == nil {
				t.Fatal("converted usage is nil")
			}
			if got.PromptTokens != tc.wantPrompt || got.PromptTokensPresent != tc.wantPromptPresent {
				t.Fatalf("prompt tokens=%d present=%v want %d/%v (%+v)",
					got.PromptTokens, got.PromptTokensPresent, tc.wantPrompt, tc.wantPromptPresent, got)
			}
			cachedPresent := got.PromptTokensDetails != nil && got.PromptTokensDetails.CachedTokensPresent
			var cached int64
			if got.PromptTokensDetails != nil {
				cached = got.PromptTokensDetails.CachedTokens
			}
			if cachedPresent != tc.wantCachedPresent || cached != tc.wantCached {
				t.Fatalf("cached tokens=%d present=%v want %d/%v (details=%+v)",
					cached, cachedPresent, tc.wantCached, tc.wantCachedPresent, got.PromptTokensDetails)
			}
			if got.CacheReadInputTokensPresent != tc.wantCacheReadPres {
				t.Fatalf("CacheReadInputTokensPresent=%v want %v (%+v)",
					got.CacheReadInputTokensPresent, tc.wantCacheReadPres, got)
			}
		})
	}
}

func TestU1GeminiDirectPositiveCachedStillMarksPresence(t *testing.T) {
	meta := &model.GeminiUsageMetadata{PromptTokenCount: 10, CachedContentTokenCount: 3}
	got := convertGeminiToLLMResponse(&model.GeminiGenerateContentResponse{UsageMetadata: meta}, true).Usage
	if got == nil || !got.PromptTokensPresent {
		t.Fatalf("positive prompt count lost presence: %+v", got)
	}
	if got.PromptTokensDetails == nil || got.PromptTokensDetails.CachedTokens != 3 ||
		!got.PromptTokensDetails.CachedTokensPresent || !got.CacheReadInputTokensPresent {
		t.Fatalf("positive cached count lost presence: %+v details=%+v", got, got.PromptTokensDetails)
	}
}
