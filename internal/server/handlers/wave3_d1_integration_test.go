package handlers

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/server/router"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

type wave3IntegrationEnv struct {
	ctx    context.Context
	engine *gin.Engine
	key    dbmodel.APIKey
	user   dbmodel.User
}

func newWave3IntegrationEnv(t *testing.T) *wave3IntegrationEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "wave3_integration.db"), false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	ctx := context.Background()
	t.Cleanup(func() { _ = db.Close() })
	if err := op.SettingSetString(dbmodel.SettingKeyRelayInterventionEnabled, "false"); err != nil {
		t.Fatalf("disable intervention: %v", err)
	}
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "wave3-integration-user",
		Password: "wave3-integration-password",
		Role:     dbmodel.UserRoleUser,
		Status:   dbmodel.UserStatusActive,
		Balance:  100,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	key := dbmodel.APIKey{UserID: user.ID, Name: "wave3-integration-key", APIKey: "sk-moxia-wave3-integration", Enabled: true}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	engine := gin.New()
	RegisterRoutes()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatalf("register production routes: %v", err)
	}
	return &wave3IntegrationEnv{ctx: ctx, engine: engine, key: key, user: user}
}

func (e *wave3IntegrationEnv) createChannel(t *testing.T, name string, channelType outbound.OutboundType, upstreamURL, modelName string, mutate func(*dbmodel.Channel)) dbmodel.Channel {
	t.Helper()
	channel := dbmodel.Channel{
		Name:     name,
		Type:     channelType,
		Enabled:  true,
		Model:    modelName,
		Priority: 1,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstreamURL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "sk-wave3-channel"}},
	}
	if mutate != nil {
		mutate(&channel)
	}
	if err := op.ChannelCreate(&channel, e.ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return channel
}

func (e *wave3IntegrationEnv) post(path, body, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	e.engine.ServeHTTP(rec, req)
	return rec
}

func wave3IntegrationJSONReply(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_wave3","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"completed","output":[{"id":"msg_wave3","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"`+text+`"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
	}
}

type wave3CapturedRequest struct {
	body   []byte
	header http.Header
}

func newWave3CaptureUpstream(t *testing.T, reply http.HandlerFunc) (*httptest.Server, func() []wave3CapturedRequest) {
	t.Helper()
	var mu sync.Mutex
	var shots []wave3CapturedRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		shots = append(shots, wave3CapturedRequest{body: body, header: r.Header.Clone()})
		mu.Unlock()
		reply(w, r)
	}))
	t.Cleanup(server.Close)
	return server, func() []wave3CapturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]wave3CapturedRequest(nil), shots...)
	}
}

