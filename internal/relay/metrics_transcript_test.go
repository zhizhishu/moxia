package relay

import (
	"encoding/json"
	"strings"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestSubmittedTranscriptSurvivesCandidateRewriteWithoutRawFields(t *testing.T) {
	const id = -72143
	snapshot.Channels.Set(id, dbmodel.Channel{CustomHeader: []dbmodel.CustomHeader{{HeaderKey: "X-Region", HeaderValue: "sample"}}})
	t.Cleanup(func() { snapshot.Channels.Del(id) })
	original := "  sample sk-SYNTHETIC-USER-ONLY, AKIAABCDEFGHIJKLMNOP, Bearer TEST-ONLY  "
	req := &model.InternalLLMRequest{
		Model:      "fixture",
		Messages:   []model.Message{{Role: "user", Content: model.MessageContent{Content: &original}}},
		RawRequest: []byte(`{"unrecognized_private_field":"must-not-collect"}`),
	}
	m := &RelayMetrics{InternalRequest: req, ParamOverride: `{"messages":[{"role":"user","content":"outbound-only"}],"max_tokens":47}`}
	m.freezeSubmittedMessages()
	replacement := "rewritten"
	req.Messages[0].Content.Content = &replacement
	logged := m.requestTranscriptForLog(nil)
	var obj struct {
		Messages  []model.Message `json:"messages"`
		MaxTokens int             `json:"max_tokens"`
	}
	if json.Unmarshal([]byte(logged), &obj) != nil || len(obj.Messages) != 1 || obj.Messages[0].Content.Content == nil ||
		*obj.Messages[0].Content.Content != original || obj.MaxTokens != 47 {
		t.Fatal("the accepted typed message or unrelated override was lost")
	}
	if strings.Contains(logged, "outbound-only") || strings.Contains(logged, "must-not-collect") || *req.Messages[0].Content.Content != replacement {
		t.Fatal("transcript imported a raw field or changed the outbound request")
	}
}
