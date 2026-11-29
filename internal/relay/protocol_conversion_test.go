package relay

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	geminiInbound "github.com/zhizhishu/octopus/internal/transformer/inbound/gemini"
	transformerModel "github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestGeminiNativeRequestConvertsThroughOpenAIChannel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	var (
		mu       sync.Mutex
		gotPath  string
		gotAuth  string
		gotModel string
		gotText  string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body transformerModel.InternalLLMRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode upstream body: %v", err)
		}
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotModel = body.Model
		if len(body.Messages) > 0 && body.Messages[0].Content.Content != nil {
			gotText = *body.Messages[0].Content.Content
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-gemini-conversion",
			"object":"chat.completion",
			"created":123,
			"model":"upstream-openai",
			"choices":[{"index":0,"message":{"role":"assistant","content":"ok from openai"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}
		}`))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:    "openai-for-gemini-native",
		Type:    outbound.OutboundTypeOpenAIChat,
		Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{
			URL: upstream.URL,
		}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "openai-key"}},
		Model:        "upstream-openai",
		ModelMapping: map[string]string{"request-gemini": "upstream-openai"},
		Priority:     1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/request-gemini:generateContent", strings.NewReader(`{
		"contents":[{"role":"user","parts":[{"text":"ping gemini"}]}],
		"generationConfig":{"maxOutputTokens":16}
	}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(geminiInbound.WithRequestOptions(req.Context(), "request-gemini", false))
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	Handler(inbound.InboundTypeGemini, c)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected gemini native request to succeed, got %d body %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	path, auth, modelName, text := gotPath, gotAuth, gotModel, gotText
	mu.Unlock()
	if path != "/v1/chat/completions" {
		t.Fatalf("expected OpenAI chat path, got %q", path)
	}
	if auth != "Bearer openai-key" {
		t.Fatalf("unexpected auth: %q", auth)
	}
	if modelName != "upstream-openai" {
		t.Fatalf("expected upstream model rewrite, got %q", modelName)
	}
	if text != "ping gemini" {
		t.Fatalf("expected Gemini text converted to OpenAI message, got %q", text)
	}

	var geminiResp transformerModel.GeminiGenerateContentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &geminiResp); err != nil {
		t.Fatalf("unmarshal gemini response: %v", err)
	}
	if len(geminiResp.Candidates) != 1 || geminiResp.Candidates[0].Content == nil || len(geminiResp.Candidates[0].Content.Parts) != 1 {
		t.Fatalf("unexpected gemini response candidates: %+v", geminiResp.Candidates)
	}
	if geminiResp.Candidates[0].Content.Parts[0].Text != "ok from openai" {
		t.Fatalf("unexpected gemini response text: %q", geminiResp.Candidates[0].Content.Parts[0].Text)
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	if len(logs) == 0 {
		t.Fatalf("expected relay log")
	}
	if logs[0].RequestModelName != "request-gemini" || logs[0].ActualModelName != "upstream-openai" {
		t.Fatalf("unexpected log models: request=%q actual=%q", logs[0].RequestModelName, logs[0].ActualModelName)
	}
	if logs[0].InputTokens != 4 || logs[0].OutputTokens != 3 {
		t.Fatalf("unexpected log usage: input=%d output=%d", logs[0].InputTokens, logs[0].OutputTokens)
	}
	if logs[0].RequestEndpoint != "gemini_generate_content" || logs[0].RequestPath != "/v1beta/models/request-gemini:generateContent" {
		t.Fatalf("unexpected log endpoint: endpoint=%q path=%q", logs[0].RequestEndpoint, logs[0].RequestPath)
	}
}

func TestCustomOpenAIChatChannelUsesConfiguredEndpointPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const chatBody = `{"model":"request-model","messages":[{"role":"user","content":"ping"}]}`
	const chatReply = `{"id":"chatcmpl-custom","object":"chat.completion","created":123,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`
	for _, tc := range []struct {
		name, basePath, embeddingOverride string
		channelType                      outbound.OutboundType
		inboundType                      inbound.InboundType
		inboundPath, body, reply          string
		wantPath, wantQuery               string
	}{
		{
			name: "custom_chat", basePath: "/api/coding%2Fpaas/v4?mode=a%2Fb&mode=c+d",
			channelType: outbound.OutboundTypeCustomOpenAIChat, inboundType: inbound.InboundTypeOpenAIChat,
			inboundPath: "/v1/chat/completions", body: chatBody, reply: chatReply,
			wantPath: "/api/coding%2Fpaas/v4", wantQuery: "mode=a%2Fb&mode=c+d",
		},
		{
			name: "custom_embedding_override", basePath: "/chat-only", embeddingOverride: "/vector%20index?mode=embed%2Fv2",
			channelType: outbound.OutboundTypeCustomOpenAIChat, inboundType: inbound.InboundTypeOpenAIEmbedding,
			inboundPath: "/v1/embeddings", body: `{"model":"request-model","input":"ping"}`,
			reply:    `{"object":"list","model":"upstream-model","data":[{"object":"embedding","index":0,"embedding":[0.5]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`,
			wantPath: "/vector%20index", wantQuery: "mode=embed%2Fv2",
		},
		{
			name: "ordinary_chat", basePath: "/api",
			channelType: outbound.OutboundTypeOpenAIChat, inboundType: inbound.InboundTypeOpenAIChat,
			inboundPath: "/v1/chat/completions", body: chatBody, reply: chatReply,
			wantPath: "/api/v1/chat/completions",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayErrorDB(t)
			const key = "sk-selected-path-fixture"
			var mu sync.Mutex
			var hits int
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				hits++
				mu.Unlock()
				if r.Method != http.MethodPost || r.URL.EscapedPath() != tc.wantPath || r.URL.RawQuery != tc.wantQuery {
					t.Errorf("upstream target = %s %s, want POST path %q query %q", r.Method, r.RequestURI, tc.wantPath, tc.wantQuery)
				}
				raw := checkOutboundBearer(t, r, key)
				var body struct{ Model string }
				if err := json.Unmarshal(raw, &body); err != nil || body.Model != "upstream-model" {
					t.Errorf("upstream model = %q, want upstream-model (decode error: %v)", body.Model, err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.reply))
			}))
			t.Cleanup(upstream.Close)

			channel := createPathTestChannel(t, ctx, tc.name, tc.channelType, upstream.URL+tc.basePath, "upstream-model", func(ch *dbmodel.Channel) {
				ch.Keys[0].ChannelKey = key
				ch.ModelMapping = map[string]string{"request-model": "upstream-model"}
				if tc.channelType == outbound.OutboundTypeCustomOpenAIChat {
					ch.OpenAIChatPath = "/chat/completions"
				}
				if tc.embeddingOverride != "" {
					ch.Capabilities = []string{dbmodel.CapabilityEmbeddings}
					ch.OpenAIEmbeddingsPath = upstream.URL + tc.embeddingOverride
				}
			})
			var sinceLogID int64
			if latest, lerr := op.RelayLogList(ctx, nil, nil, 1, 1, nil); lerr == nil && len(latest) > 0 {
				sinceLogID = latest[0].ID
			}
			rec, c := newPathTestGin(http.MethodPost, tc.inboundPath, tc.body)
			c.Request.Header.Set("Authorization", "Bearer sk-downstream-fixture")
			c.Request.Header.Set("X-Api-Key", "sk-downstream-fixture")
			c.Request.Header.Set("X-Goog-Api-Key", "sk-downstream-fixture")
			Handler(tc.inboundType, c)
			if rec.Code != http.StatusOK {
				t.Fatalf("relay returned %d: %s", rec.Code, rec.Body.String())
			}
			mu.Lock()
			gotHits := hits
			mu.Unlock()
			if gotHits != 1 {
				t.Fatalf("upstream calls = %d, want 1", gotHits)
			}
			// The relay test database is shared process-wide (db.InitDB binds the first
			// sqlite file once), so audit rows from sibling tests — even sibling subtests
			// reusing channel id 1 — are visible here. Snapshot the newest log id before
			// the request and only inspect rows written by this subtest.
			logs, err := op.RelayLogList(ctx, nil, nil, 1, 200, nil)
			if err != nil {
				t.Fatalf("list relay logs: %v", err)
			}
			var fresh []dbmodel.RelayLog
			for _, entry := range logs {
				if entry.ID > sinceLogID {
					fresh = append(fresh, entry)
				}
			}
			if len(fresh) != 1 {
				t.Fatalf("expected exactly one new audit log for this subtest, got %d", len(fresh))
			}
			if len(fresh[0].Attempts) != 1 {
				t.Fatalf("expected exactly one audited attempt in the new log, got %d", len(fresh[0].Attempts))
			}
			if attempt := fresh[0].Attempts[0]; attempt.ChannelID != channel.ID || attempt.UpstreamPath != tc.wantPath {
				t.Fatalf("audited attempt = %+v, want channel %d path %q", attempt, channel.ID, tc.wantPath)
			}
		})
	}
}