func TestWave3ProductionAuthAndPureCompactionTriggerHTTP(t *testing.T) {
	env := newWave3IntegrationEnv(t)
	upstream, captured := newWave3CaptureUpstream(t, wave3IntegrationJSONReply("ok"))
	env.createChannel(t, "wave3-pure-trigger", outbound.OutboundTypeOpenAIResponse, upstream.URL, "wave3-pure-trigger-model", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})

	// Real production auth middleware: no key / bad key rejected, valid key allowed.
	body := `{"model":"wave3-pure-trigger-model","stream":false,"input":[{"type":"compaction_trigger"}]}`
	if rec := env.post("/v1/responses", body, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := env.post("/v1/responses", body, "Bearer sk-not-a-real-key"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad auth status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec := env.post("/v1/responses", body, "Bearer "+env.key.APIKey)
	if rec.Code != http.StatusOK {
		t.Fatalf("pure trigger status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := captured()
	if len(shots) != 1 {
		t.Fatalf("pure trigger upstream calls=%d, want 1", len(shots))
	}
	var sent struct {
		Messages []any            `json:"messages"`
		Input    []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(shots[0].body, &sent); err != nil {
		t.Fatalf("decode upstream body: %v body=%s", err, shots[0].body)
	}
	if len(sent.Messages) != 0 {
		t.Fatalf("pure trigger must not fabricate messages: %#v", sent.Messages)
	}
	if len(sent.Input) != 1 || stringAny(sent.Input[0]["type"]) != "compaction_trigger" {
		t.Fatalf("pure trigger input drifted: %s", shots[0].body)
	}

	// Pure trigger + top-level instructions must stay on the Responses protocol
	// and preserve both the trigger input and instructions.
	withInstructions := `{"model":"wave3-pure-trigger-model","stream":false,"instructions":"be terse","input":[{"type":"compaction_trigger"}]}`
	rec = env.post("/v1/responses", withInstructions, "Bearer "+env.key.APIKey)
	if rec.Code != http.StatusOK {
		t.Fatalf("pure trigger + instructions status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots = captured()
	if len(shots) != 2 {
		t.Fatalf("pure trigger + instructions upstream calls=%d, want 2", len(shots))
	}
	var instructed struct {
		Instructions string           `json:"instructions"`
		Messages     []any            `json:"messages"`
		Input        []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(shots[1].body, &instructed); err != nil {
		t.Fatalf("decode instructed body: %v body=%s", err, shots[1].body)
	}
	if instructed.Instructions != "be terse" || len(instructed.Messages) != 0 ||
		len(instructed.Input) != 1 || stringAny(instructed.Input[0]["type"]) != "compaction_trigger" {
		t.Fatalf("pure trigger + instructions drifted: %s", shots[1].body)
	}

	for _, bad := range []string{
		`{"model":"wave3-pure-trigger-model","input":[]}`,
		`{"model":"wave3-pure-trigger-model","input":[{"type":"unknown_item"}]}`,
		`{"input":[{"type":"compaction_trigger"}]}`,
	} {
		before := len(captured())
		rec := env.post("/v1/responses", bad, "Bearer "+env.key.APIKey)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %s status=%d body=%s", bad, rec.Code, rec.Body.String())
		}
		if got := len(captured()); got != before {
			t.Fatalf("invalid body %s dispatched upstream: before=%d after=%d", bad, before, got)
		}
	}
}

func TestWave3ProductionCompactRouteNonBillingAndV2Billing(t *testing.T) {
	env := newWave3IntegrationEnv(t)
	const modelName = "wave3-billing-model"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 5, Output: 40})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })
	if err := op.RelayLogClear(env.ctx, nil); err != nil {
		t.Fatalf("clear relay logs: %v", err)
	}
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/compact") {
			_, _ = io.WriteString(w, `{"id":"resp_compact_billing","usage":{"input_tokens":1000,"output_tokens":500,"total_tokens":1500}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"resp_v2_billing","object":"response","created_at":1,"model":"`+modelName+`","status":"completed","output":[{"id":"cmp_v2","type":"compaction","encrypted_content":"gAAAAbilling"},{"id":"msg_v2","type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1000,"output_tokens":500,"total_tokens":1500}}`)
	}))
	t.Cleanup(upstream.Close)
	env.createChannel(t, "wave3-billing", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})

	before, err := op.UserGet(env.user.ID)
	if err != nil {
		t.Fatalf("load user before V2 request: %v", err)
	}
	rec := env.post("/v1/responses", `{"model":"`+modelName+`","stream":false,"input":[{"type":"compaction_trigger"}]}`, "Bearer "+env.key.APIKey)
	if rec.Code != http.StatusOK {
		t.Fatalf("V2 compaction trigger status=%d body=%s", rec.Code, rec.Body.String())
	}
	afterV2, err := op.UserGet(env.user.ID)
	if err != nil {
		t.Fatalf("load user after V2 request: %v", err)
	}
	logs, err := op.RelayLogList(env.ctx, nil, nil, 1, 10, nil)
	if err != nil || len(logs) != 1 {
		t.Fatalf("V2 relay log missing/duplicated: err=%v len=%d", err, len(logs))
	}
	v2Log := logs[0]
	if v2Log.InputTokens != 1000 || v2Log.OutputTokens != 500 || v2Log.Cost <= 0 {
		t.Fatalf("ordinary V2 request must meter usage once, got input=%d output=%d cost=%f", v2Log.InputTokens, v2Log.OutputTokens, v2Log.Cost)
	}
	if charged := before.Balance - afterV2.Balance; math.Abs(charged-v2Log.Cost) > 1e-9 {
		t.Fatalf("ordinary V2 request must charge exactly its logged cost once: charged=%v cost=%v", charged, v2Log.Cost)
	}

	beforeCompact := afterV2
	rec = env.post("/v1/responses/compact", `{"model":"`+modelName+`","input":[{"role":"user","content":"compact"}]}`, "Bearer "+env.key.APIKey)
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit compact status=%d body=%s", rec.Code, rec.Body.String())
	}
	afterCompact, err := op.UserGet(env.user.ID)
	if err != nil {
		t.Fatalf("load user after compact: %v", err)
	}
	if math.Abs(afterCompact.Balance-beforeCompact.Balance) > 1e-12 {
		t.Fatalf("explicit compact NonBilling must not debit balance: before=%v after=%v", beforeCompact.Balance, afterCompact.Balance)
	}
	logs, err = op.RelayLogList(env.ctx, nil, nil, 1, 10, nil)
	if err != nil || len(logs) != 2 {
		t.Fatalf("compact relay log missing: err=%v len=%d", err, len(logs))
	}
	var compactLog *dbmodel.RelayLog
	for i := range logs {
		if logs[i].RequestEndpoint == "responses_compact" {
			compactLog = &logs[i]
		}
	}
	if compactLog == nil {
		t.Fatalf("compact relay log not found: %#v", logs)
	}
	if compactLog.InputTokens != 0 || compactLog.OutputTokens != 0 || compactLog.Cost != 0 {
		t.Fatalf("explicit compact NonBilling must not meter usage: input=%d output=%d cost=%f", compactLog.InputTokens, compactLog.OutputTokens, compactLog.Cost)
	}
}

