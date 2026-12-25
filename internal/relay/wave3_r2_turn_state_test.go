package relay

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func wave3R2MessageText(msg transformerModel.Message) string {
	var b strings.Builder
	if msg.Content.Content != nil {
		b.WriteString(*msg.Content.Content)
	}
	for _, part := range msg.Content.MultipleContent {
		if part.Text != nil {
			b.WriteString(*part.Text)
		}
	}
	return b.String()
}

func wave3R2SSEResponseID(t *testing.T, wire string) string {
	t.Helper()
	for _, line := range strings.Split(wire, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") || strings.Contains(line, "[DONE]") {
			continue
		}
		var envelope struct {
			ID       string `json:"id"`
			Response *struct {
				ID string `json:"id"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &envelope) != nil {
			continue
		}
		if id := strings.TrimSpace(envelope.ID); id != "" {
			return id
		}
		if envelope.Response != nil {
			if id := strings.TrimSpace(envelope.Response.ID); id != "" {
				return id
			}
		}
	}
	t.Fatalf("no response id in SSE wire: %s", wire)
	return ""
}

func wave3R2TruncatedChatUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(codexTurnStateHeader, "opaque-old-truncated")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl_r2_trunc\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-5.5\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"partial\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl_r2_trunc\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-5.5\",\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":500,\"total_tokens\":1500}}\n\n")
	}))
}

func TestWave3R2SerialTruncatedStreamDoesNotPublishHistoryButBillsUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-serial-trunc"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := wave3R2TruncatedChatUpstream(t)
	t.Cleanup(upstream.Close)
	channel := createPathTestChannel(t, ctx, "wave3-r2-serial-trunc", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	keyID := reloaded.Keys[0].ID

	headers := map[string]string{
		"Session-Id":            "wave3-r2-trunc-session",
		"X-Codex-Turn-Metadata": `{"turn_id":"turn-trunc","session_id":"wave3-r2-trunc-session"}`,
	}
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","stream":true,"input":"hi"}`, headers, key.ID, user.ID)
	wire := rec.Body.String()
	if !strings.Contains(wire, `"type":"response.failed"`) || strings.Contains(wire, `"type":"response.completed"`) {
		t.Fatalf("truncated stream must end in a failure terminal, got %s", wire)
	}
	responseID := wave3R2SSEResponseID(t, wire)
	if _, ok := responsesSessionOwner(responseID); ok {
		t.Fatalf("truncated stream published session owner for %s", responseID)
	}
	if _, ok := responsesSessionTranscript(responseID, key.ID, user.ID); ok {
		t.Fatalf("truncated stream published half transcript for %s", responseID)
	}
	codexTurnStateStore.Lock()
	turnStates := len(codexTurnStateStore.items)
	codexTurnStateStore.Unlock()
	if turnStates != 0 {
		t.Fatalf("truncated stream committed %d turn-state entries", turnStates)
	}

	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	const wantCost = 1000*10e-6 + 500*20e-6
	if charged := 100 - afterUser.Balance; math.Abs(charged-wantCost) > 1e-9 {
		t.Fatalf("user charged=%v want delivered authoritative usage %v", charged, wantCost)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; got.ID != keyID || math.Abs(got.TotalCost-wantCost) > 1e-9 {
		t.Fatalf("channel key cost=%v want %v (key=%+v)", got.TotalCost, wantCost, got)
	}
}

func TestWave3R2SerialSuccessfulStreamStillRecordsTranscript(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-serial-ok"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl_r2_ok\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-5.5\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"done\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl_r2_ok\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-5.5\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-r2-serial-ok", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)

	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","stream":true,"input":"hi"}`, nil, key.ID, user.ID)
	wire := rec.Body.String()
	if !strings.Contains(wire, `"type":"response.completed"`) {
		t.Fatalf("successful stream missing terminal: %s", wire)
	}
	responseID := wave3R2SSEResponseID(t, wire)
	if _, ok := responsesSessionOwner(responseID); !ok {
		t.Fatalf("successful stream did not record session owner for %s", responseID)
	}
	history, ok := responsesSessionTranscript(responseID, key.ID, user.ID)
	if !ok || len(history) == 0 || !strings.Contains(wave3R2MessageText(history[len(history)-1]), "done") {
		t.Fatalf("successful stream transcript missing assistant content: ok=%v history=%+v", ok, history)
	}
}

func TestWave3R2ResponsesChatFallbackSuccessRecordsChatTranscript(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-fallback-ok"

	var (
		mu    sync.Mutex
		paths []string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/v1/responses":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"responses endpoint is not supported by this compatible upstream","code":"invalid_request_error"}}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chatcmpl_r2_fallback","object":"chat.completion","created":123,"model":"gpt-5.5","choices":[{"index":0,"message":{"role":"assistant","content":"ok from chat fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":4,"total_tokens":9}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-r2-fallback-ok", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
		ch.ModelMapping = map[string]string{modelName: modelName}
	})

	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","input":"ping fallback"}`, nil, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode fallback body: %v (%s)", err, rec.Body.String())
	}
	if strings.TrimSpace(body.ID) == "" {
		t.Fatalf("fallback body missing response id: %s", rec.Body.String())
	}
	if _, ok := responsesSessionOwner(body.ID); !ok {
		t.Fatalf("successful downgrade did not record session owner for %s", body.ID)
	}
	history, ok := responsesSessionTranscript(body.ID, key.ID, user.ID)
	if !ok || len(history) == 0 || !strings.Contains(wave3R2MessageText(history[len(history)-1]), "ok from chat fallback") {
		t.Fatalf("successful downgrade lost chat transcript: ok=%v history=%+v", ok, history)
	}
	mu.Lock()
	gotPaths := append([]string(nil), paths...)
	mu.Unlock()
	if len(gotPaths) != 2 || gotPaths[0] != "/v1/responses" || gotPaths[1] != "/v1/chat/completions" {
		t.Fatalf("unexpected upstream paths: %#v", gotPaths)
	}
}

func TestWave3R2ResponsesChatFallbackDoesNotCommitOldTurnState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-fallback-turn"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set(codexTurnStateHeader, "opaque-old-responses-state")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"responses endpoint is not supported by this compatible upstream","code":"invalid_request_error"}}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chatcmpl_r2_fallback_turn","object":"chat.completion","created":123,"model":"gpt-5.5","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-r2-fallback-turn", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
		ch.ModelMapping = map[string]string{modelName: modelName}
	})

	headers := map[string]string{
		"Session-Id":            "wave3-r2-fallback-session",
		"X-Codex-Turn-Metadata": `{"turn_id":"turn-fallback","session_id":"wave3-r2-fallback-session"}`,
	}
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"`+modelName+`","input":"ping fallback turn"}`, headers, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback status=%d body=%s", rec.Code, rec.Body.String())
	}
	codexTurnStateStore.Lock()
	turnStates := len(codexTurnStateStore.items)
	codexTurnStateStore.Unlock()
	if turnStates != 0 {
		t.Fatalf("downgraded success committed old Responses turn-state entries=%d", turnStates)
	}
}
