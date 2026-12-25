package model

import (
	"encoding/json"
	"testing"
)

func TestModelUsagePresenceDistinguishesMissingPromptAndCachedKeysFromExplicitZero(t *testing.T) {
	cases := []struct {
		name                 string
		wire                 string
		wantPromptPresent    bool
		wantCachedPresent    bool
		wantCacheReadPresent bool
		wantCached           int64
	}{
		{
			name:                 "audio_only_details_omits_cached_key",
			wire:                 `{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"audio_tokens":3}}`,
			wantPromptPresent:    true,
			wantCachedPresent:    false,
			wantCacheReadPresent: false,
		},
		{
			name:                 "empty_details_omits_cached_key",
			wire:                 `{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{}}`,
			wantPromptPresent:    true,
			wantCachedPresent:    false,
			wantCacheReadPresent: false,
		},
		{
			name:                 "explicit_zero_cached_key",
			wire:                 `{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":0}}`,
			wantPromptPresent:    true,
			wantCachedPresent:    true,
			wantCacheReadPresent: true,
		},
		{
			name:                 "explicit_zero_cached_key_with_audio",
			wire:                 `{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"audio_tokens":3,"cached_tokens":0}}`,
			wantPromptPresent:    true,
			wantCachedPresent:    true,
			wantCacheReadPresent: true,
		},
		{
			name:                 "positive_cached_key",
			wire:                 `{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":7}}`,
			wantPromptPresent:    true,
			wantCachedPresent:    true,
			wantCacheReadPresent: true,
			wantCached:           7,
		},
		{
			name:                 "explicit_zero_prompt_tokens",
			wire:                 `{"prompt_tokens":0,"completion_tokens":1}`,
			wantPromptPresent:    true,
			wantCachedPresent:    false,
			wantCacheReadPresent: false,
		},
		{
			name:                 "omitted_prompt_tokens",
			wire:                 `{"completion_tokens":1}`,
			wantPromptPresent:    false,
			wantCachedPresent:    false,
			wantCacheReadPresent: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var u Usage
			if err := json.Unmarshal([]byte(tc.wire), &u); err != nil {
				t.Fatalf("unmarshal usage: %v", err)
			}
			if u.PromptTokensPresent != tc.wantPromptPresent {
				t.Fatalf("PromptTokensPresent=%v want %v (%+v)", u.PromptTokensPresent, tc.wantPromptPresent, u)
			}
			if u.CacheReadInputTokensPresent != tc.wantCacheReadPresent {
				t.Fatalf("CacheReadInputTokensPresent=%v want %v (%+v)", u.CacheReadInputTokensPresent, tc.wantCacheReadPresent, u)
			}
			if tc.wantCachedPresent || tc.wantCached != 0 {
				if u.PromptTokensDetails == nil {
					t.Fatalf("missing prompt details: %+v", u)
				}
				if u.PromptTokensDetails.CachedTokensPresent != tc.wantCachedPresent || u.PromptTokensDetails.CachedTokens != tc.wantCached {
					t.Fatalf("cached tokens=%d present=%v want %d/%v (%+v)",
						u.PromptTokensDetails.CachedTokens, u.PromptTokensDetails.CachedTokensPresent,
						tc.wantCached, tc.wantCachedPresent, u.PromptTokensDetails)
				}
			} else if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokensPresent {
				t.Fatalf("missing cached key marked present: %+v", u.PromptTokensDetails)
			}
		})
	}
}
