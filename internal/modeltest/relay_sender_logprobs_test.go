package modeltest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestDriftOptionalSamplingRequest(t *testing.T) {
	zero, maxTokens := 0.0, 17
	for _, tc := range []struct {
		endpoint string
		out      outbound.OutboundType
		topK     bool
	}{
		{"openai_chat", outbound.OutboundTypeOpenAIChat, true},
		{"custom", outbound.OutboundTypeCustomOpenAIChat, true},
		{"openai_chat", outbound.OutboundTypeAnthropic, false},
		{"openai_responses", outbound.OutboundTypeOpenAIResponse, false},
		{"anthropic_messages", outbound.OutboundTypeAnthropic, false},
		{"gemini_generate_content", outbound.OutboundTypeGemini, false},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			in, err := relayInboundFor(tc.endpoint)
			if err != nil {
				t.Fatal(err)
			}
			s := &RelaySender{channel: dbmodel.Channel{Type: tc.out}, requestModel: "fixture", inboundType: in}
			if DriftLogprobsProtocolSupported(tc.out, tc.endpoint) != tc.topK {
				t.Fatal("plan and sender must agree")
			}
			bodyOf := func(ask modelverify.Ask) map[string]any {
				t.Helper()
				spec, err := s.buildRelayRequest(ask)
				if err != nil {
					t.Fatal(err)
				}
				var body map[string]any
				if err := json.Unmarshal(spec.body, &body); err != nil {
					t.Fatal(err)
				}
				return body
			}
			ask := modelverify.Ask{Prompt: "fixture", MaxTokens: &maxTokens}
			base := bodyOf(ask)
			ask.Temperature, ask.WantTopLogprobs = &zero, 5
			with := bodyOf(ask)
			if tc.topK {
				if with["logprobs"] != true || with["top_logprobs"] != float64(5) {
					t.Fatalf("missing top-k: %v", with)
				}
				delete(with, "logprobs")
				delete(with, "top_logprobs")
			}
			cfg := with
			if in == inbound.InboundTypeGemini {
				cfg = with["generationConfig"].(map[string]any)
			}
			if v, ok := cfg["temperature"]; !ok || v != float64(0) {
				t.Fatal("zero temperature omitted or misplaced")
			}
			delete(cfg, "temperature")
			if in == inbound.InboundTypeAnthropic {
				if with["max_tokens"] != float64(maxTokens) {
					t.Fatal("explicit drift budget lost")
				}
				with["max_tokens"] = base["max_tokens"]
			}
			if !reflect.DeepEqual(base, with) {
				t.Fatalf("non-sampling fields changed: base=%v with=%v", base, with)
			}
			for _, k := range []int{-1, 6} {
				ask.WantTopLogprobs = k
				if _, err := s.buildRelayRequest(ask); err == nil {
					t.Fatalf("accepted invalid top-k %d", k)
				}
			}
		})
	}
}

