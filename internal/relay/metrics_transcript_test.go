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

func TestSubmittedTranscriptKeepsLongSessionAcrossRewrite(t *testing.T) {
	original := "LONG-SESSION-HEAD:" + strings.Repeat("0123456789abcdef", 80*1024)
	req := &model.InternalLLMRequest{
		Model:    "fixture",
		Messages: []model.Message{{Role: "user", Content: model.MessageContent{Content: &original}}},
	}
	raw, err := json.Marshal(req.Messages)
	if err != nil || len(raw) <= logContentColumnLimit {
		t.Fatalf("fixture must exceed one stored column: bytes=%d err=%v", len(raw), err)
	}
	m := &RelayMetrics{InternalRequest: req}
	m.freezeSubmittedMessages()
	replacement := "rewritten-outbound"
	req.Messages[0].Content.Content = &replacement

	logged := m.requestTranscriptForLog(nil)
	if strings.Contains(logged, replacement) || !strings.Contains(logged, "LONG-SESSION-HEAD:") {
		t.Fatal("long submitted transcript fell back to the rewritten outbound request")
	}
	if !json.Valid([]byte(logged)) {
		t.Fatal("frozen transcript is not valid JSON before storage capping")
	}
	capped := capLogColumn(logged)
	if len(capped) > logContentColumnLimit || !strings.Contains(capped, "LONG-SESSION-HEAD:") ||
		!strings.Contains(capped, "bytes before truncation") {
		t.Fatalf("stored column cap lost the original prefix or marker: bytes=%d", len(capped))
	}
}

func TestSubmittedTranscriptBoundsOversizedSession(t *testing.T) {
	original := "ORIGINAL:" + strings.Repeat("汉", logContentColumnLimit)
	m := &RelayMetrics{InternalRequest: &model.InternalLLMRequest{Messages: []model.Message{
		{Role: "user", Content: model.MessageContent{Content: &original}},
	}}}
	m.freezeSubmittedMessages()
	original = "OUTBOUND-REWRITE"
	s := m.requestTranscriptForLog(nil)
	if len(m.submittedMessages) > logContentColumnLimit || strings.Contains(s, original) || !strings.Contains(s, "ORIGINAL:") || !strings.Contains(s, "bytes before truncation") {
		t.Fatalf("oversized snapshot leaked rewrite, lost marker or exceeded limit: %d", len(m.submittedMessages))
	}
}

func TestSubmittedTranscriptKeepsLargeAttachmentSession(t *testing.T) {
	withLogImages(t)
	saved := stubLogImageEnqueue(t)
	img := fakeImage(t, 900*1024)
	original := "ATTACHMENT-SESSION-MARKER"
	dataURL := "data:image/png;base64," + b64(img)
	req := &model.InternalLLMRequest{
		Model: "fixture",
		Messages: []model.Message{{
			Role: "user",
			Content: model.MessageContent{MultipleContent: []model.MessageContentPart{
				{Type: "text", Text: &original},
				{Type: "image_url", ImageURL: &model.ImageURL{URL: dataURL}},
			}},
		}},
	}
	raw, err := json.Marshal(req.Messages)
	if err != nil || len(raw) <= logContentColumnLimit {
		t.Fatalf("attachment fixture must exceed one stored column: bytes=%d err=%v", len(raw), err)
	}
	m := &RelayMetrics{InternalRequest: req}
	m.freezeSubmittedMessages()
	replacement := "rewritten-outbound"
	req.Messages[0].Content.MultipleContent[0].Text = &replacement

	var body upstreamBodyLog
	body.archive.snapshotted = true // force the legacy queue path regardless of archive policy state
	logged := body.contentWithImagesField("request_content", func(c *imageCapture) string {
		return m.requestTranscriptForLog(c)
	})
	h := sha(img)
	if strings.Contains(logged, replacement) || !strings.Contains(logged, original) || !strings.Contains(logged, "id="+h) {
		t.Fatalf("large attachment transcript lost original text or image placeholder: %.300s", logged)
	}
	if len(logged) > logContentColumnLimit {
		t.Fatalf("stripped attachment transcript exceeds column cap: %d", len(logged))
	}
	if len(*saved) != 1 || (*saved)[0] != h {
		t.Fatalf("visible attachment should be enqueued once, got %v", *saved)
	}
}
