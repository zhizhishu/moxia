package modeltest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound/gemini"
	"github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func TestProbeWireReasoningUsage(t *testing.T) {
	for _, decoder := range []struct {
		name   string
		decode func(context.Context, *http.Response) (*model.InternalLLMResponse, error)
	}{{"chat", (&openai.ChatOutbound{}).TransformResponse}, {"responses", (&openai.ResponseOutbound{}).TransformResponse}} {
		for _, field := range []string{"output_tokens_details", "completion_tokens_details"} {
			for _, tc := range []struct {
				name, details string
				count, audio  int
				present       bool
			}{
				{"missing", `{}`, 0, 0, false}, {"null", `{"reasoning_tokens":null}`, 0, 0, false}, {"zero", `{"reasoning_tokens":0}`, 0, 0, true},
				{"audio", `{"audio_tokens":19}`, 0, 19, false}, {"positive", `{"reasoning_tokens":822,"audio_tokens":19}`, 822, 19, true},
			} {
				t.Run(decoder.name+"/"+field+"/"+tc.name, func(t *testing.T) {
					body := fmt.Sprintf(`{"usage":{"%s":%s}}`, field, tc.details)
					if decoder.name == "responses" {
						// Responses decoding rejects a body with neither status nor output.
						body = fmt.Sprintf(`{"status":"completed","output":[],"usage":{"%s":%s}}`, field, tc.details)
					}
					resp, err := decoder.decode(context.Background(), &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))})
					if err != nil {
						t.Fatal(err)
					}
					usage := ProbeResponseFrom(resp).Usage
					if usage.ReasoningReported != tc.present || usage.Reasoning != tc.count {
						t.Errorf("wire %s: got count=%d reported=%v", body, usage.Reasoning, usage.ReasoningReported)
					}
					if tc.audio > 0 && (resp.Usage.CompletionTokensDetails == nil || int(resp.Usage.CompletionTokensDetails.AudioTokens) != tc.audio) {
						t.Errorf("audio count was not preserved: %+v", resp.Usage)
					}
				})
			}
		}
	}
}

func TestProbeGeminiWireReasoningUsage(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		want        int
		present     bool
	}{
		{"missing", "", 0, false}, {"zero", `,"thoughtsTokenCount":0`, 0, true}, {"positive", `,"thoughtsTokenCount":321`, 321, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":11` + tc.field + `}}`
			resp, err := (&gemini.MessagesOutbound{}).TransformResponse(context.Background(), &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))})
			if err != nil {
				t.Fatal(err)
			}
			usage := ProbeResponseFrom(resp).Usage
			if usage.ReasoningReported != tc.present || usage.Reasoning != tc.want || usage.Prompt != 7 || usage.Completion != 11 {
				t.Errorf("wire %s: got %+v", body, usage)
			}
		})
	}
}
