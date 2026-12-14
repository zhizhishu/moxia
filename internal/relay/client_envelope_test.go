package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestClientEnvelopeProtocolMatrix(t *testing.T) {
	for _, in := range []inbound.InboundType{inbound.InboundTypeOpenAIChat, inbound.InboundTypeAnthropic, inbound.InboundTypeOpenAIResponse} {
		for _, out := range []outbound.OutboundType{outbound.OutboundTypeOpenAIChat, outbound.OutboundTypeAnthropic, outbound.OutboundTypeOpenAIResponse, outbound.OutboundTypeGemini} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("in%d/out%d/stream%t", in, out, stream), func(t *testing.T) {
					ra := newIdentityAttempt("public-a")
					ra.inboundType, ra.outAdapter = in, outbound.Get(out)
					ra.channel = &dbmodel.Channel{Type: out}
					ra.internalRequest.Stream = &stream
					raw := identityBody("hello")
					raw.ID, raw.Created, raw.ServiceTier = "upstream_17", 123, "priority"
					if stream {
						raw.Object = "chat.completion.chunk"
						raw.Choices[0].Delta, raw.Choices[0].Message = raw.Choices[0].Message, nil
					}
					ra.captureUpstreamEnvelope(raw)
					ra.captureUpstreamIdentity(raw)
					got := ra.projectClientResponse(raw)
					pattern := "^chatcmpl-[a-zA-Z0-9]{29}$"
					switch in {
					case inbound.InboundTypeAnthropic:
						pattern = "^msg_01[a-zA-Z0-9]{22}$"
					case inbound.InboundTypeOpenAIResponse:
						pattern = "^resp_[0-9a-f]{48}$"
						if out == outbound.OutboundTypeOpenAIResponse {
							pattern = "^upstream_17$"
						}
					}
					if !regexp.MustCompile(pattern).MatchString(got.ID) || got.Created != 123 {
						t.Fatalf("id/created: %q, %d", got.ID, got.Created)
					}
					wantTier := ""
					if in == inbound.InboundTypeOpenAIChat && out == outbound.OutboundTypeOpenAIChat {
						wantTier = "priority"
					}
					if got.ServiceTier != wantTier || got.Model != "public-a" || got.SystemFingerprint != "" {
						t.Fatalf("client tier/model/fingerprint = %q/%q/%q", got.ServiceTier, got.Model, got.SystemFingerprint)
					}
					if got == raw || raw.ID != "upstream_17" || raw.Created != 123 || raw.ServiceTier != "priority" ||
						ra.upstreamServiceTier != "priority" || ra.upstreamSystemFingerprint != "fp_original" {
						t.Fatal("client projection mutated audit evidence")
					}
					if out == outbound.OutboundTypeAnthropic && ra.upstreamEnvelope.ResponseID != raw.ID {
						t.Fatal("original Anthropic ID lost")
					}
					if stream {
						for _, id := range []string{"", "other_id", "upstream_17"} {
							next := ra.projectClientResponse(&model.InternalLLMResponse{ID: id, Created: 456})
							if got.ID != next.ID || got.Created != next.Created {
								t.Fatalf("envelope changed at %q: %q/%d", id, next.ID, next.Created)
							}
						}
					}
				})
			}
		}
	}
}

func TestClientEnvelopeNativeIDsAndTimestampFallback(t *testing.T) {
	for _, tc := range []struct {
		in   inbound.InboundType
		raw  string
		keep bool
	}{
		{inbound.InboundTypeOpenAIChat, "chatcmpl-native", true},
		{inbound.InboundTypeOpenAIChat, "chatcmpl_internal", false},
		{inbound.InboundTypeAnthropic, "msg_native", true},
		{inbound.InboundTypeAnthropic, "msg_moxia_local", false},
		{inbound.InboundTypeAnthropic, "msg_reply_guard", false},
		{inbound.InboundTypeOpenAIResponse, "opaque-native-cursor", true},
		{inbound.InboundTypeOpenAIResponse, "", false},
		{inbound.InboundTypeGemini, "native-g", true},
		{inbound.InboundTypeOpenAIEmbedding, "native-e", true},
	} {
		c, _ := refusalNewContext(t)
		out := outbound.Get(outbound.OutboundTypeOpenAIResponse)
		got := freezeClientEnvelope(c, tc.in, out, &model.InternalLLMResponse{ID: tc.raw})
		if (got.ID == tc.raw) != tc.keep || got.ID == "" || got.Created <= 0 {
			t.Fatalf("in %d, raw %q: %+v", tc.in, tc.raw, got)
		}
	}
	for _, out := range []outbound.OutboundType{outbound.OutboundTypeOpenAIChat, outbound.OutboundTypeCustomOpenAIChat} {
		for _, tier := range []string{"auto", "default", "flex", "scale", "priority"} {
			if got := clientServiceTier(inbound.InboundTypeOpenAIChat, outbound.Get(out), tier); got != tier {
				t.Errorf("lost chat tier %q: %q", tier, got)
			}
		}
		if got := clientServiceTier(inbound.InboundTypeOpenAIChat, outbound.Get(out), "internal-tier"); got != "" {
			t.Errorf("unexpected tier %q", got)
		}
	}
}