func TestDriftCaptureUnavailableIsNotZero(t *testing.T) {
	s := &RelaySender{inboundType: inbound.InboundTypeOpenAIChat, channel: dbmodel.Channel{Type: outbound.OutboundTypeOpenAIChat}}
	mk := func(raw string) *transformermodel.InternalLLMResponse {
		t.Helper()
		var r transformermodel.InternalLLMResponse
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		return &r
	}
	for _, tc := range []struct {
		raw, want string
	}{
		{`{}`, "not_returned"},
		{`{"choices":[{"message":{"content":"ok"},"logprobs":null}]}`, "not_returned"},
		{`{"choices":[{"logprobs":{"content":[]}}]}`, "not_returned"},
		{`{"choices":[{"logprobs":{"content":[{"token":"A","logprob":-0.1}]}}]}`, "not_returned"},
		{`{"choices":[{"logprobs":{"content":[{"token":"A","top_logprobs":[{"token":"A","logprob":-0.1}]}]}}]}`, "invalid"},
		{`{"choices":[{"logprobs":{"content":[{"token":"A","logprob":-0.1,"top_logprobs":[{"token":"A"}]}]}}]}`, "invalid"},
		{`{"choices":[{"logprobs":{"content":[{"token":"A","logprob":-0.1,"top_logprobs":[{"token":"A","logprob":0.1}]}]}}]}`, "invalid"},
		{`{"choices":[{"logprobs":{"content":[{"token":"A","logprob":-0.1,"top_logprobs":[{"token":"A","logprob":-0.1},{"token":"B","logprob":-0.1}]}]}}]}`, "invalid"},
		{`{"choices":[{"logprobs":{"content":[{"token":"A","logprob":-0.1,"top_logprobs":[{"token":"A","logprob":-0.1}]},{"token":"B","logprob":-0.1}]}}]}`, "invalid"},
		{`{"choices":[{"message":{"content":"A"},"logprobs":{"content":[{"token":"A","logprob":-0.5,"top_logprobs":[{"token":"A","logprob":-0.5},{"token":"B","logprob":-2}]}]}}]}`, "captured"},
	} {
		parsed := mk(tc.raw)
		got := s.samplingResponse(modelverify.Ask{WantTopLogprobs: 2}, parsed, nil)
		if got.LogprobsStatus != tc.want {
			t.Fatalf("status %q for %s; want %q", got.LogprobsStatus, tc.raw, tc.want)
		}
		if tc.want == "captured" {
			if got.Content != "A" || len(got.TopLogprobs) != 1 || len(got.TopLogprobs[0].Top) != 2 || got.TopLogprobs[0].Top[1].Logprob != -2 {
				t.Fatalf("unexpected capture: %+v", got)
			}
		} else if got.TopLogprobs != nil {
			t.Fatal("unavailable data must not become a numeric value")
		}
		off := s.samplingResponse(modelverify.Ask{}, parsed, nil)
		if off.LogprobsStatus != "" || off.TopLogprobs != nil {
			t.Fatal("unsolicited logprobs were captured")
		}
	}
	for _, tc := range []struct {
		code int
		msg  string
		want string
	}{
		{400, "Unsupported parameter: top_logprobs", "unsupported_upstream"},
		{422, "this model does not support logprobs", "unsupported_upstream"},
		{400, "model not found", "not_returned"},
		{500, "unsupported logprobs", "not_returned"},
	} {
		err := &modelverify.UpstreamStatusError{Status: tc.code, Err: errors.New(tc.msg)}
		got := s.samplingResponse(modelverify.Ask{WantTopLogprobs: 1}, nil, err)
		if got.LogprobsStatus != tc.want || got.TopLogprobs != nil {
			t.Fatalf("refusal: %+v", got)
		}
	}
	s.channel.Type = outbound.OutboundTypeGemini
	if got := s.samplingResponse(modelverify.Ask{WantTopLogprobs: 1}, nil, nil); got.LogprobsStatus != "unsupported_protocol" {
		t.Fatalf("unsupported protocol: %+v", got)
	}
}

func TestDriftDoesNotRepeatRejectedSamplingRequest(t *testing.T) {
	zero := 0.0
	for _, k := range []int{0, 5} {
		ask := modelverify.Ask{Prompt: "fixture", Temperature: &zero, WantTopLogprobs: k}
		s := &RelaySender{requestModel: "glm-4.5", inboundType: inbound.InboundTypeOpenAIChat, channel: dbmodel.Channel{Type: outbound.OutboundTypeOpenAIChat}}
		calls := 0
		status, _, err := s.sendWithRelayHandler(context.Background(), ask, func(c *gin.Context) *transformermodel.InternalLLMResponse {
			calls++
			var body map[string]any
			b, e := io.ReadAll(c.Request.Body)
			if e != nil || json.Unmarshal(b, &body) != nil || body["reasoning_effort"] != "none" || body["temperature"] != float64(0) {
				t.Fatalf("invalid synthetic request: %s", b)
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported reasoning_effort or logprobs"})
			return nil
		})
		if calls != 1 || status != 400 || err == nil || s.LastThinkingOffRejected() {
			t.Fatalf("k=%d calls=%d status=%d err=%v", k, calls, status, err)
		}
	}
}
