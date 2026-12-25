package relay

import (
	"context"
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
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	inboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	outboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func wave3ResponsesRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/v1/responses", middleware.APIKeyAuth(), func(c *gin.Context) {
		Handler(inbound.InboundTypeOpenAIResponse, c)
	})
	return router
}

func wave3Post(t *testing.T, router *gin.Engine, secret, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func wave3ResponsesJSONReply(text string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_wave3","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"completed","output":[{"id":"msg_wave3","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":`+mustJSONQuote(text)+`}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
	}
}

func TestWave3PureCompactionTriggerHTTPAndValidation(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	key, _ := seedRelayTestPrincipal(t)
	upstream := newProdWireUpstream(t, wave3ResponsesJSONReply("ok"))
	createPathTestChannel(t, ctx, "wave3-pure-trigger", outbound.OutboundTypeOpenAIResponse, upstream.baseURL(), "wave3-pure-trigger-model", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	router := wave3ResponsesRouter()

	body := `{"model":"wave3-pure-trigger-model","stream":false,"input":[{"type":"compaction_trigger"}]}`
	rec := wave3Post(t, router, key.APIKey, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("pure trigger status=%d body=%s", rec.Code, rec.Body.String())
	}
	shots := upstream.captured()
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

	badBodies := []string{
		`{"model":"wave3-pure-trigger-model","input":[]}`,
		`{"model":"wave3-pure-trigger-model","input":[{"type":"unknown_item"}]}`,
		`{"input":[{"type":"compaction_trigger"}]}`,
	}
	for _, bad := range badBodies {
		before := len(upstream.captured())
		rec := wave3Post(t, router, key.APIKey, bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid body %s status=%d body=%s", bad, rec.Code, rec.Body.String())
		}
		if got := len(upstream.captured()); got != before {
			t.Fatalf("invalid body %s dispatched upstream: before=%d after=%d", bad, before, got)
		}
	}
}

func TestWave3V2CompactionBillingVsExplicitCompactNonBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatalf("clear relay logs: %v", err)
	}
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-billing-model"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 5, Output: 40})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/compact") {
			_, _ = io.WriteString(w, `{"id":"resp_compact_billing","usage":{"input_tokens":1000,"output_tokens":500,"total_tokens":1500}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"resp_v2_billing","object":"response","created_at":1,"model":"`+modelName+`","status":"completed","output":[{"id":"cmp_v2","type":"compaction","encrypted_content":"gAAAAbilling"},{"id":"msg_v2","type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1000,"output_tokens":500,"total_tokens":1500}}`)
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-billing", outbound.OutboundTypeOpenAIResponse, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})

	router := wave3ResponsesRouter()
	router.POST("/v1/responses/compact", middleware.APIKeyAuth(), func(c *gin.Context) {
		RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	})

	before, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("load user before V2 request: %v", err)
	}
	rec := wave3Post(t, router, key.APIKey, `{"model":"`+modelName+`","stream":false,"input":[{"type":"compaction_trigger"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("V2 compaction trigger status=%d body=%s", rec.Code, rec.Body.String())
	}
	afterV2, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("load user after V2 request: %v", err)
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
	if err != nil || len(logs) != 1 {
		t.Fatalf("V2 relay log missing/duplicated: err=%v len=%d", err, len(logs))
	}
	v2Log := logs[0]
	if v2Log.InputTokens != 1000 || v2Log.OutputTokens != 500 || v2Log.Cost <= 0 {
		t.Fatalf("ordinary V2 request must meter usage once, got input=%d output=%d cost=%f", v2Log.InputTokens, v2Log.OutputTokens, v2Log.Cost)
	}
	chargedV2 := before.Balance - afterV2.Balance
	if math.Abs(chargedV2-v2Log.Cost) > 1e-9 {
		t.Fatalf("ordinary V2 request must charge exactly its logged cost once: charged=%v cost=%v", chargedV2, v2Log.Cost)
	}

	beforeCompact := afterV2
	req := httptest.NewRequest(http.MethodPost, "/v1/responses/compact", strings.NewReader(`{"model":"`+modelName+`","input":[{"role":"user","content":"compact"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key.APIKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit compact status=%d body=%s", rec.Code, rec.Body.String())
	}
	afterCompact, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("load user after compact: %v", err)
	}
	if math.Abs(afterCompact.Balance-beforeCompact.Balance) > 1e-12 {
		t.Fatalf("explicit compact NonBilling must not debit balance: before=%v after=%v", beforeCompact.Balance, afterCompact.Balance)
	}
	logs, err = op.RelayLogList(ctx, nil, nil, 1, 10, nil)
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

func TestWave3PureCompactionTriggerUnsupportedCandidateZeroDispatch(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	key, _ := seedRelayTestPrincipal(t)
	upstream := newProdWireUpstream(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-x","object":"chat.completion","created":1,"model":"wave3-chat-model","choices":[{"index":0,"message":{"role":"assistant","content":"empty"},"finish_reason":"stop"}]}`)
	})
	createPathTestChannel(t, ctx, "wave3-pure-trigger-chat", outbound.OutboundTypeOpenAIChat, upstream.baseURL(), "wave3-chat-model", nil)
	router := wave3ResponsesRouter()
	rec := wave3Post(t, router, key.APIKey, `{"model":"wave3-chat-model","stream":false,"input":[{"type":"compaction_trigger"}]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported candidate status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "compaction_trigger") {
		t.Fatalf("unsupported candidate must explain compaction_trigger unsupported: %s", rec.Body.String())
	}
	if len(upstream.captured()) != 0 {
		t.Fatalf("unsupported candidate dispatched upstream %d times", len(upstream.captured()))
	}
}

func TestWave3PureCompactionTriggerAuditBlockedZeroDispatch(t *testing.T) {
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)
	key, _ := seedRelayTestPrincipal(t)
	upstream := newProdWireUpstream(t, wave3ResponsesJSONReply("ok"))
	createPathTestChannel(t, ctx, "wave3-pure-audit", outbound.OutboundTypeOpenAIResponse, upstream.baseURL(), "wave3-pure-audit-model", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
	})
	setIdleSetting(t, dbmodel.SettingKeyRequestAudit, `{"enabled":true,"scope":"global","rules":[{"id":"wave3-block","name":"wave3-block","enabled":true,"literals":["compaction_trigger"],"action":"block","threshold":0.8}]}`)
	router := wave3ResponsesRouter()
	rec := wave3Post(t, router, key.APIKey, `{"model":"wave3-pure-audit-model","stream":false,"input":[{"type":"compaction_trigger"}]}`)
	if rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), "content_filter") && !strings.Contains(rec.Body.String(), "blocked") {
		t.Fatalf("audit block should not look like a normal success: %d %s", rec.Code, rec.Body.String())
	}
	if len(upstream.captured()) != 0 {
		t.Fatalf("audit-blocked pure trigger dispatched upstream %d times", len(upstream.captured()))
	}
}

func TestWave3RawCompactDeepCopiesPayloadAcrossCandidates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	t.Cleanup(clearResponsesSessionCacheForTest)

	var (
		mu     sync.Mutex
		sent   []map[string]any
		status = http.StatusInternalServerError
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		sent = append(sent, payload)
		code := status
		status = http.StatusOK
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"id":"resp_compact_deepcopy","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(upstream.Close)

	channel := createRawProtocolChannelWithModel(t, ctx, "wave3-compact-deep", upstream.URL, []string{"first-key"}, "wave3-compact-model", map[string]string{"wave3-compact": "wave3-compact-model"})
	keyID := reloadRawChannelKeyID(t, ctx, channel.ID)
	ownerKey, ownerUser := seedRelayTestPrincipal(t)
	recordResponsesSessionOwned(context.Background(), "resp_wave3_foreign_cursor", channel.ID, keyID, ownerKey.ID, ownerUser.ID, "", responseSessionSourceResponses)

	payload := map[string]any{
		"model":                "wave3-compact",
		"previous_response_id": "resp_wave3_foreign_cursor",
		"input": []any{map[string]any{
			"type":              "reasoning",
			"encrypted_content": "gAAAAopaque_keep",
		}},
	}
	options := RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}
	c := newRawGinContext(t, `{"model":"wave3-compact","input":[]}`)
	c.Request.URL.Path = "/v1/responses/compact"
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	if _, _, _, _, _, err := rawProtocolAttempt(
		context.Background(), options, c, nil, false, "", payload, false, &channel, "first-key", 0, nil, "wave3-compact-model", "", false,
	); err == nil {
		t.Fatal("foreign-owner failed candidate must return an error")
	}
	// The attempt's fallback mutation must only touch its independent deep copy.
	if got, _ := json.Marshal(payload["input"]); !strings.Contains(string(got), "gAAAAopaque_keep") {
		t.Fatalf("caller payload mutated by attempt fallback: %s", got)
	}
	if got := payload["previous_response_id"]; got != "resp_wave3_foreign_cursor" {
		t.Fatalf("caller cursor mutated by failed attempt: %#v", got)
	}

	// Retry after a failed candidate: clear cache so ownership is rehydrated from
	// the persistent store, and verify the same request payload still reaches the
	// real owner intact (no residue from candidate #1).
	clearResponsesSessionCacheForTest()
	decision := rawCompactOwnershipDecision(context.Background(), options, payload, channel.ID, keyID, "", false, ownerKey.ID, ownerUser.ID, &channel)
	if decision.CompactFallbackReason != "" || !decision.ForwardCompactCursor || decision.RawCompactAllowed {
		t.Fatalf("owner retry decision drifted: %+v", decision)
	}
	c2 := newRawGinContext(t, `{"model":"wave3-compact","input":[]}`)
	c2.Request.URL.Path = "/v1/responses/compact"
	c2.Set("api_key_id", ownerKey.ID)
	c2.Set("user_id", ownerUser.ID)
	if _, _, _, _, _, err := rawProtocolAttemptWithGate(
		context.Background(), options, c2, nil, false, "", payload, false, &channel, "first-key", 0, nil, "wave3-compact-model", "", &decision, keyID, nil,
	); err != nil {
		t.Fatalf("owner retry rawProtocolAttemptWithGate: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("upstream attempts=%d, want 2", len(sent))
	}
	if got, _ := json.Marshal(sent[0]["input"]); strings.Contains(string(got), "gAAAAopaque_keep") {
		t.Fatalf("foreign-owner attempt forwarded encrypted_content: %s", got)
	}
	if _, ok := sent[0]["previous_response_id"]; ok {
		t.Fatalf("foreign-owner attempt forwarded previous_response_id: %#v", sent[0])
	}
	if got := sent[1]["previous_response_id"]; got != "resp_wave3_foreign_cursor" {
		t.Fatalf("owner retry lost previous_response_id after failed candidate: %#v", sent[1])
	}
	if got, _ := json.Marshal(sent[1]["input"]); !strings.Contains(string(got), "gAAAAopaque_keep") {
		t.Fatalf("owner retry lost encrypted_content after failed candidate: %s", got)
	}
}

func reloadRawChannelKeyID(t *testing.T, ctx context.Context, channelID int) int {
	t.Helper()
	reloaded, err := op.ChannelGet(channelID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) == 0 {
		t.Fatalf("reload channel %d: %v %#v", channelID, err, reloaded)
	}
	return reloaded.Keys[0].ID
}

func TestWave3NonStreamCompactionOrderRoundTrip(t *testing.T) {
	const upstreamBody = `{"id":"resp_order","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"completed","output":[` +
		`{"id":"msg_a","type":"message","role":"assistant","content":[{"type":"output_text","text":"A"}]},` +
		`{"id":"cmp_mid","type":"compaction","encrypted_content":"gAAAAmid"},` +
		`{"id":"msg_b","type":"message","role":"assistant","content":[{"type":"output_text","text":"B"}]},` +
		`{"id":"cmp_end","type":"compaction","encrypted_content":"gAAAAend"}` +
		`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	out := outbound.Get(outbound.OutboundTypeOpenAIResponse)
	internal, err := out.TransformResponse(context.Background(), &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	})
	if err != nil {
		t.Fatalf("outbound TransformResponse: %v", err)
	}
	in := &inboundOpenAI.ResponseInbound{}
	raw, err := in.TransformResponse(context.Background(), internal)
	if err != nil {
		t.Fatalf("inbound TransformResponse: %v", err)
	}
	var decoded struct {
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			EncryptedContent string `json:"encrypted_content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode downstream: %v body=%s", err, raw)
	}
	if len(decoded.Output) != 4 {
		t.Fatalf("output count=%d want 4: %s", len(decoded.Output), raw)
	}
	if decoded.Output[0].Type != "message" || len(decoded.Output[0].Content) != 1 || decoded.Output[0].Content[0].Text != "A" {
		t.Fatalf("output[0]=%#v", decoded.Output[0])
	}
	if decoded.Output[1].Type != "compaction" || decoded.Output[1].EncryptedContent != "gAAAAmid" {
		t.Fatalf("output[1]=%#v", decoded.Output[1])
	}
	if decoded.Output[2].Type != "message" || len(decoded.Output[2].Content) != 1 || decoded.Output[2].Content[0].Text != "B" {
		t.Fatalf("output[2]=%#v", decoded.Output[2])
	}
	if decoded.Output[3].Type != "compaction" || decoded.Output[3].EncryptedContent != "gAAAAend" {
		t.Fatalf("output[3]=%#v", decoded.Output[3])
	}

	// Compaction at the start plus tool/image/message adjacency keeps final positions.
	const edgeBody = `{"id":"resp_order_edges","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"completed","output":[` +
		`{"id":"cmp_head","type":"compaction","encrypted_content":"gAAAAhead"},` +
		`{"id":"fc_edge","type":"function_call","call_id":"call_edge","name":"lookup","arguments":"{}"},` +
		`{"id":"cmp_mid2","type":"compaction","encrypted_content":"gAAAAmid2"},` +
		`{"id":"ig_edge","type":"image_generation_call","result":"AQID","output_format":"png"},` +
		`{"id":"msg_tail","type":"message","role":"assistant","content":[{"type":"output_text","text":"tail"}]}` +
		`],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	internalEdge, err := out.TransformResponse(context.Background(), &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(edgeBody)),
	})
	if err != nil {
		t.Fatalf("edge outbound TransformResponse: %v", err)
	}
	rawEdge, err := (&inboundOpenAI.ResponseInbound{}).TransformResponse(context.Background(), internalEdge)
	if err != nil {
		t.Fatalf("edge inbound TransformResponse: %v", err)
	}
	var edgeDecoded struct {
		Output []struct {
			Type string `json:"type"`
		} `json:"output"`
	}
	if err := json.Unmarshal(rawEdge, &edgeDecoded); err != nil {
		t.Fatalf("decode edge downstream: %v body=%s", err, rawEdge)
	}
	wantTypes := []string{"compaction", "function_call", "compaction", "image_generation_call", "message"}
	if len(edgeDecoded.Output) != len(wantTypes) {
		t.Fatalf("edge output count=%d want %d: %s", len(edgeDecoded.Output), len(wantTypes), rawEdge)
	}
	for i, want := range wantTypes {
		if edgeDecoded.Output[i].Type != want {
			t.Fatalf("edge output[%d]=%q want %q: %s", i, edgeDecoded.Output[i].Type, want, rawEdge)
		}
	}
}

func TestWave3StreamCompactionTerminalFailuresAreNotSuccess(t *testing.T) {
	cases := []struct {
		name       string
		upstream   string
		wantAbsent string
		wantSubstr string
	}{
		{
			name: "failed",
			upstream: strings.Join([]string{
				`data: {"type":"response.created","response":{"id":"resp_cf_fail","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
				`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_fail","type":"compaction","encrypted_content":"gAAAAfail"}}`,
				`data: {"type":"response.failed","response":{"id":"resp_cf_fail","status":"failed","error":{"code":"server_error","message":"failed"}}}`,
				"",
			}, "\n\n"),
			wantAbsent: "response.completed",
		},
		{
			name: "incomplete",
			upstream: strings.Join([]string{
				`data: {"type":"response.created","response":{"id":"resp_cf_inc","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
				`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_inc","type":"compaction","encrypted_content":"gAAAAinc"}}`,
				`data: {"type":"response.incomplete","response":{"id":"resp_cf_inc","status":"incomplete","output":[{"id":"cmp_inc","type":"compaction","encrypted_content":"gAAAAinc"}]}}`,
				"",
			}, "\n\n"),
			wantAbsent: "response.completed",
			wantSubstr: "incomplete",
		},
		{
			name: "eof",
			upstream: strings.Join([]string{
				`data: {"type":"response.created","response":{"id":"resp_cf_eof","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
				`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_eof","type":"compaction","encrypted_content":"gAAAAeof"}}`,
				"",
			}, "\n\n"),
			wantAbsent: "response.completed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayChannelGateDB(t)
			clearResponsesSessionCacheForTest()
			t.Cleanup(clearResponsesSessionCacheForTest)
			key, _ := seedRelayTestPrincipal(t)
			upstreamBody := tc.upstream
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, upstreamBody)
			}))
			t.Cleanup(upstream.Close)
			createPathTestChannel(t, ctx, "wave3-compact-terminal-"+tc.name, outbound.OutboundTypeOpenAIResponse, upstream.URL, "wave3-compact-terminal-model", func(ch *dbmodel.Channel) {
				ch.Cloak = dbmodel.ChannelCloak{Mode: "auto"}
			})
			router := wave3ResponsesRouter()
			rec := wave3Post(t, router, key.APIKey, `{"model":"wave3-compact-terminal-model","stream":true,"input":[{"type":"compaction_trigger"}]}`)
			if strings.Contains(rec.Body.String(), tc.wantAbsent) {
				t.Fatalf("%s must not look completed: %s", tc.name, rec.Body.String())
			}
			if tc.wantSubstr != "" && !strings.Contains(strings.ToLower(rec.Body.String()), tc.wantSubstr) {
				t.Fatalf("%s missing %q: %s", tc.name, tc.wantSubstr, rec.Body.String())
			}
		})
	}
}