// checkOutboundBearer inspects the headers and the exact body the fake upstream received.
func checkOutboundBearer(t *testing.T, r *http.Request, key string) []byte {
	t.Helper()
	if !slices.Equal(r.Header.Values("Authorization"), []string{"Bearer " + key}) {
		t.Error("upstream must receive exactly one Authorization value for the selected key")
	}
	for _, name := range []string{"X-Api-Key", "X-Goog-Api-Key", "Proxy-Authorization"} {
		if len(r.Header.Values(name)) != 0 {
			t.Errorf("unexpected upstream credential header %s", name)
		}
	}
	if r.URL.Query().Has("key") {
		t.Error("unexpected upstream query credential")
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read upstream body: %v", err)
	}
	if strings.Contains(string(raw), key) || strings.Contains(string(raw), "sk-downstream-fixture") {
		t.Error("credential appeared in upstream body")
	}
	return raw
}

func TestOpenAIResponsesFallsBackToChatForCompatibleUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	const key = "cpa-key"

	var (
		mu        sync.Mutex
		paths     []string
		gotModel  string
		gotPrompt string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := checkOutboundBearer(t, r, key)
		mu.Lock()
		paths = append(paths, r.RequestURI)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/responses":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"responses endpoint is not supported by this compatible upstream","code":"invalid_request_error"}}`))
			return
		case "/v1/chat/completions":
			var body transformerModel.InternalLLMRequest
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("decode chat fallback body: %v", err)
			}
			mu.Lock()
			gotModel = body.Model
			if len(body.Messages) > 0 && body.Messages[0].Content.Content != nil {
				gotPrompt = *body.Messages[0].Content.Content
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{
				"id":"chatcmpl-cpa-fallback",
				"object":"chat.completion",
				"created":123,
				"model":"gpt-5.5",
				"choices":[{"index":0,"message":{"role":"assistant","content":"ok from cpa chat fallback"},"finish_reason":"stop"}],
				"usage":{"prompt_tokens":5,"completion_tokens":4,"total_tokens":9}
			}`))
			return
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"unexpected path"}}`))
			return
		}
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:         "GPT-CPA",
		Type:         outbound.OutboundTypeOpenAIResponse,
		Enabled:      true,
		Cloak:        dbmodel.ChannelCloak{Mode: "never"},
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: key}},
		Model:        "gpt-5.5",
		ModelMapping: map[string]string{"request-gpt": "gpt-5.5"},
		Priority:     1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model":"request-gpt",
		"input":"ping cpa"
	}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	Handler(inbound.InboundTypeOpenAIResponse, c)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected responses request to succeed via chat fallback, got %d body %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	modelName, prompt := gotModel, gotPrompt
	mu.Unlock()
	if !slices.Equal(gotPaths, []string{"/v1/responses", "/v1/chat/completions"}) {
		t.Fatalf("expected responses then chat fallback paths, got %#v", gotPaths)
	}
	if modelName != "gpt-5.5" {
		t.Fatalf("expected upstream model rewrite, got %q", modelName)
	}
	if prompt != "ping cpa" {
		t.Fatalf("expected prompt converted from Responses input, got %q", prompt)
	}
	if !strings.Contains(rec.Body.String(), `"object":"response"`) || !strings.Contains(rec.Body.String(), "ok from cpa chat fallback") {
		t.Fatalf("expected responses-shaped body from chat fallback, got %s", rec.Body.String())
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	if len(logs) == 0 {
		t.Fatalf("expected relay log")
	}
	if logs[0].RequestEndpoint != "responses" || logs[0].RequestPath != "/v1/responses" {
		t.Fatalf("unexpected log endpoint: endpoint=%q path=%q", logs[0].RequestEndpoint, logs[0].RequestPath)
	}
	if logs[0].RequestModelName != "request-gpt" || logs[0].ActualModelName != "gpt-5.5" {
		t.Fatalf("unexpected log models: request=%q actual=%q", logs[0].RequestModelName, logs[0].ActualModelName)
	}
	if len(logs[0].Attempts) != 1 || logs[0].Attempts[0].UpstreamPath != "/v1/responses -> /v1/chat/completions" {
		t.Fatalf("expected audited upstream path to include responses rejection and chat fallback, attempts=%+v", logs[0].Attempts)
	}
}