func TestClientEnvelopeNativeCursorVsChatDowngrade(t *testing.T) {
	first := newIdentityAttempt("public")
	first.inboundType = inbound.InboundTypeOpenAIResponse
	first.outAdapter = outbound.Get(outbound.OutboundTypeOpenAIResponse)
	previous := first.projectClientResponse(&model.InternalLLMResponse{ID: "cursor-first"}).ID
	next := newIdentityAttempt("public")
	next.inboundType, next.outAdapter = first.inboundType, first.outAdapter
	next.internalRequest.PreviousResponseID = &previous
	resp := next.projectClientResponse(&model.InternalLLMResponse{ID: "cursor-second"})
	if *next.internalRequest.PreviousResponseID != "cursor-first" || resp.ID != "cursor-second" {
		t.Fatal("native previous_response_id chain broke")
	}
	next.responsesDowngradedToChat = true
	next.resetResponseObservationForNewResponse()
	downgraded := next.projectClientResponse(&model.InternalLLMResponse{ID: "chatcmpl-fallback"})
	if !regexp.MustCompile("^resp_[0-9a-f]{48}$").MatchString(downgraded.ID) {
		t.Fatalf("Chat fallback exposed the wrong cursor: %q", downgraded.ID)
	}
}

func TestClientEnvelopeResponsesPreludeAcrossAttempts(t *testing.T) {
	c, rec := refusalNewContext(t)
	stream := true
	request := &relayRequest{
		c: c, inboundType: inbound.InboundTypeOpenAIResponse, requestModel: "public",
		internalRequest: &model.InternalLLMRequest{Model: "public", Stream: &stream},
	}
	var first clientEnvelope
	for i := 0; i < 2; i++ {
		// The per-attempt inbound adapter is fresh, but the gin request is shared.
		request.inAdapter = inbound.Get(request.inboundType)
		ra := &relayAttempt{relayRequest: request, outAdapter: outbound.Get(outbound.OutboundTypeOpenAIChat)}
		ra.resetResponseObservationForNewResponse()
		data, err := ra.streamPreludeData(context.Background(), ra.outAdapter)
		if err != nil || !strings.Contains(string(data), `"type":"response.created"`) {
			t.Fatalf("attempt %d: missing opener: %s (%v)", i, data, err)
		}
		got := freezeClientEnvelope(c, request.inboundType, ra.outAdapter, nil)
		if i == 0 {
			first = got
		}
		if got != first || !strings.Contains(string(data), first.ID) || first.Created <= 0 {
			t.Fatalf("attempt %d opener: %s, envelope: %+v", i, data, got)
		}
	}
	if !writeResponsesFailedSSE(c, "public", "api_error", "failed") {
		t.Fatal("missing terminal frame")
	}
	var failed responsesFailedEvent
	if err := json.Unmarshal([]byte(refusalSSE(t, rec.Body.String())[0].data), &failed); err != nil {
		t.Fatal(err)
	}
	if failed.Response.ID != first.ID || failed.Response.CreatedAt != first.Created {
		t.Fatalf("failed frame does not match response.created: %+v", failed)
	}
}

