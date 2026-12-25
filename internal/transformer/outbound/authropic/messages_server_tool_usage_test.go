package authropic

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	anthropicModel "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestMessagesStreamTracksBlocksByOriginalIndexTypeID(t *testing.T) {
	o := &MessageOutbound{}
	events := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_A","name":"A","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","id":"srvu_B","name":"web_search","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"x\"}"}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_C","name":"C","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"c\":3}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4}}`,
		`{"type":"message_stop"}`,
	}
	args := map[string]string{}
	server := map[string]bool{}
	ids := map[int]string{}
	for _, raw := range events {
		resp, err := o.TransformStream(context.Background(), []byte(raw))
		if err != nil {
			t.Fatalf("event %s: %v", raw, err)
		}
		if resp == nil {
			continue
		}
		for _, choice := range resp.Choices {
			msg := choice.Delta
			if msg == nil {
				continue
			}
			for _, tc := range msg.ToolCalls {
				ids[tc.Index] = tc.ID
				if tc.ServerToolUse {
					server[tc.ID] = true
				}
				if tc.Function.Arguments != "" {
					args[tc.ID] += tc.Function.Arguments
				}
			}
		}
	}
	if len(ids) != 3 || ids[0] != "toolu_A" || ids[1] != "srvu_B" || ids[2] != "toolu_C" {
		t.Fatalf("tool indices/ids crossed: %#v", ids)
	}
	if args["toolu_A"] != `{"a":1}` || args["srvu_B"] != `{"query":"x"}` || args["toolu_C"] != `{"c":3}` {
		t.Fatalf("tool args crossed: %#v", args)
	}
	if !server["srvu_B"] || server["toolu_A"] || server["toolu_C"] {
		t.Fatalf("server_tool_use classification wrong: %#v", server)
	}
}