func TestOpenAIResponsesFallsBackToChatForCompatibleUpstream503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	var (
		mu       sync.Mutex
		paths    []string
		gotTools int
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/responses":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream responses proxy unavailable","code":"service_unavailable"}}`))
			return
		case "/v1/chat/completions":
			var body transformerModel.InternalLLMRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode chat fallback body: %v", err)
			}
			mu.Lock()
			gotTools = len(body.Tools)
			mu.Unlock()
			_, _ = w.Write([]byte(`{
				"id":"chatcmpl-cpa-fallback-503",
				"object":"chat.completion",
				"created":123,
				"model":"gpt-5.5",
				"choices":[{"index":0,"message":{"role":"assistant","content":"ok from 503 chat fallback"},"finish_reason":"stop"}],
				"usage":{"prompt_tokens":5,"completion_tokens":4,"total_tokens":9}
			}`))
			return
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"unexpected path"}}`))
			return
		}
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:         "muyuan-like-response",
		Type:         outbound.OutboundTypeOpenAIResponse,
		Enabled:      true,
		Cloak:        dbmodel.ChannelCloak{Mode: "never"},
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "cpa-key"}},
		Model:        "gpt-5.5",
		ModelMapping: map[string]string{"request-gpt-503": "gpt-5.5"},
		Priority:     1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model":"request-gpt-503",
		"input":"ping cpa",
		"tools":[{"type":"function","name":"exec_command","description":"run command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}}],
		"tool_choice":"auto"
	}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	Handler(inbound.InboundTypeOpenAIResponse, c)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected responses request to succeed via chat fallback after 503, got %d body %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	tools := gotTools
	mu.Unlock()
	if strings.Join(gotPaths, ",") != "/v1/responses,/v1/chat/completions" {
		t.Fatalf("expected responses then chat fallback paths, got %#v", gotPaths)
	}
	if tools != 1 {
		t.Fatalf("expected function tools preserved in chat fallback, got %d", tools)
	}
	if !strings.Contains(rec.Body.String(), `"object":"response"`) || !strings.Contains(rec.Body.String(), "ok from 503 chat fallback") {
		t.Fatalf("expected responses-shaped body from 503 chat fallback, got %s", rec.Body.String())
	}
}

