package anthropic

import (
	"encoding/json"
	"testing"
)

func TestWave3P2ExplicitCacheWriteZeroClearsStaleTTL(t *testing.T) {
	prev := &Usage{}
	if err := json.Unmarshal([]byte(`{"input_tokens":11,"output_tokens":1,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}`), prev); err != nil {
		t.Fatal(err)
	}
	delta := &Usage{}
	if err := json.Unmarshal([]byte(`{"output_tokens":2,"cache_creation_input_tokens":0}`), delta); err != nil {
		t.Fatal(err)
	}
	merged := MergeMessagesUsage(prev, delta)
	if merged.CacheCreationInputTokens != 0 || !merged.CacheCreationInputTokensPresent {
		t.Fatalf("explicit zero total lost: %+v", merged)
	}
	if merged.CacheCreation5mInputTokens != 0 || merged.CacheCreation1hInputTokens != 0 {
		t.Fatalf("stale TTL survived explicit zero: %+v", merged)
	}
}
