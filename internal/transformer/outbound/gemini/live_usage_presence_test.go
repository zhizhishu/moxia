package gemini

import (
	"encoding/json"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestLiveUsageKeepsExplicitZeroDistinctFromMissing(t *testing.T) {
	for _, tt := range []struct {
		json string
		zero bool
		want int64
	}{
		{`{}`, false, 0},
		{`{"candidatesTokenCount":null}`, false, 0},
		{`{"candidatesTokenCount":0}`, true, 0},
		{`{"candidatesTokenCount":13}`, false, 13},
	} {
		var u model.GeminiUsageMetadata
		if err := json.Unmarshal([]byte(tt.json), &u); err != nil {
			t.Fatal(err)
		}
		got := convertGeminiToLLMResponse(&model.GeminiGenerateContentResponse{UsageMetadata: &u}, true).Usage
		if got == nil || got.CompletionTokensReported != tt.zero || got.CompletionTokens != tt.want {
			t.Fatalf("%s: normalized usage = %+v", tt.json, got)
		}
	}
}
