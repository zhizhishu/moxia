package openai

import (
	"encoding/json"
	"testing"
)

func TestU1ResponsesUsageExplicitPromptAndCachedPresence(t *testing.T) {
	cases := []struct {
		name               string
		wire               string
		wantPrompt         int64
		wantPromptPresent  bool
		wantCached         int64
		wantCachedPresent  bool
		wantCacheReadPres  bool
		wantCacheWritePres bool
	}{
		{
			name:              "missing prompt tokens",
			wire:              `{"output_tokens":1,"total_tokens":1}`,
			wantPromptPresent: false,
		},
		{
			name:              "explicit zero input_tokens",
			wire:              `{"input_tokens":0,"output_tokens":1,"total_tokens":1}`,
			wantPromptPresent: true,
		},
		{
			name:              "explicit zero prompt_tokens alias",
			wire:              `{"prompt_tokens":0,"completion_tokens":1,"total_tokens":1}`,
			wantPromptPresent: true,
		},
		{
			name:              "null input_tokens is missing",
			wire:              `{"input_tokens":null,"output_tokens":1}`,
			wantPromptPresent: false,
		},
		{
			name:               "audio-only details omit cached key",
			wire:               `{"input_tokens":10,"output_tokens":1,"input_tokens_details":{"audio_tokens":3}}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  false,
			wantCacheReadPres:  false,
			wantCacheWritePres: false,
		},
		{
			name:               "explicit zero input_tokens_details cached",
			wire:               `{"input_tokens":10,"output_tokens":1,"input_tokens_details":{"cached_tokens":0}}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  true,
			wantCacheReadPres:  true,
			wantCacheWritePres: false,
		},
		{
			name:               "explicit zero prompt_tokens_details cached alias",
			wire:               `{"input_tokens":10,"output_tokens":1,"prompt_tokens_details":{"cached_tokens":0}}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  true,
			wantCacheReadPres:  true,
			wantCacheWritePres: false,
		},
		{
			name:               "explicit zero cache_read_input_tokens",
			wire:               `{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":0}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  true,
			wantCacheReadPres:  true,
			wantCacheWritePres: false,
		},
		{
			name:               "explicit zero top-level cached_tokens",
			wire:               `{"input_tokens":10,"output_tokens":1,"cached_tokens":0}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  true,
			wantCacheReadPres:  true,
			wantCacheWritePres: false,
		},
		{
			name:               "explicit zero prompt_cache_hit_tokens",
			wire:               `{"input_tokens":10,"output_tokens":1,"prompt_cache_hit_tokens":0}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  true,
			wantCacheReadPres:  true,
			wantCacheWritePres: false,
		},
		{
			name:               "positive cached details",
			wire:               `{"input_tokens":10,"output_tokens":1,"input_tokens_details":{"cached_tokens":7}}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCached:         7,
			wantCachedPresent:  true,
			wantCacheReadPres:  true,
			wantCacheWritePres: false,
		},
		{
			name:               "null cached key is missing",
			wire:               `{"input_tokens":10,"output_tokens":1,"input_tokens_details":{"cached_tokens":null}}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  false,
			wantCacheReadPres:  false,
			wantCacheWritePres: false,
		},
		{
			name:               "explicit zero cache_creation_input_tokens",
			wire:               `{"input_tokens":10,"output_tokens":1,"cache_creation_input_tokens":0}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  false,
			wantCacheReadPres:  false,
			wantCacheWritePres: true,
		},
		{
			name:               "missing cache_creation_input_tokens",
			wire:               `{"input_tokens":10,"output_tokens":1}`,
			wantPrompt:         10,
			wantPromptPresent:  true,
			wantCachedPresent:  false,
			wantCacheReadPres:  false,
			wantCacheWritePres: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var usage ResponsesUsage
			if err := json.Unmarshal([]byte(tc.wire), &usage); err != nil {
				t.Fatalf("unmarshal usage: %v", err)
			}
			got := convertResponsesUsage(&usage)
			if got == nil {
				t.Fatal("convertResponsesUsage returned nil")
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
			if got.CacheCreationInputTokensPresent != tc.wantCacheWritePres {
				t.Fatalf("CacheCreationInputTokensPresent=%v want %v (%+v)",
					got.CacheCreationInputTokensPresent, tc.wantCacheWritePres, got)
			}
		})
	}
}

func TestU1ResponsesResponseConversionKeepsExplicitZeroPresence(t *testing.T) {
	var resp ResponsesResponse
	wire := `{"id":"resp_u1_presence","object":"response","model":"gpt-5.5","created_at":1,"status":"completed","output":[],"usage":{"input_tokens":0,"output_tokens":1,"total_tokens":1,"input_tokens_details":{"cached_tokens":0}}}`
	if err := json.Unmarshal([]byte(wire), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	got := convertToLLMResponseFromResponses(&resp).Usage
	if got == nil || got.PromptTokens != 0 || !got.PromptTokensPresent {
		t.Fatalf("explicit input_tokens=0 presence lost: %+v", got)
	}
	if got.PromptTokensDetails == nil || got.PromptTokensDetails.CachedTokens != 0 ||
		!got.PromptTokensDetails.CachedTokensPresent || !got.CacheReadInputTokensPresent {
		t.Fatalf("explicit cached_tokens=0 presence lost: %+v details=%+v", got, got.PromptTokensDetails)
	}
}
