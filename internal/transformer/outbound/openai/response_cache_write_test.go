package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestOpenAIReportedCacheWriteTerminalPaths(t *testing.T) {
	const split = `"cached_tokens":20,"cache_write_tokens_details":{"ttl_30m_tokens":30,"ttl_12h_tokens":40}`
	const usage = `{"input_tokens":100,"output_tokens":1,"input_tokens_details":{"cache_write_tokens":70,` + split + `}}`
	const body = `{"status":"completed","model":"sample","prompt_cache_options":{"ttl":"12h"},"output":[],"usage":` + usage + `}`
	const chat = `{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":1,"prompt_tokens_details":{"cache_creation_tokens":70,` + split + `}}}`
	type adapter interface {
		TransformResponse(context.Context, *http.Response) (*model.InternalLLMResponse, error)
		TransformStream(context.Context, []byte) (*model.InternalLLMResponse, error)
	}
	for _, tc := range []struct {
		name   string
		out    adapter
		stream bool
		body   string
	}{
		{"Responses", &ResponseOutbound{}, false, body},
		{"completed", &ResponseOutbound{}, true, `{"type":"response.completed","response":` + body + `,"usage":{"input_tokens":3}}`},
		{"done top-level usage", &ResponseOutbound{}, true, `{"type":"response.done","usage":` + usage + `}`},
		{"Chat", &ChatOutbound{}, false, chat},
		{"Chat final usage", &ChatOutbound{}, true, chat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resp *model.InternalLLMResponse
			var err error
			if tc.stream {
				resp, err = tc.out.TransformStream(context.Background(), []byte(tc.body))
			} else {
				resp, err = tc.out.TransformResponse(context.Background(), &http.Response{
					StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body)),
				})
			}
			if err != nil || resp == nil || resp.Usage == nil {
				t.Fatalf("missing usage: resp=%+v err=%v", resp, err)
			}
			u := resp.Usage
			checkOpenAIWriteReport(t, u.OpenAICacheWrite, 70, 30, 40)
			if u.PromptTokens != 100 || u.CompletionTokens != 1 || u.TotalTokens != 101 ||
				u.PromptTokensDetails == nil || u.PromptTokensDetails.CachedTokens != 20 || !u.CacheReadInputTokensPresent ||
				u.CacheCreationInputTokensPresent || u.CacheCreationInputTokens != 0 || u.SeparateCacheInputTokens ||
				u.CacheCreation5mInputTokens != 0 || u.CacheCreation1hInputTokens != 0 {
				t.Fatalf("write report changed usage or invented a read: %+v", u)
			}
			wire, err := json.Marshal(u)
			if err != nil || strings.Contains(string(wire), "CacheWrite") || strings.Contains(string(wire), "cache_write") || strings.Contains(string(wire), "ttl_") {
				t.Fatalf("internal evidence leaked into wire usage: %s, err=%v", wire, err)
			}
		})
	}
}

func TestResponsesReportedCacheWritePresenceNotInferred(t *testing.T) {
	for _, tc := range []struct {
		name, usage        string
		total, short, long int64 // -1 denotes an absent field, not zero.
	}{
		{"only policy", `{"prompt_cache_options":{"mode":"explicit","ttl":"12h"},"prompt_cache_retention":"30m"}`, -1, -1, -1},
		{"total only", `{"input_tokens_details":{"cache_write_tokens":70},"prompt_cache_options":{"ttl":"12h"}}`, 70, -1, -1},
		{"explicit zero", `{"input_tokens_details":{"cache_write_tokens":70,"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":70}}}`, 70, 0, 70},
		{"no total", `{"input_tokens_details":{"cache_write_tokens_details":{"ttl_30m_tokens":12}}}`, -1, 12, -1},
		{"prompt alias", `{"prompt_tokens_details":{"cache_creation_tokens":0,"cache_write_tokens_details":{"ttl_12h_tokens":0}}}`, 0, -1, 0},
		{"do not splice aliases", `{"input_tokens_details":{"cache_write_tokens":0,"cache_write_tokens_details":{"ttl_30m_tokens":0}},"prompt_tokens_details":{"cache_creation_tokens":53,"cache_write_tokens_details":{"ttl_12h_tokens":53}}}`, 0, 0, -1},
		{"ignore other lifetimes", `{"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":5},"input_tokens_details":{"cache_write_tokens_details":{"ttl_1h_tokens":5}}}`, -1, -1, -1},
		{"invalid types", `{"input_tokens_details":{"cache_write_tokens":null,"cache_write_tokens_details":{"ttl_30m_tokens":"0","ttl_12h_tokens":true}}}`, -1, -1, -1},
		{"invalid numbers", `{"input_tokens_details":{"cache_write_tokens":-1,"cache_write_tokens_details":{"ttl_30m_tokens":1.5,"ttl_12h_tokens":9223372036854775808}}}`, -1, -1, -1},
		{"valid sibling", `{"input_tokens_details":{"cache_write_tokens_details":{"ttl_30m_tokens":-1,"ttl_12h_tokens":9}}}`, -1, -1, 9},
		{"invalid breakdown", `{"input_tokens_details":{"cache_write_tokens":8,"cache_write_tokens_details":[]}}`, 8, -1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var usage ResponsesUsage
			if err := json.Unmarshal([]byte(tc.usage), &usage); err != nil {
				t.Fatal(err)
			}
			u := convertResponsesUsage(&usage)
			checkOpenAIWriteReport(t, u.OpenAICacheWrite, tc.total, tc.short, tc.long)
			if u.CacheReadInputTokensPresent || u.PromptTokensDetails != nil {
				t.Fatalf("write-only details manufactured a cache read: %+v", u)
			}
		})
	}
}

func checkOpenAIWriteReport(t *testing.T, got *model.OpenAICacheWrite, total, short, long int64) {
	t.Helper()
	if total < 0 && short < 0 && long < 0 {
		if got != nil {
			t.Fatalf("invented cache write report: %+v", got)
		}
		return
	}
	if got == nil {
		t.Fatal("lost cache write report")
	}
	for i, n := range []*int64{got.Tokens, got.TTL30mTokens, got.TTL12hTokens} {
		want := []int64{total, short, long}[i]
		if (n == nil) != (want < 0) || (n != nil && *n != want) {
			t.Fatalf("counter %d = %v, want %d", i, n, want)
		}
	}
}
