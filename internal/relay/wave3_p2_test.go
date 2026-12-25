package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	inboundAnthropic "github.com/zhizhishu/moxia/internal/transformer/inbound/anthropic"
	inboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/inbound/openai"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	outboundOpenAI "github.com/zhizhishu/moxia/internal/transformer/outbound/openai"
)

func wave3P2Router(keyID, userID int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/v1/responses", func(c *gin.Context) {
		c.Set("api_key_id", keyID)
		c.Set("user_id", userID)
		c.Set("request_ip", "127.0.0.1")
		Handler(inbound.InboundTypeOpenAIResponse, c)
	})
	return router
}

func wave3P2Post(t *testing.T, inboundType inbound.InboundType, path, body string, headers map[string]string, keyID, userID int) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.Request = req
	c.Set("api_key_id", keyID)
	c.Set("user_id", userID)
	c.Set("request_ip", "127.0.0.1")
	Handler(inboundType, c)
	return rec
}

func TestWave3P2RaceCandidatesDeepCopyAnthropicExtraMap(t *testing.T) {
	base := &transformerModel.InternalLLMRequest{
		Model: "claude-opus-5-5",
		AnthropicExtraTopLevel: map[string]json.RawMessage{
			"previous_response_id": json.RawMessage(`"resp_shared"`),
			"encrypted_content":    json.RawMessage(`"gAAAAshared"`),
			"safeguards":           json.RawMessage(`[{"type":"keep"}]`),
		},
		Metadata: map[string]string{"user_id": "u"},
		Messages: []transformerModel.Message{{Role: "user"}},
	}
	cloneA := cloneInternalRequestForRetry(base)
	cloneB := cloneInternalRequestForRetry(base)
	stripNativeMessagesOwnership(cloneA)
	if _, ok := base.AnthropicExtraTopLevel["previous_response_id"]; !ok {
		t.Fatal("template map was mutated by candidate A")
	}
	if _, ok := base.AnthropicExtraTopLevel["encrypted_content"]; !ok {
		t.Fatal("template encrypted_content was mutated by candidate A")
	}
	if _, ok := cloneA.AnthropicExtraTopLevel["previous_response_id"]; ok {
		t.Fatal("candidate A ownership key was not stripped")
	}
	if _, ok := cloneB.AnthropicExtraTopLevel["previous_response_id"]; !ok {
		t.Fatal("candidate B saw candidate A's mutation")
	}
	if string(cloneB.AnthropicExtraTopLevel["safeguards"]) != `[{"type":"keep"}]` {
		t.Fatalf("candidate B lost unrelated extra field: %s", cloneB.AnthropicExtraTopLevel["safeguards"])
	}
}

func TestWave3P2SamplingContractValidatesFinalWireAndLocal400SkipsHealth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	balancer.ResetRuntimeTelemetry()
	key, user := seedRelayTestPrincipal(t)

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_unexpected","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"should-not-run"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)

	override := `{"temperature":0.5}`
	channel := createPathTestChannel(t, ctx, "wave3-sampling-override", outbound.OutboundTypeAnthropic, upstream.URL, "claude-opus-5-5", func(ch *dbmodel.Channel) {
		ch.ParamOverride = &override
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || len(reloaded.Keys) == 0 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	keyID := reloaded.Keys[0].ID
	beforeKey := reloaded.Keys[0]
	beforeRuntime := balancer.SnapshotKeyRuntime(reloaded.ID, keyID, "claude-opus-5-5")

	rec := wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages",
		`{"model":"claude-opus-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"Anthropic-Version": "2026-10-21"}, key.ID, user.ID)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("final sampling conflict status=%d body=%s", rec.Code, rec.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("local sampling conflict dispatched upstream %d times", hits.Load())
	}
	if !strings.Contains(rec.Body.String(), "sampling fields temperature") {
		t.Fatalf("missing local contract message: %s", rec.Body.String())
	}
	after, err := op.ChannelGet(channel.ID, ctx)
	if err != nil {
		t.Fatalf("reload channel after local 400: %v", err)
	}
	afterKey := after.Keys[0]
	if afterKey.StatusCode != beforeKey.StatusCode || afterKey.LastUseTimeStamp != beforeKey.LastUseTimeStamp {
		t.Fatalf("local 400 charged key usage: before=%+v after=%+v", beforeKey, afterKey)
	}
	afterRuntime := balancer.SnapshotKeyRuntime(after.ID, keyID, "claude-opus-5-5")
	if afterRuntime.RequestFailed != beforeRuntime.RequestFailed || afterRuntime.ConsecutiveFailures != beforeRuntime.ConsecutiveFailures {
		t.Fatalf("local 400 charged channel health: before=%+v after=%+v", beforeRuntime, afterRuntime)
	}

	// CustomHeader upgrades the effective version to the strict contract; the final
	// wire body still contains a legacy sampling field -> local 400, zero dispatch.
	const headerModel = "claude-opus-5-5-header"
	createPathTestChannel(t, ctx, "wave3-sampling-header", outbound.OutboundTypeAnthropic, upstream.URL, headerModel, func(ch *dbmodel.Channel) {
		ch.CustomHeader = []dbmodel.CustomHeader{{HeaderKey: "Anthropic-Version", HeaderValue: "2026-10-21"}}
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	rec = wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages",
		`{"model":"`+headerModel+`","max_tokens":16,"temperature":0.7,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"Anthropic-Version": "2023-06-01"}, key.ID, user.ID)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("custom-header strict conflict status=%d body=%s", rec.Code, rec.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("custom-header conflict dispatched upstream %d times", hits.Load())
	}
}