func TestOpenAIResponsesChatFallbackSynthesizesDoneOnUpstreamEOF(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"message":"Insufficient account balance","type":"bad_response_status_code","code":"bad_response_status_code"}}`))
			return
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl_eof\",\"object\":\"chat.completion.chunk\",\"created\":123,\"model\":\"gpt-5.5\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl_eof\",\"object\":\"chat.completion.chunk\",\"created\":123,\"model\":\"gpt-5.5\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
			return
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:         "muyuan-like-eof",
		Type:         outbound.OutboundTypeOpenAIResponse,
		Enabled:      true,
		Cloak:        dbmodel.ChannelCloak{Mode: "never"},
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "cpa-key"}},
		Model:        "gpt-5.5",
		ModelMapping: map[string]string{"request-gpt-eof": "gpt-5.5"},
		Priority:     1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model":"request-gpt-eof",
		"input":"ping cpa",
		"stream":true
	}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	Handler(inbound.InboundTypeOpenAIResponse, c)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected streamed fallback request to succeed, got %d body %s", rec.Code, rec.Body.String())
	}
	got := rec.Body.String()
	if created := strings.Index(got, `"type":"response.created"`); created < 0 {
		t.Fatalf("expected prelude response.created before slow chat fallback chunks, got %s", got)
	} else if delta := strings.Index(got, `"type":"response.output_text.delta"`); delta < 0 || created > delta {
		t.Fatalf("expected response.created before output delta, got %s", got)
	}
	if !strings.Contains(got, `"type":"response.completed"`) || !strings.HasSuffix(got, "data: [DONE]\n\n") {
		t.Fatalf("expected synthesized response.completed and DONE after upstream EOF, got %s", got)
	}
	if !strings.Contains(got, `"input_tokens_details":{"cached_tokens":0`) {
		t.Fatalf("expected synthesized usage to include cached_tokens=0 for Codex parser, got %s", got)
	}
	if !strings.Contains(got, `"output_tokens_details":{"reasoning_tokens":0`) {
		t.Fatalf("expected synthesized usage to include reasoning_tokens=0 for Codex parser, got %s", got)
	}
}

func TestAnthropicMessagesViaOpenAIChatSynthesizesStopOnUpstreamEOF(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected upstream path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl_anthropic_eof\",\"object\":\"chat.completion.chunk\",\"created\":123,\"model\":\"gpt-5.5\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl_anthropic_eof\",\"object\":\"chat.completion.chunk\",\"created\":123,\"model\":\"gpt-5.5\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:         "openai-chat-for-anthropic-eof",
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "openai-key"}},
		Model:        "gpt-5.5",
		ModelMapping: map[string]string{"request-claude-eof": "gpt-5.5"},
		Priority:     1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{
		"model":"request-claude-eof",
		"max_tokens":16,
		"stream":true,
		"messages":[{"role":"user","content":"ping"}]
	}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	Handler(inbound.InboundTypeAnthropic, c)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected anthropic converted stream to succeed, got %d body %s", rec.Code, rec.Body.String())
	}
	got := rec.Body.String()
	for _, want := range []string{`"text":"ok"`, "event:message_delta", `"stop_reason":"end_turn"`, "event:message_stop"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected synthesized anthropic stream to contain %q, got %s", want, got)
		}
	}
	if strings.Contains(got, "data: [DONE]") {
		t.Fatalf("anthropic messages stream should finish with message_stop, not OpenAI [DONE], got %s", got)
	}
}

func TestOpenAIResponsesStreamLogsChatStyleUsageAliases(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected upstream path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_alias\",\"object\":\"response\",\"model\":\"glm-upstream\",\"status\":\"in_progress\",\"output\":[]}}\n\n"))
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n"))
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_alias\",\"object\":\"response\",\"model\":\"glm-upstream\",\"status\":\"completed\",\"output\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":3,\"total_tokens\":14,\"prompt_tokens_details\":{\"cached_tokens\":4}}}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name:         "responses-compatible-alias-usage",
		Type:         outbound.OutboundTypeOpenAIResponse,
		Enabled:      true,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "responses-key"}},
		Model:        "glm-upstream",
		ModelMapping: map[string]string{"request-glm-responses": "glm-upstream"},
		Priority:     1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model":"request-glm-responses",
		"input":"ping",
		"stream":true
	}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")

	Handler(inbound.InboundTypeOpenAIResponse, c)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected streamed responses request to succeed, got %d body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"response.completed"`) || !strings.Contains(rec.Body.String(), `"cached_tokens":4`) {
		t.Fatalf("expected response.completed with cache usage, got %s", rec.Body.String())
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	if len(logs) == 0 {
		t.Fatalf("expected relay log")
	}
	if logs[0].InputTokens != 11 || logs[0].OutputTokens != 3 || logs[0].CacheHitTokens != 4 || logs[0].CacheInputTokens != 11 {
		t.Fatalf("unexpected logged usage: input=%d output=%d cache_hit=%d cache_input=%d", logs[0].InputTokens, logs[0].OutputTokens, logs[0].CacheHitTokens, logs[0].CacheInputTokens)
	}
}

func TestOpenAIResponsesFallbackRequiresEndpointCompatibilitySignal(t *testing.T) {
	ra := newResponsesFallbackAttempt(&transformerModel.InternalLLMRequest{
		Messages: []transformerModel.Message{{
			Role:    "user",
			Content: transformerModel.MessageContent{Content: strPtr("ping")},
		}},
	})

	if ra.shouldFallbackOpenAIResponsesToChat(http.StatusBadRequest, newUpstreamError(http.StatusBadRequest, []byte(`{
		"error":{"message":"Invalid schema for text.format","code":"invalid_request_error"}
	}`))) {
		t.Fatalf("native responses client errors must not fallback to chat")
	}
	if ra.shouldFallbackOpenAIResponsesToChat(http.StatusNotFound, newUpstreamError(http.StatusNotFound, []byte(`{
		"error":{"message":"model gpt-5.5 was not found","code":"model_not_found"}
	}`))) {
		t.Fatalf("native responses model-not-found errors must not fallback to chat")
	}
	if !ra.shouldFallbackOpenAIResponsesToChat(http.StatusBadRequest, newUpstreamError(http.StatusBadRequest, []byte(`{
		"error":{"message":"responses endpoint is not supported by this compatible upstream","code":"invalid_request_error"}
	}`))) {
		t.Fatalf("explicit responses endpoint unsupported errors should fallback to chat")
	}
	if !ra.shouldFallbackOpenAIResponsesToChat(http.StatusNotFound, newUpstreamError(http.StatusNotFound, []byte(`404 page not found`))) {
		t.Fatalf("plain route 404 from compatible proxies should fallback to chat")
	}
	if !ra.shouldFallbackOpenAIResponsesToChat(http.StatusServiceUnavailable, newUpstreamError(http.StatusServiceUnavailable, []byte(`{
		"error":{"message":"upstream responses proxy unavailable","code":"service_unavailable"}
	}`))) {
		t.Fatalf("compatible responses proxy 503 should fallback to chat")
	}
	if !ra.shouldFallbackOpenAIResponsesToChat(http.StatusForbidden, newUpstreamError(http.StatusForbidden, []byte(`{
		"error":{"message":"Insufficient account balance","type":"bad_response_status_code","code":"bad_response_status_code"}
	}`))) {
		t.Fatalf("compatible responses proxy 403 bad_response_status_code should fallback to chat")
	}
	if ra.shouldFallbackOpenAIResponsesToChat(http.StatusForbidden, newUpstreamError(http.StatusForbidden, []byte(`{
		"error":{"message":"Invalid API key","code":"invalid_api_key"}
	}`))) {
		t.Fatalf("auth 403 must not fallback to chat")
	}
}

func TestOpenAIResponsesFallbackRejectsNonTextInputs(t *testing.T) {
	unsupported := newUpstreamError(http.StatusBadRequest, []byte(`{
		"error":{"message":"responses endpoint is not supported by this compatible upstream"}
	}`))

	imageAttempt := newResponsesFallbackAttempt(&transformerModel.InternalLLMRequest{
		Messages: []transformerModel.Message{{
			Role: "user",
			Content: transformerModel.MessageContent{MultipleContent: []transformerModel.MessageContentPart{{
				Type:     "image_url",
				ImageURL: &transformerModel.ImageURL{URL: "https://example.test/image.png"},
			}}},
		}},
	})
	if imageAttempt.shouldFallbackOpenAIResponsesToChat(http.StatusBadRequest, unsupported) {
		t.Fatalf("responses requests with image input must not fallback to chat")
	}

	audioAttempt := newResponsesFallbackAttempt(&transformerModel.InternalLLMRequest{
		Modalities: []string{"audio"},
		Messages: []transformerModel.Message{{
			Role:    "user",
			Content: transformerModel.MessageContent{Content: strPtr("ping")},
		}},
	})
	if audioAttempt.shouldFallbackOpenAIResponsesToChat(http.StatusBadRequest, unsupported) {
		t.Fatalf("responses requests with audio modality must not fallback to chat")
	}

	toolAttempt := newResponsesFallbackAttempt(&transformerModel.InternalLLMRequest{
		Messages: []transformerModel.Message{{
			Role:    "user",
			Content: transformerModel.MessageContent{Content: strPtr("draw")},
		}},
		Tools: []transformerModel.Tool{{Type: "image_generation", ImageGeneration: &transformerModel.ImageGeneration{}}},
	})
	if toolAttempt.shouldFallbackOpenAIResponsesToChat(http.StatusBadRequest, unsupported) {
		t.Fatalf("responses requests with non-function tools must not fallback to chat")
	}
}

// newResponsesFallbackAttempt builds an attempt against a PLAIN, non-codex
// (cloak=never) responses-compatible upstream — the only kind for which the
// responses→chat fallback is valid. Codex-cloaked upstreams are covered by
// newCodexResponsesFallbackAttempt and must never fall back.
func newResponsesFallbackAttempt(req *transformerModel.InternalLLMRequest) *relayAttempt {
	return &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: req,
		},
		channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse, Cloak: dbmodel.ChannelCloak{Mode: "never"}},
	}
}

