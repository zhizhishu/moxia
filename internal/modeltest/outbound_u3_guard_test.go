package modeltest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/modelverify/numberdist"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestU3DirectRunnerAndFixedProbeKeepTheirKeyPolicy(t *testing.T) {
	ctx := setupModelTestDB(t)
	const (
		firstKey  = "u3-fake-key-first"
		secondKey = "u3-fake-key-second"
		model     = "upstream-model"
		prompt    = "Reply OK."
		path      = "/gateway/pinned%2Fchat?route=a%2Fb&route=c"
	)
	type capture struct {
		auth string
		body []byte
	}
	var (
		mu       sync.Mutex
		received []capture
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.RequestURI != path {
			t.Errorf("upstream request = %s %s, want POST %s", r.Method, r.RequestURI, path)
		}
		if r.Header.Get("X-Api-Key") != "" || r.Header.Get("X-Goog-Api-Key") != "" {
			t.Error("upstream received an extra credential header")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read outbound body: %v", err)
		}
		if bytes.Contains(body, []byte(firstKey)) || bytes.Contains(body, []byte(secondKey)) {
			t.Error("credential leaked into the outbound payload")
		}
		var payload struct {
			Model       string  `json:"model"`
			Temperature float64 `json:"temperature"`
			Stream      bool    `json:"stream"`
			Messages    []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("decode outbound body: %v", err)
		}
		if payload.Model != model || payload.Temperature != 0.25 || payload.Stream ||
			len(payload.Messages) != 1 || payload.Messages[0].Content != prompt {
			t.Errorf("unexpected outbound payload: %s", body)
		}
		auth := r.Header.Get("Authorization")
		mu.Lock()
		received = append(received, capture{auth: auth, body: body})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if auth == "Bearer "+firstKey {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"u3 fixture upstream throttled"}}`)
			return
		}
		_, _ = io.WriteString(w, customDerivedChatFixture(model))
	}))
	t.Cleanup(upstream.Close)

	override := `{"temperature":0.25}`
	channel := dbmodel.Channel{
		Type:                  outbound.OutboundTypeCustomOpenAIChat,
		Enabled:               true,
		BaseUrls:              []dbmodel.BaseUrl{{URL: upstream.URL + path}},
		DisableCircuitBreaker: true,
		Keys: []dbmodel.ChannelKey{
			{ID: 101, Enabled: true, ChannelKey: firstKey},
			{ID: 102, Enabled: true, ChannelKey: secondKey},
		},
		ModelMapping:  map[string]string{model: "must-not-remap"},
		ParamOverride: &override,
	}
	noStream := false
	runner := &modelRunner{request: dbmodel.ModelTestRequest{
		Endpoint: "openai_chat", Prompt: prompt, Stream: &noStream,
	}}
	var observations []numberdist.Conditions
	ctx = WithProbeConditionsObserver(ctx, func(c numberdist.Conditions) {
		observations = append(observations, c)
	})
	if !runner.tryChannel(ctx, &channel, model, true) || !runner.result.Success {
		t.Fatalf("independent runner did not recover on its next key: %+v", runner.result)
	}
	if len(runner.result.Attempts) != 2 || runner.result.Attempts[0].Status != dbmodel.AttemptFailed ||
		runner.result.Attempts[1].Status != dbmodel.AttemptSuccess ||
		runner.result.StatusCode != http.StatusOK || runner.result.ResponsePreview != "OK" {
		t.Fatalf("unexpected runner attempts: %+v", runner.result.Attempts)
	}
	sender, err := NewProbeSender(channel, model, "openai_chat")
	if err != nil {
		t.Fatal(err)
	}
	sender.stream = &noStream
	_, err = sender.Ask(ctx, modelverify.Ask{Prompt: prompt})
	var upstreamErr *modelverify.UpstreamStatusError
	if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusTooManyRequests ||
		!strings.Contains(err.Error(), "u3 fixture upstream throttled") {
		t.Fatalf("fixed probe lost HTTP status or diagnostic: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	gotAuth := make([]string, 0, len(received))
	for _, hit := range received {
		gotAuth = append(gotAuth, hit.auth)
	}
	wantAuth := []string{"Bearer " + firstKey, "Bearer " + secondKey, "Bearer " + firstKey}
	if !reflect.DeepEqual(gotAuth, wantAuth) {
		t.Fatalf("upstream auth sequence = %v, want %v", gotAuth, wantAuth)
	}
	if !bytes.Equal(received[0].body, received[1].body) || !bytes.Equal(received[0].body, received[2].body) {
		t.Fatal("same prompt and channel produced different payloads across attempts")
	}
	if len(observations) != len(received) {
		t.Fatalf("condition observations = %d, want %d", len(observations), len(received))
	}
	for i, observation := range observations {
		if observation.Temperature == nil || *observation.Temperature != 0.25 ||
			observation.Stream == nil || *observation.Stream {
			t.Errorf("observation %d did not match the final outbound body: %+v", i, observation)
		}
	}
}

func TestU3CircuitProbeSeparatesPreparationFromUpstreamFailure(t *testing.T) {
	ctx := setupModelTestDB(t)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":{"message":"fixture bad gateway"}}`)
	}))
	t.Cleanup(upstream.Close)

	channel := circuitProbeChatChannel(upstream.URL+"/bad%zz", []dbmodel.ChannelKey{
		{ID: 101, Enabled: true, ChannelKey: "u3-fake-breaker-key"},
	})
	const endpoint = "openai_chat"
	local := RunCircuitProbe(ctx, channel, 101, "upstream-model", endpoint, "")
	if local.Outcome != CircuitProbeOutcomeSkipped || local.Reason != "probe never left the gateway" ||
		local.Attributable || local.StatusCode != 0 || hits.Load() != 0 {
		t.Fatalf("local build failure: hits=%d, result=%+v", hits.Load(), local)
	}
	channel.BaseUrls[0].URL = upstream.URL
	remote := RunCircuitProbe(ctx, channel, 101, "upstream-model", endpoint, "")
	if remote.Outcome != CircuitProbeOutcomeUpstreamError || !remote.Attributable ||
		remote.StatusCode != http.StatusBadGateway || hits.Load() != 1 {
		t.Fatalf("upstream failure: hits=%d, result=%+v", hits.Load(), remote)
	}
}

