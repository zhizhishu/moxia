package relay

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	anthropicInbound "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	anthropicOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/authropic"
)

func anthropicNonStreamSSE(events ...string) string {
	var body strings.Builder
	for _, event := range events {
		body.WriteString("data: ")
		body.WriteString(event)
		body.WriteString("\n\n")
	}
	return body.String()
}

func runAnthropicStreamToNonStreamAttempt(t *testing.T, body string) (*relayAttempt, *httptest.ResponseRecorder, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	ra := &relayAttempt{relayRequest: &relayRequest{
		c:            c,
		inboundType:  inbound.InboundTypeAnthropic,
		inAdapter:    &anthropicInbound.MessagesInbound{},
		requestModel: "claude-sonnet-4-5",
	}}
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	err := ra.handleStreamResponseAsNonStream(c.Request.Context(), response, &anthropicOutbound.MessageOutbound{}, 0)
	return ra, rec, err
}

func runAnthropicStreamToNonStream(t *testing.T, body string) (string, error) {
	t.Helper()
	_, rec, err := runAnthropicStreamToNonStreamAttempt(t, body)
	return rec.Body.String(), err
}

func decodeAnthropicMessage(t *testing.T, raw string) anthropicInbound.Message {
	t.Helper()
	var parsed anthropicInbound.Message
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("decode aggregated Anthropic response %q: %v", raw, err)
	}
	return parsed
}

const (
	anthropicStreamMessageStart = `{"type":"message_start","message":{"id":"msg_signature_only","type":"message","role":"assistant","content":[],"model":"claude-sonnet-4-5"}}`
	anthropicThinkingBlockStart = `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`
	anthropicThinkingBlockStop  = `{"type":"content_block_stop","index":0}`
	anthropicMessageDeltaEnd    = `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null}}`
	anthropicMessageStop        = `{"type":"message_stop"}`
)

func anthropicSignatureDelta(signature string) string {
	return `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + signature + `"}}`
}

// TestAnthropicStreamToNonStreamPreservesSignatureOnlyThinking covers C-P0-6 for
// the full message envelope: a display:"omitted" thinking block (empty text plus
// signature) must survive SSE aggregation and be delivered as
// {"type":"thinking","thinking":"","signature":"..."} to a non-stream client.
func TestAnthropicStreamToNonStreamPreservesSignatureOnlyThinking(t *testing.T) {
	const signature = "EosnCkYICxIMMb3LzNrMuTESTSIG"
	body := anthropicNonStreamSSE(
		anthropicStreamMessageStart,
		anthropicThinkingBlockStart,
		anthropicSignatureDelta(signature),
		anthropicThinkingBlockStop,
		anthropicMessageDeltaEnd,
		anthropicMessageStop,
	)

	raw, err := runAnthropicStreamToNonStream(t, body)
	if err != nil {
		t.Fatalf("stream -> non-stream aggregation failed: %v", err)
	}
	parsed := decodeAnthropicMessage(t, raw)
	if len(parsed.Content) != 1 || parsed.Content[0].Type != "thinking" {
		t.Fatalf("content = %#v, want one thinking block", parsed.Content)
	}
	if parsed.Content[0].Thinking == nil || *parsed.Content[0].Thinking != "" {
		t.Fatalf("thinking = %#v, want an explicit empty string", parsed.Content[0].Thinking)
	}
	if parsed.Content[0].Signature == nil || *parsed.Content[0].Signature != signature {
		t.Fatalf("signature = %#v, want %q", parsed.Content[0].Signature, signature)
	}
	if !strings.Contains(raw, `"thinking":""`) {
		t.Fatalf("explicit empty thinking field missing from aggregate: %s", raw)
	}
}