func TestWave3P2AnthropicStreamFallbackDropsRawStreamingBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)

	var calls atomic.Int32
	var secondBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		n := calls.Add(1)
		if n == 1 {
			var payload map[string]any
			_ = json.Unmarshal(body, &payload)
			if payload["stream"] != true {
				t.Errorf("first attempt must be streaming: %s", body)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"upstream 502"}}`)
			return
		}
		secondBody = append([]byte(nil), body...)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_fallback","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"fallback-ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-anth-fallback", outbound.OutboundTypeAnthropic, upstream.URL, "claude-opus-5-5", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})

	rec := wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages",
		`{"model":"claude-opus-5-5","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"Anthropic-Version": "2023-06-01"}, key.ID, user.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback status=%d body=%s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls=%d, want 2", calls.Load())
	}
	var sent map[string]any
	if err := json.Unmarshal(secondBody, &sent); err != nil {
		t.Fatalf("decode second request: %v body=%s", err, secondBody)
	}
	if sent["stream"] != false {
		t.Fatalf("stream->non-stream retry resent raw stream body: %s", secondBody)
	}
	if !strings.Contains(rec.Body.String(), "fallback-ok") {
		t.Fatalf("fallback content missing: %s", rec.Body.String())
	}
}

func TestWave3P2AnthropicTruncatedStreamRecordsLatestUsageAndFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if err := op.RelayLogClear(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	key, user := seedRelayTestPrincipal(t)
	const modelName = "claude-trunc-usage-model"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"id":"msg_trunc_usage","type":"message","role":"assistant","model":"` + modelName + `","content":[],"usage":{"input_tokens":11,"output_tokens":1}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":40}}`,
			``,
		}, "\n"))
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-trunc-usage", outbound.OutboundTypeAnthropic, upstream.URL, modelName, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})

	rec := wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages",
		`{"model":"`+modelName+`","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"Anthropic-Version": "2023-06-01"}, key.ID, user.ID)
	body := rec.Body.String()
	if strings.Contains(body, "message_stop") {
		t.Fatalf("truncated stream must not synthesize message_stop: %s", body)
	}
	if !strings.Contains(body, "event: error") {
		t.Fatalf("truncated stream missing in-band error: %s", body)
	}

	var row *dbmodel.RelayLog
	for i := 0; i < 50; i++ {
		logs, err := op.RelayLogList(ctx, nil, nil, 1, 20, nil)
		if err == nil {
			for j := range logs {
				if logs[j].RequestModelName == modelName {
					copyRow := logs[j]
					row = &copyRow
					break
				}
			}
		}
		if row != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if row == nil {
		t.Fatal("no relay log recorded for truncated stream")
	}
	if len(row.Attempts) != 1 || row.Attempts[0].Status != dbmodel.AttemptFailed {
		t.Fatalf("truncated stream must be failed: %#v", row.Attempts)
	}
	if row.InputTokens != 11 || row.OutputTokens != 40 {
		t.Fatalf("latest cumulative usage lost: input=%d output=%d", row.InputTokens, row.OutputTokens)
	}
	if row.ErrorCode != upstreamStreamTruncatedCode {
		t.Fatalf("error_code=%q want %q", row.ErrorCode, upstreamStreamTruncatedCode)
	}
}

func TestWave3P2TruncatedStreamDoesNotCommitTurnState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)

	var (
		mu    sync.Mutex
		seen  []string
		calls int
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		seen = append(seen, r.Header.Get(codexTurnStateHeader))
		n := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(codexTurnStateHeader, "opaque-truncated")
		if n == 1 {
			_, _ = io.WriteString(w, strings.Join([]string{
				`data: {"type":"response.created","response":{"id":"resp_trunc_ts","object":"response","created_at":1,"model":"wave3-ts-trunc-model","status":"in_progress","output":[]}}`,
				`data: {"type":"response.output_text.delta","output_index":0,"delta":"hi"}`,
				"",
			}, "\n\n"))
			return
		}
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_trunc_ts2","object":"response","created_at":1,"model":"wave3-ts-trunc-model","status":"in_progress","output":[]}}`,
			`data: {"type":"response.completed","response":{"id":"resp_trunc_ts2","object":"response","created_at":1,"model":"wave3-ts-trunc-model","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			`data: [DONE]`,
			"",
		}, "\n\n"))
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-ts-trunc", outbound.OutboundTypeOpenAIResponse, upstream.URL, "wave3-ts-trunc-model", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	headers := map[string]string{
		"Session-Id":            "wave3-ts-trunc-session",
		"X-Codex-Turn-Metadata": `{"turn_id":"turn-trunc","session_id":"wave3-ts-trunc-session"}`,
	}
	body := `{"model":"wave3-ts-trunc-model","stream":true,"input":"hi"}`
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses", body, headers, key.ID, user.ID)
	if strings.Contains(rec.Body.String(), "response.completed") {
		t.Fatalf("truncated stream must not look completed: %s", rec.Body.String())
	}
	rec2 := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses", body, headers, key.ID, user.ID)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second request status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 2 {
		t.Fatalf("upstream calls=%d want >=2", len(seen))
	}
	if seen[0] != "" {
		t.Fatalf("first request unexpectedly sent turn-state %q", seen[0])
	}
	if seen[1] != "" {
		t.Fatalf("truncated first attempt committed turn-state %q", seen[1])
	}
}

func TestWave3P2PreStreamFailureResetsSSEContentType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	createPathTestChannel(t, ctx, "wave3-empty-sse", outbound.OutboundTypeOpenAIResponse, upstream.URL, "wave3-empty-sse-model", func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	rec := wave3P2Post(t, inbound.InboundTypeOpenAIResponse, "/v1/responses",
		`{"model":"wave3-empty-sse-model","stream":true,"input":"hi"}`, nil, key.ID, user.ID)
	ct := rec.Header().Get("Content-Type")
	if strings.Contains(strings.ToLower(ct), "text/event-stream") {
		t.Fatalf("pre-write failure kept SSE content-type %q body=%s", ct, rec.Body.String())
	}
	if !strings.Contains(strings.ToLower(ct), "application/json") {
		t.Fatalf("pre-write failure content-type=%q body=%s", ct, rec.Body.String())
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("pre-write failure body is not JSON: %q", rec.Body.String())
	}
}

func TestWave3P2ExplicitEmptyToolsPreservedAcrossChatAndClaude(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	_ = ctx
	chatReq, err := (&inboundOpenAI.ChatInbound{}).TransformRequest(context.Background(),
		[]byte(`{"model":"gpt-5.6-sol","messages":[{"role":"user","content":"hi"}],"tools":[]}`))
	if err != nil {
		t.Fatalf("chat TransformRequest: %v", err)
	}
	if !chatReq.ToolsPresent {
		t.Fatal("chat explicit tools presence lost")
	}
	ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ginCtx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ra := &relayAttempt{
		relayRequest: &relayRequest{c: ginCtx, inboundType: inbound.InboundTypeOpenAIChat, internalRequest: chatReq},
		channel:      &dbmodel.Channel{Type: outbound.OutboundTypeOpenAIResponse, Cloak: dbmodel.ChannelCloak{Mode: "auto"}},
		usedKey:      dbmodel.ChannelKey{ID: 1, ChannelKey: "k"},
	}
	if err := ra.prepareCodexRequestShape(); err != nil {
		t.Fatalf("prepareCodexRequestShape: %v", err)
	}
	if len(chatReq.Tools) != 0 {
		t.Fatalf("chat empty tools were replaced by defaults: %#v", chatReq.Tools)
	}
	wireReq, err := (&outboundOpenAI.ResponseOutbound{}).TransformRequest(context.Background(), chatReq, "https://upstream.example", "sk-test")
	if err != nil {
		t.Fatalf("response outbound TransformRequest: %v", err)
	}
	wire, _ := io.ReadAll(wireReq.Body)
	if !strings.Contains(string(wire), `"tools":[]`) {
		t.Fatalf("chat->responses empty tools not serialized as []: %s", wire)
	}
	if strings.Contains(string(wire), "shell_command") {
		t.Fatalf("chat->responses injected default codex tools: %s", wire)
	}

	anthReq, err := (&inboundAnthropic.MessagesInbound{}).TransformRequest(context.Background(),
		[]byte(`{"model":"claude-opus-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}],"tools":[]}`))
	if err != nil {
		t.Fatalf("anthropic TransformRequest: %v", err)
	}
	if !anthReq.ToolsPresent || !anthReq.AnthropicToolsPresent {
		t.Fatalf("anthropic explicit tools presence lost: %+v", anthReq)
	}
	raClaude := &relayAttempt{
		relayRequest: &relayRequest{c: ginCtx, inboundType: inbound.InboundTypeAnthropic, internalRequest: anthReq},
		channel:      &dbmodel.Channel{Type: outbound.OutboundTypeAnthropic, Cloak: dbmodel.ChannelCloak{Mode: "auto"}},
		usedKey:      dbmodel.ChannelKey{ID: 1, ChannelKey: "k"},
	}
	raClaude.prepareClaudePlainClientShape()
	if len(anthReq.Tools) != 0 {
		t.Fatalf("claude empty tools were replaced by fallback tools: %#v", anthReq.Tools)
	}
	claudeWireReq, err := outbound.Get(outbound.OutboundTypeAnthropic).TransformRequest(context.Background(), anthReq, "https://upstream.example", "sk-test")
	if err != nil {
		t.Fatalf("anthropic outbound TransformRequest: %v", err)
	}
	claudeWire, _ := io.ReadAll(claudeWireReq.Body)
	if !strings.Contains(string(claudeWire), `"tools":[]`) {
		t.Fatalf("claude explicit empty tools not preserved: %s", claudeWire)
	}
}