func TestMessagesNonStreamServerToolUseProjectedWithoutClientTask(t *testing.T) {
	msg := &anthropicModel.Message{
		ID: "msg_ns", Type: "message", Role: "assistant", Model: "claude-opus-5-5",
		Content: []anthropicModel.MessageContentBlock{
			{Type: "tool_use", ID: "toolu_A", Name: strPtr("A"), Input: json.RawMessage(`{"a":1}`)},
			{Type: "server_tool_use", ID: "srvu_B", Name: strPtr("web_search"), Input: json.RawMessage(`{"query":"x"}`)},
			{Type: "tool_use", ID: "toolu_C", Name: strPtr("C"), Input: json.RawMessage(`{"c":3}`)},
		},
		StopReason: strPtr("pause_turn"),
		Usage:      &anthropicModel.Usage{InputTokens: 3, OutputTokens: 2},
	}
	internal := convertToLLMResponse(msg)
	if len(internal.Choices) != 1 || len(internal.Choices[0].Message.ToolCalls) != 3 {
		t.Fatalf("tool calls=%#v", internal.Choices)
	}
	if !internal.Choices[0].Message.ToolCalls[1].ServerToolUse {
		t.Fatalf("server tool flag lost")
	}
	if internal.AnthropicStopReason == nil || *internal.AnthropicStopReason != "pause_turn" {
		t.Fatalf("native stop reason lost: %#v", internal.AnthropicStopReason)
	}
	raw, err := (&anthropicModel.MessagesInbound{}).TransformResponse(context.Background(), internal)
	if err != nil {
		t.Fatalf("inbound response: %v", err)
	}
	var out struct {
		Content []struct {
			Type  string          `json:"type"`
			ID    string          `json:"id"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		StopReason   *string `json:"stop_reason"`
		StopSequence *string `json:"stop_sequence"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode: %v body=%s", err, raw)
	}
	if len(out.Content) != 3 || out.Content[0].Type != "tool_use" || out.Content[1].Type != "server_tool_use" || out.Content[2].Type != "tool_use" {
		t.Fatalf("content blocks wrong: %s", raw)
	}
	if out.Content[0].ID != "toolu_A" || out.Content[1].ID != "srvu_B" || out.Content[2].ID != "toolu_C" {
		t.Fatalf("ids wrong: %s", raw)
	}
	if string(out.Content[0].Input) != `{"a":1}` || string(out.Content[1].Input) != `{"query":"x"}` || string(out.Content[2].Input) != `{"c":3}` {
		t.Fatalf("inputs crossed: %s", raw)
	}
	if out.StopReason == nil || *out.StopReason != "pause_turn" {
		t.Fatalf("stop_reason=%v", out.StopReason)
	}
	if !strings.Contains(string(raw), `"stop_sequence":null`) {
		t.Fatalf("explicit null stop_sequence missing: %s", raw)
	}
}

func TestMessagesUsageMergePresenceTTLAndCumulativeOutput(t *testing.T) {
	o := &MessageOutbound{}
	events := []string{
		`{"type":"message_start","message":{"id":"msg_u","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":11,"output_tokens":1,"cache_read_input_tokens":7,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`,
		`{"type":"message_stop"}`,
	}
	var final *model.InternalLLMResponse
	for _, raw := range events {
		resp, err := o.TransformStream(context.Background(), []byte(raw))
		if err != nil {
			t.Fatalf("event: %v", err)
		}
		if resp != nil && resp.Usage != nil {
			final = resp
		}
	}
	if final == nil || final.Usage == nil {
		t.Fatal("missing final usage")
	}
	u := final.Usage
	if u.PromptTokens != 11 || u.CompletionTokens != 4 || u.CacheCreationInputTokens != 5 ||
		u.CacheCreation5mInputTokens != 2 || u.CacheCreation1hInputTokens != 3 || u.TotalTokens != 27 {
		t.Fatalf("usage = %+v, want input 11 output 4 write 5 (2+3) read 7 total 27", u)
	}
	if u.PromptTokensDetails == nil || u.PromptTokensDetails.CachedTokens != 7 {
		t.Fatalf("cache read = %#v", u.PromptTokensDetails)
	}

	prev := &anthropicModel.Usage{
		InputTokens: 11, OutputTokens: 4, CacheCreationInputTokens: 5,
		CacheCreation5mInputTokens: 2, CacheCreation1hInputTokens: 3,
		CacheReadInputTokens: 7,
		InputTokensPresent:   true, OutputTokensPresent: true,
		CacheCreationInputTokensPresent: true, CacheReadInputTokensPresent: true,
		CacheCreation5mPresent: true, CacheCreation1hPresent: true,
	}
	delta := &anthropicModel.Usage{}
	if err := json.Unmarshal([]byte(`{"output_tokens":0,"cache_read_input_tokens":0}`), delta); err != nil {
		t.Fatal(err)
	}
	merged := anthropicModel.MergeMessagesUsage(prev, delta)
	if merged.OutputTokens != 0 || !merged.OutputTokensPresent {
		t.Fatalf("explicit zero output did not overwrite: %+v", merged)
	}
	if merged.CacheReadInputTokens != 0 || !merged.CacheReadInputTokensPresent {
		t.Fatalf("explicit zero cache read did not overwrite: %+v", merged)
	}
	if merged.InputTokens != 11 || merged.CacheCreationInputTokens != 5 || merged.CacheCreation5mInputTokens != 2 || merged.CacheCreation1hInputTokens != 3 {
		t.Fatalf("absent fields did not inherit: %+v", merged)
	}
	if merged.TotalTokens != 11+0+0+5 {
		t.Fatalf("total=%d", merged.TotalTokens)
	}
	splitOnly := &anthropicModel.Usage{}
	if err := json.Unmarshal([]byte(`{"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}`), splitOnly); err != nil {
		t.Fatal(err)
	}
	derived := anthropicModel.MergeMessagesUsage(nil, splitOnly)
	if derived.CacheCreationInputTokens != 5 {
		t.Fatalf("split-only total=%d, want 5", derived.CacheCreationInputTokens)
	}
}

func TestAnthropicRequestHistoryReemitsServerToolUseType(t *testing.T) {
	body := `{"model":"claude-opus-5-5","max_tokens":16,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_A","name":"A","input":{"a":1}},{"type":"server_tool_use","id":"srvu_B","name":"web_search","input":{"query":"x"}},{"type":"tool_use","id":"toolu_C","name":"C","input":{"c":3}}]},{"role":"user","content":"hi"}]}`
	wire := relayAnthropicBody(t, body)
	if !strings.Contains(wire, `"type":"server_tool_use","id":"srvu_B"`) {
		t.Fatalf("server_tool_use history lost its type: %s", wire)
	}
	if strings.Contains(wire, `"type":"tool_use","id":"srvu_B"`) {
		t.Fatalf("server_tool_use history became a client tool_use: %s", wire)
	}
	if !strings.Contains(wire, `"type":"tool_use","id":"toolu_A"`) || !strings.Contains(wire, `"type":"tool_use","id":"toolu_C"`) {
		t.Fatalf("client tool_use history changed: %s", wire)
	}
}