// TestAnthropicStreamToNonStreamSignatureOnlyFinishWithoutMessageStop locks the
// strict Messages completion contract: a real upstream message_stop is the only
// terminal. A message_delta stop_reason followed by EOF must be rejected as an
// upstream truncation rather than promoted to a successful aggregate.
func TestAnthropicStreamToNonStreamSignatureOnlyFinishWithoutMessageStop(t *testing.T) {
	const signature = "EosnCkYICxIMMb3LzNrMuSIGONLY"
	body := anthropicNonStreamSSE(
		anthropicStreamMessageStart,
		anthropicThinkingBlockStart,
		anthropicSignatureDelta(signature),
		anthropicThinkingBlockStop,
		anthropicMessageDeltaEnd,
	)

	ra, rec, err := runAnthropicStreamToNonStreamAttempt(t, body)
	var local *localRelayError
	if !errors.As(err, &local) || local.code != "moxia_upstream_stream_truncated" {
		t.Fatalf("finish without message_stop must be rejected as truncated, got %v body=%q", err, rec.Body.String())
	}
	if ra.outputIncompleteReason != dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal {
		t.Fatalf("truncated stream missing log diagnostic: %q", ra.outputIncompleteReason)
	}
	if strings.Contains(rec.Body.String(), signature) {
		t.Fatalf("truncated stream must not deliver partial thinking JSON: %q", rec.Body.String())
	}
}

// TestAnthropicStreamToNonStreamSignatureOnlyWithoutTerminalIsTruncated covers
// the negative side of the signature-only fix: a stream carrying only a
// reasoning signature and closing before finish/message_stop must still be
// reported as an upstream truncation, not turned into a successful aggregate.
func TestAnthropicStreamToNonStreamSignatureOnlyWithoutTerminalIsTruncated(t *testing.T) {
	const signature = "EosnCkYICxIMMb3LzNrMuSIGTRUNCATED"
	body := anthropicNonStreamSSE(
		anthropicStreamMessageStart,
		anthropicThinkingBlockStart,
		anthropicSignatureDelta(signature),
		anthropicThinkingBlockStop,
	)

	ra, rec, err := runAnthropicStreamToNonStreamAttempt(t, body)
	var local *localRelayError
	if !errors.As(err, &local) || local.code != "moxia_upstream_stream_truncated" {
		t.Fatalf("signature-only stream without terminal must be rejected with the existing truncation code, got %v, body=%q", err, rec.Body.String())
	}
	if ra.outputIncompleteReason != dbmodel.RelayLogOutputIncompleteUpstreamMissingTerminal {
		t.Fatalf("truncated signature-only stream missing log diagnostic: %q", ra.outputIncompleteReason)
	}
	if strings.Contains(rec.Body.String(), signature) {
		t.Fatalf("truncated stream must not deliver partial thinking JSON: %q", rec.Body.String())
	}
}

// TestAnthropicStreamToNonStreamDecodesRedactedThinking covers the redacted
// variant: the opaque payload arrives on content_block_start and must be decoded
// back into a redacted_thinking data block, not a thinking.signature marker.
func TestAnthropicStreamToNonStreamDecodesRedactedThinking(t *testing.T) {
	const blob = "EvcBCkgIAxABGAIiQredactedStreamBlob=="
	body := anthropicNonStreamSSE(
		anthropicStreamMessageStart,
		`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"`+blob+`"}}`,
		anthropicThinkingBlockStop,
		anthropicMessageDeltaEnd,
		anthropicMessageStop,
	)

	raw, err := runAnthropicStreamToNonStream(t, body)
	if err != nil {
		t.Fatalf("redacted stream -> non-stream aggregation failed: %v", err)
	}
	parsed := decodeAnthropicMessage(t, raw)
	if len(parsed.Content) != 1 || parsed.Content[0].Type != "redacted_thinking" {
		t.Fatalf("content = %#v, want one redacted_thinking block", parsed.Content)
	}
	if parsed.Content[0].Data != blob {
		t.Fatalf("redacted data = %q, want %q", parsed.Content[0].Data, blob)
	}
	if strings.Contains(raw, "redacted_thinking:") {
		t.Fatalf("redacted marker leaked into the aggregate: %s", raw)
	}
}
