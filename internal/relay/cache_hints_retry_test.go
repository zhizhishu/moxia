package relay

import (
	"context"
	"encoding/json"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	llmmodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	openaiOutbound "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func TestPromptCacheKeyBoundaryRepro(t *testing.T) {
	const name, official = "gpt-test", "https://api.openai.com/v1"
	fresh := func() *llmmodel.InternalLLMRequest {
		return &llmmodel.InternalLLMRequest{Model: name, Messages: []llmmodel.Message{{Role: "user", Content: textMessageContent("stable prefix")}}}
	}
	// Serialize real Chat bodies without dispatching them. The projection is
	// local to this pass; switching channels also restores the client baseline.
	bodyKey := func(t *testing.T, req *llmmodel.InternalLLMRequest, url string) string {
		t.Helper()
		pass := captureOutboundWireFields(req)
		wire, err := (&openaiOutbound.ChatOutbound{}).TransformRequest(context.Background(), req, url, "")
		pass.restore(req)
		if err != nil {
			t.Fatal(err)
		}
		defer wire.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(wire.Body).Decode(&body); err != nil || body["model"] != name {
			t.Fatal("invalid Chat request body")
		}
		value, present := body["prompt_cache_key"]
		if !present {
			return ""
		}
		key, ok := value.(string)
		if !ok || key == "" {
			t.Fatal("invalid prompt_cache_key on wire")
		}
		return key
	}

	t.Run("namespace", func(t *testing.T) {
		key := func(user, api int, model string) string {
			return deriveOpenAIAutoPromptCacheKey(fresh(), user, api, 0, model, "")
		}
		a := key(7, 11, name)
		if a == "" || a != key(7, 12, name) || a == key(8, 11, name) || key(0, 11, name) == key(0, 12, name) || a == key(7, 11, "other") {
			t.Fatal("expected user scope, API key fallback and model isolation")
		}
	})
	t.Run("profile", func(t *testing.T) {
		req := fresh()
		base := captureAttemptBase(req)
		apply := func(profile int) string {
			base.restore(req, name)
			applyOpenAIAutoPromptCacheKey(req, outbound.OutboundTypeOpenAIChat, 7, 11, profile, name, true)
			return bodyKey(t, req, official)
		}
		first := apply(0)
		if first == "" || apply(0) != first {
			t.Fatal("same profile retry must keep a stable key")
		}
		want := deriveOpenAIAutoPromptCacheKey(fresh(), 7, 11, 2, name, "")
		if want == "" || want == first || apply(2) != want {
			t.Fatal("retry did not use the new fingerprint profile's prompt cache key")
		}
	})
	t.Run("explicit", func(t *testing.T) {
		client := "client-key"
		ctrl := fresh()
		ctrl.PromptCacheKey = &client
		if bodyKey(t, ctrl, official) != client {
			t.Fatal("direct official request lost the client key")
		}
		for _, auto := range []bool{false, true} {
			req := fresh()
			req.PromptCacheKey = &client
			base := captureAttemptBase(req)
			applyOpenAIAutoPromptCacheKey(req, outbound.OutboundTypeOpenAIChat, 7, 11, 0, name, auto)
			if bodyKey(t, req, "https://upstream.example/v1") != "" {
				t.Fatal("third-party Chat must still omit the key")
			}
			base.restore(req, name)
			if req.PromptCacheKey != &client {
				t.Errorf("auto=%t: failover did not restore the client key", auto)
			}
			applyOpenAIAutoPromptCacheKey(req, outbound.OutboundTypeOpenAIChat, 7, 11, 0, name, auto)
			if bodyKey(t, req, official) != client {
				t.Errorf("auto=%t: third-party Chat projection erased the client's original prompt cache key on retry", auto)
			}
		}
	})
	t.Run("wire projection", func(t *testing.T) {
		ra, _, _ := newObservationTestAttempt(t, false)
		ra.internalRequest, ra.requestModel = fresh(), name
		client := "client-key"
		ra.internalRequest.PromptCacheKey = &client
		ra.channel = &dbmodel.Channel{
			Type:     outbound.OutboundTypeOpenAIChat,
			Cloak:    dbmodel.ChannelCloak{Shape: "codex"},
			BaseUrls: []dbmodel.BaseUrl{{URL: "https://upstream.example/v1"}},
		}
		prepared, err := ra.prepareOutboundAttempt(context.Background(), &openaiOutbound.ChatOutbound{}, &outboundRetryOptions{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer prepared.request.Body.Close()
		if prepared.request.Header.Get("Session-Id") != "" || prepared.request.Header.Get("X-Codex-Turn-Metadata") != "" {
			t.Fatal("omitted Chat key leaked into Codex session headers")
		}
		if ra.internalRequest.PromptCacheKey != &client {
			t.Fatal("projection lost the key for same-attempt retries")
		}
	})
	t.Run("codex fallback", func(t *testing.T) {
		req := fresh()
		req.ClientMetadata = json.RawMessage(`{"client":"keep"}`)
		base := captureAttemptBase(req)
		// Codex can also recover a session key from generated window metadata.
		req.ClientMetadata = ensureCodexClientMetadata(req.ClientMetadata, "first-hop", "test-installation")
		base.restore(req, name)
		if codexSessionIDFromRequest(req) != "" || string(req.ClientMetadata) != `{"client":"keep"}` {
			t.Fatal("a synthesized first-hop session survived in client metadata")
		}
	})
}
