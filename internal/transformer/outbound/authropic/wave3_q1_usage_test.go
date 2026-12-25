package authropic

import (
	"context"
	"strings"
	"testing"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
)

func feedAnthropicRoundTrip(t *testing.T, events ...string) (*anthropicModel.MessagesInbound, string) {
	t.Helper()
	out := &MessageOutbound{}
	in := &anthropicModel.MessagesInbound{}
	var wire strings.Builder
	for _, event := range events {
		internal, err := out.TransformStream(context.Background(), []byte(event))
		if err != nil {
			t.Fatalf("outbound TransformStream(%s): %v", event, err)
		}
		if internal == nil {
			continue
		}
		client, err := in.TransformStream(context.Background(), internal)
		if err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
		wire.Write(client)
	}
	return in, wire.String()
}

func TestWave3Q1ExplicitZeroInputAndCacheReadSurviveStreamAggregation(t *testing.T) {
	in, _ := feedAnthropicRoundTrip(t,
		`{"type":"message_start","message":{"id":"msg_q1_zero","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":11,"output_tokens":1,"cache_read_input_tokens":7,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4,"input_tokens":0,"cache_read_input_tokens":0}}`,
		`{"type":"message_stop"}`,
	)
	resp, err := in.GetInternalResponse(context.Background())
	if err != nil || resp == nil || resp.Usage == nil {
		t.Fatalf("aggregate usage: %v %#v", err, resp)
	}
	u := resp.Usage
	if u.PromptTokens != 0 || !u.PromptTokensPresent {
		t.Fatalf("explicit zero input overwritten: %+v", u)
	}
	if u.PromptTokensDetails == nil || u.PromptTokensDetails.CachedTokens != 0 || !u.CacheReadInputTokensPresent {
		t.Fatalf("explicit zero cache read overwritten: %+v", u)
	}
	if u.CompletionTokens != 4 || u.CacheCreationInputTokens != 5 {
		t.Fatalf("other usage fields drifted: %+v", u)
	}
}

func TestWave3Q1TTLOnlyCacheWriteRecomputesOnLaterFrame(t *testing.T) {
	in, _ := feedAnthropicRoundTrip(t,
		`{"type":"message_start","message":{"id":"msg_q1_ttl","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":10,"output_tokens":1,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2,"cache_creation":{"ephemeral_5m_input_tokens":4,"ephemeral_1h_input_tokens":6}}}`,
		`{"type":"message_stop"}`,
	)
	resp, err := in.GetInternalResponse(context.Background())
	if err != nil || resp == nil || resp.Usage == nil {
		t.Fatalf("aggregate usage: %v %#v", err, resp)
	}
	u := resp.Usage
	if u.CacheCreationInputTokens != 10 || u.CacheCreation5mInputTokens != 4 || u.CacheCreation1hInputTokens != 6 {
		t.Fatalf("TTL-only update did not recompute total: %+v", u)
	}
	if u.TotalTokens != 10+2+10 {
		t.Fatalf("total=%d want 22: %+v", u.TotalTokens, u)
	}
}

func TestWave3Q1StopReasonThenUsageDeltaWithoutMessageStopDoesNotFinalize(t *testing.T) {
	in, wire := feedAnthropicRoundTrip(t,
		`{"type":"message_start","message":{"id":"msg_q1_stop","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
		`{"type":"message_delta","usage":{"output_tokens":5}}`,
	)
	if strings.Contains(wire, "message_stop") {
		t.Fatalf("usage delta after stop_reason must not synthesize message_stop before real message_stop: %s", wire)
	}
	stopEvent, err := (&MessageOutbound{}).TransformStream(context.Background(), []byte(`{"type":"message_stop"}`))
	if err != nil {
		t.Fatalf("message_stop outbound: %v", err)
	}
	// Re-run the full sequence ending with the real message_stop; only that may finalize.
	in2, wire2 := feedAnthropicRoundTrip(t,
		`{"type":"message_start","message":{"id":"msg_q1_stop2","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
		`{"type":"message_delta","usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	)
	if !strings.Contains(wire2, "message_stop") {
		t.Fatalf("real message_stop must finalize the stream: %s", wire2)
	}
	resp, err := in2.GetInternalResponse(context.Background())
	if err != nil || resp == nil || resp.Usage == nil || resp.Usage.CompletionTokens != 5 {
		t.Fatalf("final usage after real message_stop: %v %#v", err, resp)
	}
	if stopEvent == nil || !stopEvent.AnthropicMessageStop {
		t.Fatalf("fixture message_stop did not parse: %#v", stopEvent)
	}
	_ = in
}
