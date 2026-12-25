package relay

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func wave3R2T2RawRequest(t *testing.T, path string, body string, keyID, userID int) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session-Id", "wave3-r2-t2-session")
	req.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"turn-wave3-r2-t2","session_id":"wave3-r2-t2-session"}`)
	c.Request = req
	c.Set("api_key_id", keyID)
	c.Set("user_id", userID)
	c.Set("request_ip", "127.0.0.1")
	return rec, c
}

func TestWave3R2RawCompactMultiLineTerminalRecordsOwnerAndTurnState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-compact-multiline"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(codexTurnStateHeader, "opaque-compact-multiline")
		_, _ = io.WriteString(w,
			"data: {\"type\":\"response.completed\",\n"+
				"data: \"response\":{\"id\":\"resp_compact_multiline\",\"object\":\"response\",\"created_at\":1,\"model\":\""+modelName+"\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":1,\"total_tokens\":6}}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := dbmodel.Channel{
		Name:     "wave3-r2-compact-multiline-channel",
		Type:     outbound.OutboundTypeOpenAIResponse,
		Enabled:  true,
		Cloak:    dbmodel.ChannelCloak{Mode: "never"},
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "compact-multiline-key"}},
		Model:    modelName,
		Priority: 1,
	}
	if err := op.ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	rec, c := wave3R2T2RawRequest(t, "/v1/responses/compact",
		`{"model":"`+modelName+`","input":"compact this","stream":true}`, key.ID, user.ID)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	after := op.StatsTotalGet()

	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"type":"response.completed"`) || strings.Contains(body, `"type":"response.failed"`) {
		t.Fatalf("multi-line compact terminal failed: status=%d body=%s", rec.Code, body)
	}
	if _, ok := responsesSessionOwner("resp_compact_multiline"); !ok {
		t.Fatal("multi-line compact terminal did not record owner")
	}
	codexTurnStateStore.Lock()
	turnStates := len(codexTurnStateStore.items)
	codexTurnStateStore.Unlock()
	if turnStates != 1 {
		t.Fatalf("multi-line compact terminal turn-state entries=%d want 1", turnStates)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 1 || failed != 0 {
		t.Fatalf("stats success +%d failure +%d, want +1/+0", success, failed)
	}
}

