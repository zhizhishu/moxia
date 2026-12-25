package relay

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestU2GuardRestoresTemporaryFieldsAcrossSameKeyRecovery(t *testing.T) {
	setupRedactDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	const (
		modelName   = "gpt-5.5"
		cursor      = "resp_u2_guard_known"
		ciphertext  = "gAAAAAB_u2_guard_fake_encrypted_reasoning"
		email       = "u2-guard@example.com"
		channelKey  = "u2-guard-responses-test-key"
		requestBody = `{"model":"gpt-5.5","stream":false,"previous_response_id":"` + cursor + `","instructions":"Protect ` + email + `","input":[{"type":"reasoning","encrypted_content":"` + ciphertext + `"},{"type":"message","role":"user","content":[{"type":"input_text","text":"Contact ` + email + `"}]}]}`
	)
	type seenRequest struct {
		body       string
		path       string
		auth       string
		receivedAt time.Time
	}
	seen := make(chan seenRequest, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		shot := seenRequest{string(raw), r.URL.Path, r.Header.Get("Authorization"), time.Now()}
		select {
		case seen <- shot:
		default:
			t.Error("unexpected extra calls")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch {
		case strings.Contains(shot.body, cursor):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"previous_response_not_found","message":"Previous response not found","type":"invalid_request_error"}}`)
		case strings.Contains(shot.body, ciphertext):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"invalid_encrypted_content","message":"Encrypted content could not be decrypted or parsed","type":"invalid_request_error"}}`)
		default:
			writeCodexShapeResponsesSSEWithText(w, "resp_u2_guard_answer", modelName, "recovered")
		}
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name: "u2-guard-responses-recovery", Type: outbound.OutboundTypeOpenAIResponse, Enabled: true,
		Model: modelName, BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		RedactEnabled: true, RedactFlags: "E",
		Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: channelKey}},
	}
	if err := op.ChannelCreate(&channel, t.Context()); err != nil {
		t.Fatal(err)
	}
	key := channel.Keys[0]
	ownerKey, ownerUser := seedRelayTestPrincipal(t)
	recordResponsesSessionOwned(t.Context(), cursor, channel.ID, key.ID, ownerKey.ID, ownerUser.ID, "", responseSessionSourceResponses)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(requestBody))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("api_key_id", ownerKey.ID)
	c.Set("user_id", ownerUser.ID)
	req, inAdapter, err := parseRequest(inbound.InboundTypeOpenAIResponse, c)
	if err != nil {
		t.Fatal(err)
	}
	stop := "end " + email
	req.Stop = &model.Stop{Stop: &stop}
	req.TransformOptions.VerbatimUpstreamURL = true
	original := cloneInternalRequestForRetry(req)
	metrics := NewRelayMetrics(ownerKey.ID, ownerUser.ID, "127.0.0.1", modelName, req)
	parent := &relayRequest{
		c: c, inboundType: inbound.InboundTypeOpenAIResponse, inAdapter: inAdapter,
		requestModel: modelName, internalRequest: req, metrics: metrics,
		apiKeyID: ownerKey.ID, userID: ownerUser.ID,
	}
	outAdapter := outbound.Get(channel.Type)
	attempt := &relayAttempt{relayRequest: parent, channel: &channel, usedKey: key, outAdapter: outAdapter}
	t.Cleanup(attempt.redactClose)

	status, err := attempt.forward(nil)
	if err != nil || status != http.StatusOK || !strings.Contains(rec.Body.String(), "recovered") {
		t.Fatalf("same-key recovery returned %d, err=%v, downstream=%s", status, err, rec.Body.String())
	}
	if len(seen) != 3 {
		t.Fatalf("fake upstream calls=%d, want original plus cursor and encrypted-content recoveries", len(seen))
	}
	for i := 0; i < 3; i++ {
		shot := <-seen
		hasCursor := strings.Contains(shot.body, cursor)
		hasCipher := strings.Contains(shot.body, ciphertext)
		if shot.path != "/v1/responses" || shot.auth != "Bearer "+channelKey ||
			hasCursor != (i == 0) || hasCipher != (i < 2) ||
			!strings.Contains(shot.body, `"stream":true`) ||
			strings.Contains(shot.body, email) || !redactTokenRe.MatchString(shot.body) {
			t.Fatalf("unexpected wire state in try %d: %+v", i+1, shot)
		}
		if i == 2 && (metrics.RequestSentTime.Before(metrics.StartTime) ||
			metrics.RequestSentTime.After(shot.receivedAt) ||
			metrics.ResponseHeaderTime.Before(shot.receivedAt) ||
			metrics.FirstTokenTime.Before(metrics.ResponseHeaderTime)) {
			t.Fatalf("retry timing order changed: start=%v sent=%v upstream received=%v headers=%v first content=%v",
				metrics.StartTime, metrics.RequestSentTime, shot.receivedAt, metrics.ResponseHeaderTime, metrics.FirstTokenTime)
		}
	}
	if parent.internalRequest != req || req.Stream != original.Stream || req.PreviousResponseID != original.PreviousResponseID ||
		req.ResponsesInstructions != original.ResponsesInstructions || req.Stop != original.Stop ||
		!bytes.Equal(req.ResponsesInputRaw, original.ResponsesInputRaw) || !reflect.DeepEqual(req.Messages, original.Messages) ||
		!req.TransformOptions.VerbatimUpstreamURL {
		t.Fatal("same-key recovery leaked temporary stream, cursor, redaction, ciphertext or URL state")
	}
}