func TestWave3StreamCompactionDedupByOutputIndexPresence(t *testing.T) {
	outboundAdapter := &outboundOpenAI.ResponseOutbound{}
	inboundAdapter := &inboundOpenAI.ResponseInbound{}
	feed := func(raw string) string {
		t.Helper()
		internal, err := outboundAdapter.TransformStream(context.Background(), []byte(raw))
		if err != nil {
			t.Fatalf("outbound TransformStream(%s): %v", raw, err)
		}
		if internal == nil {
			return ""
		}
		data, err := inboundAdapter.TransformStream(context.Background(), internal)
		if err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
		return string(data)
	}
	events := []string{
		`{"type":"response.created","response":{"id":"resp_dedup","object":"response","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		// Same slot (0) done twice with identical content -> only one item.
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"compaction","encrypted_content":"gAAAAdup"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"compaction","encrypted_content":"gAAAAdup"}}`,
		// Different slots with identical no-ID content -> two items.
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"compaction","encrypted_content":"gAAAAsame"}}`,
		`{"type":"response.output_item.done","output_index":2,"item":{"type":"compaction","encrypted_content":"gAAAAsame"}}`,
		// Missing output_index must not be treated as slot 0.
		`{"type":"response.output_item.done","item":{"type":"compaction","encrypted_content":"gAAAAnoindex"}}`,
		`{"type":"response.completed","response":{"id":"resp_dedup","object":"response","model":"gpt-5.6-sol","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	}
	var all strings.Builder
	for _, ev := range events {
		all.WriteString(feed(ev))
	}
	all.WriteString(feed(`{"type":"response.completed","response":{"id":"resp_dedup","object":"response","model":"gpt-5.6-sol","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`))
	doneCount := 0
	var indexes []int
	for _, block := range strings.Split(all.String(), "\n\n") {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(block), "data:"))
		if line == "" || line == "[DONE]" {
			continue
		}
		var ev struct {
			Type        string `json:"type"`
			OutputIndex *int   `json:"output_index"`
			Item        *struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.Type == "response.output_item.done" && ev.Item != nil && ev.Item.Type == "compaction" {
			doneCount++
			if ev.OutputIndex == nil {
				t.Fatalf("compaction done missing output_index: %s", line)
			}
			indexes = append(indexes, *ev.OutputIndex)
		}
	}
	if doneCount != 4 {
		t.Fatalf("compaction done count=%d want 4 (indexes=%v)\n%s", doneCount, indexes, all.String())
	}
	// Slot 0 repeated must appear once; slots 1 and 2 identical content must both appear.
	seen := map[int]int{}
	for _, idx := range indexes {
		seen[idx]++
	}
	if seen[0] != 1 {
		t.Fatalf("slot 0 done repeated: %v", seen)
	}
	if seen[1] != 1 || seen[2] != 1 {
		t.Fatalf("distinct same-content slots collapsed: %v", seen)
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 distinct output slots, got %v", seen)
	}
}
