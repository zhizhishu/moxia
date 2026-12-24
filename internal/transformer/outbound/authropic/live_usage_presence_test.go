package authropic

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
)

func TestLiveUsageKeepsExplicitZeroDistinctFromMissing(t *testing.T) {
	for _, tt := range []struct {
		json string
		zero bool
		want int64
	}{
		{`{}`, false, 0},
		{`{"output_tokens":null}`, false, 0},
		{`{"output_tokens":0}`, true, 0},
		{`{"output_tokens":13}`, false, 13},
	} {
		var u anthropic.Usage
		if err := json.Unmarshal([]byte(tt.json), &u); err != nil {
			t.Fatal(err)
		}
		got := convertAnthropicUsage(&u)
		if got == nil || got.CompletionTokensReported != tt.zero || got.CompletionTokens != tt.want {
			t.Fatalf("%s: normalized usage = %+v", tt.json, got)
		}
	}
}