func TestWave3ProductionPureTriggerUnsupportedAndInstructionsZeroDispatch(t *testing.T) {
	env := newWave3IntegrationEnv(t)
	upstream, captured := newWave3CaptureUpstream(t, wave3IntegrationJSONReply("empty"))
	env.createChannel(t, "wave3-pure-trigger-chat", outbound.OutboundTypeOpenAIChat, upstream.URL, "wave3-chat-model", nil)
	rec := env.post("/v1/responses", `{"model":"wave3-chat-model","stream":false,"input":[{"type":"compaction_trigger"}]}`, "Bearer "+env.key.APIKey)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported candidate status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "compaction_trigger") {
		t.Fatalf("unsupported candidate must explain compaction_trigger unsupported: %s", rec.Body.String())
	}
	// With instructions the immutable trigger identity must still prevent Chat
	// dispatch instead of being reclassified as an ordinary chat request.
	rec = env.post("/v1/responses", `{"model":"wave3-chat-model","stream":false,"instructions":"be terse","input":[{"type":"compaction_trigger"}]}`, "Bearer "+env.key.APIKey)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported candidate + instructions status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(captured()) != 0 {
		t.Fatalf("unsupported candidate dispatched upstream %d times", len(captured()))
	}
}

func TestWave3ProductionPureTriggerAuditBlockedZeroDispatch(t *testing.T) {
	env := newWave3IntegrationEnv(t)
	upstream, captured := newWave3CaptureUpstream(t, wave3IntegrationJSONReply("ok"))
	env.createChannel(t, "wave3-pure-audit", outbound.OutboundTypeOpenAIResponse, upstream.URL, "wave3-pure-audit-model", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, `{"enabled":true,"scope":"global","rules":[{"id":"wave3-block","name":"wave3-block","enabled":true,"literals":["compaction_trigger"],"action":"block","threshold":0.8}]}`); err != nil {
		t.Fatalf("set request audit: %v", err)
	}
	rec := env.post("/v1/responses", `{"model":"wave3-pure-audit-model","stream":false,"input":[{"type":"compaction_trigger"}]}`, "Bearer "+env.key.APIKey)
	if rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), "content_filter") && !strings.Contains(rec.Body.String(), "blocked") {
		t.Fatalf("audit block should not look like a normal success: %d %s", rec.Code, rec.Body.String())
	}
	if len(captured()) != 0 {
		t.Fatalf("audit-blocked pure trigger dispatched upstream %d times", len(captured()))
	}
}

func stringAny(value any) string {
	text, _ := value.(string)
	return text
}
