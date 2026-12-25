package authropic

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/transformer/model"
)

func contractTestRequest(version string, mutate func(*model.InternalLLMRequest)) *model.InternalLLMRequest {
	req := &model.InternalLLMRequest{
		Model:        "claude-opus-5-5",
		MaxTokens:    int64Ptr(32),
		Messages:     []model.Message{{Role: "user", Content: model.MessageContent{Content: strPtr("hi")}}},
		RawAPIFormat: model.APIFormatAnthropicMessage,
	}
	if version != "" {
		req.TransformOptions.AnthropicVersion = version
	}
	if mutate != nil {
		mutate(req)
	}
	return req
}

func TestMessagesContractStrictRejectsSamplingDefaultsLocally(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		req  func(*model.InternalLLMRequest)
	}{
		{"temperature_default", `{"model":"claude-opus-5-5","max_tokens":32,"temperature":1,"messages":[{"role":"user","content":"hi"}]}`, func(r *model.InternalLLMRequest) {
			v := 1.0
			r.Temperature = &v
		}},
		{"top_p_default", `{"model":"claude-opus-5-5","max_tokens":32,"top_p":1,"messages":[{"role":"user","content":"hi"}]}`, func(r *model.InternalLLMRequest) {
			v := 1.0
			r.TopP = &v
		}},
		{"top_k_default", `{"model":"claude-opus-5-5","max_tokens":32,"top_k":0,"messages":[{"role":"user","content":"hi"}]}`, func(r *model.InternalLLMRequest) {
			v := int64(0)
			r.TopK = &v
		}},
		{"raw_field_present_null", `{"model":"claude-opus-5-5","max_tokens":32,"temperature":null,"messages":[{"role":"user","content":"hi"}]}`, func(r *model.InternalLLMRequest) {}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := contractTestRequest("2026-10-21", tc.req)
			req.RawRequest = []byte(tc.raw)
			_, err := (&MessageOutbound{}).TransformRequest(context.Background(), req, "https://upstream.example", "key")
			var clientErr *model.ClientRequestError
			if !errors.As(err, &clientErr) || clientErr.StatusCode != 400 {
				t.Fatalf("expected local 400 ClientRequestError, got %v", err)
			}
			if clientErr.Code != "unsupported_sampling_parameter" {
				t.Fatalf("code=%q", clientErr.Code)
			}
		})
	}
}

func TestMessagesContractLegacyKeepsSamplingAndNewVersionIsNotDowngraded(t *testing.T) {
	t.Run("legacy_keeps_sampling", func(t *testing.T) {
		temp := 0.5
		req := contractTestRequest("2023-06-01", func(r *model.InternalLLMRequest) { r.Temperature = &temp })
		req.RawRequest = []byte(`{"model":"claude-opus-5-5","max_tokens":32,"temperature":0.5,"messages":[{"role":"user","content":"hi"}]}`)
		httpReq, err := (&MessageOutbound{}).TransformRequest(context.Background(), req, "https://upstream.example", "key")
		if err != nil {
			t.Fatalf("legacy contract must stay compatible: %v", err)
		}
		if got := httpReq.Header.Get("Anthropic-Version"); got != "2023-06-01" {
			t.Fatalf("legacy version=%q", got)
		}
		body, _ := io.ReadAll(httpReq.Body)
		if !strings.Contains(string(body), `"temperature":0.5`) {
			t.Fatalf("legacy sampling field was dropped: %s", body)
		}
	})

	t.Run("new_version_without_sampling_not_downgraded", func(t *testing.T) {
		req := contractTestRequest("2026-10-21", nil)
		req.RawRequest = []byte(`{"model":"claude-opus-5-5","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`)
		httpReq, err := (&MessageOutbound{}).TransformRequest(context.Background(), req, "https://upstream.example", "key")
		if err != nil {
			t.Fatalf("clean new-contract request failed: %v", err)
		}
		if got := httpReq.Header.Get("Anthropic-Version"); got != "2026-10-21" {
			t.Fatalf("new contract version downgraded to %q", got)
		}
	})
}
