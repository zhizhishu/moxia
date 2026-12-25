package authropic

import (
	"context"
	"testing"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
)

func TestWave3R2TTLExplicitZeroBucketSurvivesSecondMerge(t *testing.T) {
	ctx := context.Background()
	out := &MessageOutbound{}
	in := &anthropicModel.MessagesInbound{}
	feed := func(event string) {
		internal, err := out.TransformStream(ctx, []byte(event))
		if err != nil {
			t.Fatalf("outbound TransformStream: %v", err)
		}
		if internal == nil {
			return
		}
		if _, err := in.TransformStream(ctx, internal); err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
	}
	feed(`{"type":"message_start","message":{"id":"msg_r2_ttl","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":10,"output_tokens":1,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}}}`)
	feed(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	feed(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`)
	feed(`{"type":"content_block_stop","index":0}`)
	feed(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":6}}}`)
	feed(`{"type":"message_stop"}`)

	resp, err := in.GetInternalResponse(ctx)
	if err != nil || resp == nil || resp.Usage == nil {
		t.Fatalf("aggregate usage: %v %#v", err, resp)
	}
	u := resp.Usage
	if u.CacheCreationInputTokens != 6 || u.CacheCreation5mInputTokens != 0 || u.CacheCreation1hInputTokens != 6 {
		t.Fatalf("explicit zero 5m bucket resurrected on merge: total=%d 5m=%d 1h=%d",
			u.CacheCreationInputTokens, u.CacheCreation5mInputTokens, u.CacheCreation1hInputTokens)
	}
	if !u.CacheCreationInputTokensPresent {
		t.Fatalf("cache write presence lost: %+v", u)
	}
}