func TestGeminiStreamErrorFrames(t *testing.T) {
	for _, raw := range []string{"", "[DONE]", "not-json", `{"error":null}`, `{"error":{ }}`, `{"error":"text"}`,
		`{"candidates":[{"content":{"parts":[{"functionResponse":{"response":{"error":{"message":"data"}}}}]}}]}`} {
		if err := sniffGeminiStreamError([]byte(raw)); err != nil {
			t.Fatalf("normal frame %s misclassified: %v", raw, err)
		}
	}
	const failure = `{"error":{"code":503,"status":"UNAVAILABLE","message":"temporary fault"}}`
	for _, raw := range []string{failure, `[{"candidates":[]},` + failure + `]`} {
		var frame *upstreamStreamFrameError
		err := sniffGeminiStreamError([]byte("  " + raw + "\n"))
		if !errors.As(err, &frame) || frame.payload != raw || frame.diagnostic != "temporary fault" {
			t.Fatalf("lost diagnostic: %#v", frame)
		}
	}
	if isGeminiOutbound(outbound.Get(outbound.OutboundTypeOpenAIChat)) || !isGeminiOutbound(outbound.Get(outbound.OutboundTypeGemini)) {
		t.Fatal("Gemini check must follow the actual adapter")
	}
}

func TestGeminiStreamErrorCommitBoundary(t *testing.T) {
	const failure = "data: " + `{"error":{"code":503,"message":"private upstream detail"}}` + "\n\n"
	const content = "data: " + `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"visible"}]}}]}` + "\n\n"
	response := func(body string) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	for _, committed := range []bool{false, true} {
		c, rec := refusalNewContext(t)
		ra := newIdentityAttempt("public")
		ra.c, ra.inboundType = c, inbound.InboundTypeOpenAIChat
		data := failure
		if committed {
			data = content + failure
		}
		ctx := c.Request.Context()
		err := ra.handleStreamResponse(ctx, response(data), outbound.Get(outbound.OutboundTypeGemini))
		var frame *upstreamStreamFrameError
		if !errors.As(err, &frame) || committed != ra.wroteMeaningfulDownstream {
			t.Fatalf("committed=%v, got committed=%v err=%v", committed, ra.wroteMeaningfulDownstream, err)
		}
		if !committed {
			if rec.Body.Len() != 0 {
				t.Fatalf("uncommitted attempt wrote %q", rec.Body.String())
			}
			next := "data: " + chatChunk("replacement") + "\n\ndata: [DONE]\n\n"
			if err := ra.handleStreamResponse(ctx, response(next), outbound.Get(outbound.OutboundTypeOpenAIChat)); err != nil || !strings.Contains(rec.Body.String(), "replacement") {
				t.Fatalf("replacement stream: %s (%v)", rec.Body.String(), err)
			}
			continue
		}
		writeCommittedStreamFailure(ra, err)
		wire := rec.Body.String()
		if !strings.Contains(wire, "visible") || !strings.Contains(wire, `"error"`) ||
			strings.Contains(wire, "private upstream detail") || strings.Count(wire, "[DONE]") != 1 {
			t.Fatalf("bad committed terminal: %s", wire)
		}
	}
}

func TestLocalResponseEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		in      inbound.InboundType
		pattern string
	}{
		{inbound.InboundTypeOpenAIChat, "^chatcmpl-[a-zA-Z0-9]{29}$"},
		{inbound.InboundTypeAnthropic, "^msg_01[a-zA-Z0-9]{22}$"},
		{inbound.InboundTypeOpenAIResponse, "^resp_[0-9a-f]{48}$"},
	} {
		body := auditRefusalBody(tc.in, "public", "refused", time.Now())
		if !regexp.MustCompile(tc.pattern).MatchString(body["id"].(string)) {
			t.Errorf("bad refusal ID for %d: %v", tc.in, body["id"])
		}
	}
	for _, tc := range []struct {
		wire, key string
	}{
		{cursorEmptyProbeOpenAIChatStream("public"), "created"},
		{cursorEmptyProbeOpenAIResponsesStream("public"), "created_at"},
	} {
		frames := refusalSSE(t, tc.wire)
		if len(frames) != 3 {
			t.Fatalf("bad probe: %s", tc.wire)
		}
		var first map[string]any
		for _, f := range frames[:2] {
			body := refusalJSON(t, f.data)
			if tc.key == "created_at" {
				body = refusalObject(t, body["response"], "response")
			}
			if first == nil {
				first = body
			}
			if body["id"] != first["id"] || body[tc.key] != first[tc.key] || body[tc.key].(float64) <= 0 {
				t.Fatalf("inconsistent probe: %s", tc.wire)
			}
		}
	}
}
