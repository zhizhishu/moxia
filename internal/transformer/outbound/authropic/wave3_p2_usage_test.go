package authropic

import (
	"context"
	"encoding/json"
	"testing"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestWave3P2ExplicitZeroCacheWriteNotBilledFromStaleTTL(t *testing.T) {
	o := &MessageOutbound{}
	start, err := o.TransformStream(context.Background(), []byte(`{"type":"message_start","message":{"id":"msg_zero","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":11,"output_tokens":1,"cache_read_input_tokens":7,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}}}`))
	if err != nil || start == nil {
		t.Fatalf("message_start: %v %#v", err, start)
	}
	delta, err := o.TransformStream(context.Background(), []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":40,"cache_creation_input_tokens":0}}`))
	if err != nil || delta == nil || delta.Usage == nil {
		t.Fatalf("message_delta must expose latest usage: %v %#v", err, delta)
	}
	u := delta.Usage
	if u.CompletionTokens != 40 {
		t.Fatalf("latest cumulative output lost: %+v", u)
	}
	if !u.CacheCreationInputTokensPresent || u.CacheCreationInputTokens != 0 ||
		u.CacheCreation5mInputTokens != 0 || u.CacheCreation1hInputTokens != 0 {
		t.Fatalf("explicit zero cache write kept stale TTL: %+v", u)
	}

	// A later split-only frame must not override an explicit flat zero total.
	prev := &anthropicModel.Usage{}
	if err := json.Unmarshal([]byte(`{"input_tokens":11,"output_tokens":1,"cache_creation_input_tokens":0}`), prev); err != nil {
		t.Fatal(err)
	}
	split := &anthropicModel.Usage{}
	if err := json.Unmarshal([]byte(`{"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}`), split); err != nil {
		t.Fatal(err)
	}
	merged := anthropicModel.MergeMessagesUsage(prev, split)
	if !merged.CacheCreationInputTokensPresent || merged.CacheCreationInputTokens != 0 {
		t.Fatalf("split-only frame overrode explicit zero total: %+v", merged)
	}
	converted := convertAnthropicUsage(merged)
	if converted == nil || !converted.CacheCreationInputTokensPresent || converted.CacheCreationInputTokens != 0 {
		t.Fatalf("converted explicit zero lost presence: %+v", converted)
	}
	var _ = model.Usage{}
}