func TestWave3P2CompactionSlotsOrderDedupAndReset(t *testing.T) {
	gin.SetMode(gin.TestMode)
	feed := func(o *outboundOpenAI.ResponseOutbound, in *inboundOpenAI.ResponseInbound, raw string) string {
		t.Helper()
		internal, err := o.TransformStream(context.Background(), []byte(raw))
		if err != nil {
			t.Fatalf("outbound TransformStream(%s): %v", raw, err)
		}
		if internal == nil {
			return ""
		}
		data, err := in.TransformStream(context.Background(), internal)
		if err != nil {
			t.Fatalf("inbound TransformStream: %v", err)
		}
		return string(data)
	}

	// [A, compaction, B] must survive SSE -> non-stream aggregation in order.
	o := &outboundOpenAI.ResponseOutbound{}
	in := &inboundOpenAI.ResponseInbound{}
	var wire strings.Builder
	for _, ev := range []string{
		`{"type":"response.created","response":{"id":"resp_order_p2","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"delta":"A"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"cmp_mid_p2","type":"compaction","encrypted_content":"gAAAAmid"}}`,
		`{"type":"response.output_text.delta","output_index":2,"delta":"B"}`,
		`{"type":"response.completed","response":{"id":"resp_order_p2","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	} {
		wire.WriteString(feed(o, in, ev))
	}
	wire.WriteString(feed(o, in, `[DONE]`))
	internal, err := in.GetInternalResponse(context.Background())
	if err != nil || internal == nil {
		t.Fatalf("aggregate response: %v %#v", err, internal)
	}
	raw, err := in.TransformResponse(context.Background(), internal)
	if err != nil {
		t.Fatalf("inbound TransformResponse: %v", err)
	}
	var decoded struct {
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			EncryptedContent string `json:"encrypted_content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode aggregate JSON: %v body=%s", err, raw)
	}
	if len(decoded.Output) != 3 || decoded.Output[0].Type != "message" || decoded.Output[0].Content[0].Text != "A" ||
		decoded.Output[1].Type != "compaction" || decoded.Output[1].EncryptedContent != "gAAAAmid" ||
		decoded.Output[2].Type != "message" || decoded.Output[2].Content[0].Text != "B" {
		t.Fatalf("SSE aggregate order drifted: %s", raw)
	}

	// No-index item first and explicit upstream index 0 later must get distinct
	// downstream slots, and identical anonymous done items must not collapse.
	o2 := &outboundOpenAI.ResponseOutbound{}
	in2 := &inboundOpenAI.ResponseInbound{}
	var wire2 strings.Builder
	for _, ev := range []string{
		`{"type":"response.created","response":{"id":"resp_slot_p2","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`{"type":"response.output_item.done","item":{"type":"compaction","encrypted_content":"gAAAAanonA"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"compaction","encrypted_content":"gAAAAidx0"}}`,
		`{"type":"response.output_item.done","item":{"type":"compaction","encrypted_content":"gAAAAanonA"}}`,
		`{"type":"response.completed","response":{"id":"resp_slot_p2","object":"response","created_at":1,"model":"gpt-5.6-sol","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	} {
		wire2.WriteString(feed(o2, in2, ev))
	}
	wire2.WriteString(feed(o2, in2, `[DONE]`))
	internal2, err := in2.GetInternalResponse(context.Background())
	if err != nil || internal2 == nil {
		t.Fatalf("aggregate slot response: %v %#v", err, internal2)
	}
	raw2, err := in2.TransformResponse(context.Background(), internal2)
	if err != nil {
		t.Fatalf("inbound TransformResponse slot: %v", err)
	}
	var decoded2 struct {
		Output []struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw2, &decoded2); err != nil {
		t.Fatalf("decode slot JSON: %v body=%s", err, raw2)
	}
	if len(decoded2.Output) != 3 {
		t.Fatalf("slot collision/merge dropped items: %s", raw2)
	}
	gotEnc := map[string]int{}
	for _, item := range decoded2.Output {
		if item.Type != "compaction" {
			t.Fatalf("unexpected slot item: %s", raw2)
		}
		gotEnc[item.EncryptedContent]++
	}
	if gotEnc["gAAAAanonA"] != 2 || gotEnc["gAAAAidx0"] != 1 {
		t.Fatalf("slot items wrong: %s", raw2)
	}

	// Explicit index repeated done is deduped one-to-one; reset clears the table
	// for the next actual response on a reused serial adapter.
	o3 := &outboundOpenAI.ResponseOutbound{}
	first, err := o3.TransformStream(context.Background(), []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_reset","type":"compaction","encrypted_content":"gAAAAfirst"}}`))
	if err != nil || first == nil {
		t.Fatalf("first compaction event: %v %#v", err, first)
	}
	dup, err := o3.TransformStream(context.Background(), []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_reset","type":"compaction","encrypted_content":"gAAAAfirst"}}`))
	if err != nil || dup != nil {
		t.Fatalf("duplicate slot done must be deduped: %v %#v", err, dup)
	}
	o3.ResetResponseState()
	next, err := o3.TransformStream(context.Background(), []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"cmp_reset2","type":"compaction","encrypted_content":"gAAAAsecond"}}`))
	if err != nil || next == nil {
		t.Fatalf("reset adapter still suppressed next response slot: %v %#v", err, next)
	}
}