// newCodexResponsesFallbackAttempt builds an attempt against a codex-cloaked
// responses upstream (auto cloak). Such an upstream only speaks the Responses
// protocol and 403s on /v1/chat/completions, so the fallback must never fire.
func newCodexResponsesFallbackAttempt(req *transformerModel.InternalLLMRequest) *relayAttempt {
	return &relayAttempt{
		relayRequest: &relayRequest{
			inboundType:     inbound.InboundTypeOpenAIResponse,
			internalRequest: req,
		},
		channel: &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse, Cloak: dbmodel.ChannelCloak{Mode: "auto"}},
	}
}

// TestOpenAIResponsesCodexChannelNeverFallsBackToChat locks in the A1 guard: a
// codex-cloaked responses upstream must NOT downgrade to /v1/chat/completions for
// ANY error that would trip the fallback on a plain proxy — because real codex
// endpoints reject chat with 403 "codex clients may only use the OpenAI Responses
// protocol at /v1/responses". The balancer should fail over instead.
func TestOpenAIResponsesCodexChannelNeverFallsBackToChat(t *testing.T) {
	ra := newCodexResponsesFallbackAttempt(&transformerModel.InternalLLMRequest{
		Messages: []transformerModel.Message{{
			Role:    "user",
			Content: transformerModel.MessageContent{Content: strPtr("ping")},
		}},
	})

	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"explicit endpoint unsupported", http.StatusBadRequest, `{"error":{"message":"responses endpoint is not supported by this compatible upstream","code":"invalid_request_error"}}`},
		{"plain route 404", http.StatusNotFound, `404 page not found`},
		{"transient 503", http.StatusServiceUnavailable, `{"error":{"message":"upstream responses proxy unavailable","code":"service_unavailable"}}`},
		{"proxy-compat 403", http.StatusForbidden, `{"error":{"message":"Insufficient account balance","type":"bad_response_status_code","code":"bad_response_status_code"}}`},
	}
	for _, tc := range cases {
		if ra.shouldFallbackOpenAIResponsesToChat(tc.status, newUpstreamError(tc.status, []byte(tc.body))) {
			t.Fatalf("codex responses channel must not fall back to chat for %s (status %d)", tc.name, tc.status)
		}
	}
}

func strPtr(value string) *string {
	return &value
}