func TestWave3R2RawCompletionsFirstErrorFrameWithUsageDoesNotBill(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-raw-first-error-unbilled"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"upstream exploded\",\"type\":\"server_error\"},\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":500,\"total_tokens\":1500}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "raw-first-error-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	keyID := reloaded.Keys[0].ID

	rec, c := wave3R2T2RawRequest(t, "/v1/completions",
		`{"model":"`+modelName+`","prompt":"hello","stream":true}`, key.ID, user.ID)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	after := op.StatsTotalGet()

	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits=%d want 1", got)
	}
	if body := rec.Body.String(); !strings.Contains(body, "upstream_error") || !strings.HasPrefix(body, "data: ") {
		t.Fatalf("expected one safe error frame, got %q", body)
	}
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 100 - afterUser.Balance; math.Abs(charged) > 1e-12 {
		t.Fatalf("first error frame with usage charged user %v, want 0", charged)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; got.ID != keyID || math.Abs(got.TotalCost) > 1e-12 {
		t.Fatalf("first error frame with usage charged channel key %v, want 0 (key=%+v)", got.TotalCost, got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Fatalf("stats success +%d failure +%d, want +0/+1", success, failed)
	}
}

func TestWave3R2RawCompletionsFirstFailedTerminalWithUsageDoesNotBill(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-raw-first-failed-unbilled"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_failed_first\",\"object\":\"response\",\"status\":\"failed\",\"output\":[],\"error\":{\"message\":\"failed before any model content\"},\"usage\":{\"input_tokens\":1000,\"output_tokens\":500,\"total_tokens\":1500}}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "raw-first-failed-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	keyID := reloaded.Keys[0].ID

	rec, c := wave3R2T2RawRequest(t, "/v1/completions",
		`{"model":"`+modelName+`","prompt":"hello","stream":true}`, key.ID, user.ID)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	after := op.StatsTotalGet()

	if body := rec.Body.String(); !strings.Contains(body, `"type":"response.failed"`) {
		t.Fatalf("expected sanitized failed terminal frame, got %q", body)
	}
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 100 - afterUser.Balance; math.Abs(charged) > 1e-12 {
		t.Fatalf("first failed terminal with usage charged user %v, want 0", charged)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; got.ID != keyID || math.Abs(got.TotalCost) > 1e-12 {
		t.Fatalf("first failed terminal with usage charged channel key %v, want 0 (key=%+v)", got.TotalCost, got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Fatalf("stats success +%d failure +%d, want +0/+1", success, failed)
	}
}

func TestWave3R2RawCompletionsDeliveredContentThenErrorFrameUsageBills(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-raw-delivered-error-usage"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"cmpl_t2_delivered\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"failed after content\"},\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":500,\"total_tokens\":1500}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "raw-delivered-error-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}

	rec, c := wave3R2T2RawRequest(t, "/v1/completions",
		`{"model":"`+modelName+`","prompt":"hello","stream":true}`, key.ID, user.ID)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	after := op.StatsTotalGet()

	const wantCost = 1000*10e-6 + 500*20e-6
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 100 - afterUser.Balance; math.Abs(charged-wantCost) > 1e-9 {
		t.Fatalf("delivered content then error charged=%v want %v (body=%s)", charged, wantCost, rec.Body.String())
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; math.Abs(got.TotalCost-wantCost) > 1e-9 {
		t.Fatalf("delivered content then error channel cost=%v want %v (key=%+v)", got.TotalCost, wantCost, got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Fatalf("stats success +%d failure +%d, want +0/+1", success, failed)
	}
}

func TestWave3R2RawUsageScannerSettlesLatestCumulativeUsageOnSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-raw-cumulative-success"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"cmpl_t2_cum\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"cmpl_t2_cum\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "raw-cumulative-success-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}

	_, c := wave3R2T2RawRequest(t, "/v1/completions",
		`{"model":"`+modelName+`","prompt":"hello","stream":true}`, key.ID, user.ID)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	after := op.StatsTotalGet()

	const wantCost = 10*10e-6 + 5*20e-6
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 100 - afterUser.Balance; math.Abs(charged-wantCost) > 1e-9 {
		t.Fatalf("cumulative usage 1->10 charged=%v want %v", charged, wantCost)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; math.Abs(got.TotalCost-wantCost) > 1e-9 {
		t.Fatalf("cumulative usage 1->10 channel cost=%v want %v (key=%+v)", got.TotalCost, wantCost, got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 1 || failed != 0 {
		t.Fatalf("stats success +%d failure +%d, want +1/+0", success, failed)
	}
}

func TestWave3R2RawUsageScannerSettlesLatestCumulativeUsageOnFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-raw-cumulative-failure"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"cmpl_t2_cum_fail\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n")
		_, _ = io.WriteString(w, "data: {\"id\":\"cmpl_t2_cum_fail\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"failed after cumulative usage\"}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "raw-cumulative-failure-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}

	_, c := wave3R2T2RawRequest(t, "/v1/completions",
		`{"model":"`+modelName+`","prompt":"hello","stream":true}`, key.ID, user.ID)
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	after := op.StatsTotalGet()

	const wantCost = 10*10e-6 + 5*20e-6
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 100 - afterUser.Balance; math.Abs(charged-wantCost) > 1e-9 {
		t.Fatalf("cumulative failure 1->10 charged=%v want %v", charged, wantCost)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; math.Abs(got.TotalCost-wantCost) > 1e-9 {
		t.Fatalf("cumulative failure 1->10 channel cost=%v want %v (key=%+v)", got.TotalCost, wantCost, got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Fatalf("stats success +%d failure +%d, want +0/+1", success, failed)
	}
}

func TestWave3R2RawNonStreamUsageScannerSettlesLatestCumulativeUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-raw-nonstream-cumulative"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2},"meta":{"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}}`)
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "raw-nonstream-cumulative-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}

	rec, c := wave3R2T2RawRequest(t, "/v1/rerank",
		`{"model":"`+modelName+`","query":"hello","documents":["world"]}`, key.ID, user.ID)
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	const wantCost = 10*10e-6 + 5*20e-6
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 100 - afterUser.Balance; math.Abs(charged-wantCost) > 1e-9 {
		t.Fatalf("non-stream cumulative usage 1->10 charged=%v want %v", charged, wantCost)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; math.Abs(got.TotalCost-wantCost) > 1e-9 {
		t.Fatalf("non-stream cumulative usage 1->10 channel cost=%v want %v (key=%+v)", got.TotalCost, wantCost, got)
	}
}
