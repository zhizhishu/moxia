package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

func TestCountResponseOutputImages(t *testing.T) {
	part := transformerModel.MessageContentPart{Type: "image_url", ImageURL: &transformerModel.ImageURL{URL: "https://cdn.example/x"}}
	msg := &transformerModel.Message{
		Images: []transformerModel.MessageContentPart{{ImageURL: part.ImageURL}, {}, {ImageURL: &transformerModel.ImageURL{URL: " "}}},
		Content: transformerModel.MessageContent{MultipleContent: []transformerModel.MessageContentPart{
			part, {Type: "image_url"}, {Type: "text", ImageURL: part.ImageURL},
		}},
	}
	resp := &transformerModel.InternalLLMResponse{Choices: []transformerModel.Choice{{Message: msg}, {Delta: msg}}}
	if got := countResponseOutputImages(resp); got != 4 || countResponseOutputImages(nil) != 0 {
		t.Fatalf("output count=%d", got)
	}
}

func TestImagesLiveIdentityRoundsAndCancel(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", nil)
	c.Set("user_name", "owner")
	c.Set("api_key_name", "studio")
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	s := startImagesRequestState(c, "alias", imageEndpointName("/images/edits"), 7, 9, cancel)
	s.startRound("first", "a")
	s.finishRound("retry", 12)
	s.startRound("second", "b")
	if err := CancelRunningRequest(s.ID, s.StartedAt); err != nil {
		t.Fatal(err)
	}
	s.finishRound("canceled", 3)
	s.finish(ctx)
	if s.Status != "canceled" || s.Endpoint != "images_edits" || s.UserName != "owner" || s.APIKeyName != "studio" ||
		len(s.Attempts) != 2 || s.Attempts[0].LatencyMs != 12 || s.Attempts[1].ChannelName != "second" {
		t.Fatalf("state: %+v", s.RequestState)
	}
}

func TestImagesResponseCaptureKeepsBytesAndReferences(t *testing.T) {
	withLogImages(t)
	img := fakeImage(t, 30000)
	raw := b64(img)
	body := `{"data":[{"b64_json":"` + raw + `"},{"url":"https://cdn.example/x.png"},{"url":"data:bad"}],"usage":{"total_tokens":8}}`
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
	m := &imagesRelayMetrics{}
	c.Set(imagesResponseLogKey, m)
	delivery := newImagesJSONDeliveryRecorder(c.Writer)
	c.Writer = delivery
	up := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
	_, written, _, err := proxyNonStreamWithResponseID(c, up)
	if err != nil || !written || w.Body.String() != body || delivery.DeliveredImages() != 2 {
		t.Fatalf("downstream changed: written=%v err=%v", written, err)
	}
	var row model.RelayLog
	m.upstreamBodyLog.applyTo(&row)
	if m.ImageCount != 2 || len(row.ImageHashes) != 1 || row.ImageHashes[0] != sha(img) || countFiles(t) != 1 {
		t.Fatalf("count=%d hashes=%v", m.ImageCount, row.ImageHashes)
	}
	if strings.Contains(m.ResponseContent, raw[:64]) || !strings.Contains(m.ResponseContent, "id="+sha(img)) ||
		!strings.Contains(m.ResponseContent, "https://cdn.example/x.png") || !strings.Contains(m.ResponseContent, `"total_tokens":8`) {
		t.Fatal("missing URL, usage or hash, or raw base64 leaked")
	}
}

func TestImagesGeminiMirrorOnlyForSuccessfulJSON(t *testing.T) {
	withLogImages(t)
	for _, fail := range []bool{false, true} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		m := &imagesRelayMetrics{}
		c.Set(imagesResponseLogKey, m)
		var usage *imagesUsage
		var err error
		restore := mirrorGeminiImageResponse(c, &usage, &err)
		c.Header("Content-Type", "application/json")
		body := `{"data":[{"url":"https://cdn.example/x"}]}`
		_, _ = c.Writer.WriteString(body)
		if fail {
			err = io.ErrShortWrite
		}
		restore()
		if w.Body.String() != body || (m.ResponseContent == "") != fail {
			t.Fatalf("failure=%v logged=%q", fail, m.ResponseContent)
		}
	}
}