func TestU3FixedEmbeddingProbeUsesChannelProxyAndEmbeddingAdapter(t *testing.T) {
	ctx := setupModelTestDB(t)
	const (
		key    = "u3-fake-embedding-key"
		model  = "embedding-model"
		prompt = "local embedding fixture"
	)
	var directHits, proxyHits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(origin.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		if r.Method != http.MethodPost || r.URL.String() != origin.URL+"/v1/embeddings" {
			t.Errorf("proxy received %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer "+key ||
			r.Header.Get("Originator") != "" || r.Header.Get("Anthropic-Beta") != "" {
			t.Error("embedding request has incorrect auth or chat-protocol headers")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode embedding request: %v", err)
		}
		if !reflect.DeepEqual(body, map[string]any{"model": model, "input": prompt}) {
			t.Errorf("unexpected embedding payload: %#v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, customDerivedEmbeddingFixture(model))
	}))
	t.Cleanup(proxy.Close)
	proxyURL := proxy.URL
	channel := dbmodel.Channel{
		Type:         outbound.OutboundTypeOpenAIResponse,
		Enabled:      true,
		Cloak:        dbmodel.ChannelCloak{Mode: "always"},
		Capabilities: []string{dbmodel.CapabilityEmbeddings},
		BaseUrls:     []dbmodel.BaseUrl{{URL: origin.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: key}},
		Proxy:        true,
		ChannelProxy: &proxyURL,
	}
	sender, err := NewProbeSender(channel, model, embeddingTestEndpointName)
	if err != nil {
		t.Fatal(err)
	}
	result, err := sender.Ask(ctx, modelverify.Ask{Prompt: prompt})
	if err != nil || result.DeclaredModel != "m" || directHits.Load() != 0 || proxyHits.Load() != 1 {
		t.Fatalf("embedding probe: result=%+v err=%v direct=%d proxy=%d",
			result, err, directHits.Load(), proxyHits.Load())
	}
}
