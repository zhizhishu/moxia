package relay

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
)

func TestWave3R2RawCompactOpeningIDOnlyEOFFailsWithoutOwnerOrTurnState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-compact-open-only"

	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(codexTurnStateHeader, "opaque-compact-open-only")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_compact_open_only\",\"object\":\"response\",\"created_at\":1,\"model\":\""+modelName+"\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "compact-open-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses/compact",
		strings.NewReader(`{"model":"`+modelName+`","input":"compact this","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session-Id", "wave3-r2-compact-session")
	req.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"turn-compact-open","session_id":"wave3-r2-compact-session"}`)
	c.Request = req
	c.Set("api_key_id", key.ID)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")

	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	after := op.StatsTotalGet()

	body := rec.Body.String()
	if !strings.Contains(body, `"type":"response.failed"`) || strings.Contains(body, `"type":"response.completed"`) {
		t.Fatalf("opening-ID-only compact stream must fail with a real terminal, got %s", body)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hits=%d want 1", got)
	}
	if _, ok := responsesSessionOwner("resp_compact_open_only"); ok {
		t.Fatal("opening-ID-only compact stream saved an owner")
	}
	codexTurnStateStore.Lock()
	turnStates := len(codexTurnStateStore.items)
	codexTurnStateStore.Unlock()
	if turnStates != 0 {
		t.Fatalf("opening-ID-only compact stream committed %d turn-state entries", turnStates)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Fatalf("stats success +%d failure +%d, want +0/+1", success, failed)
	}
}

func TestWave3R2RawCompactTerminalSuccessRecordsOwnerAndTurnState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	clearResponsesSessionCacheForTest()
	resetCodexTurnStateStoreForTest()
	t.Cleanup(func() {
		clearResponsesSessionCacheForTest()
		resetCodexTurnStateStoreForTest()
	})
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-compact-terminal"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set(codexTurnStateHeader, "opaque-compact-terminal")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_compact_terminal\",\"object\":\"response\",\"created_at\":1,\"model\":\""+modelName+"\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_compact_terminal\",\"object\":\"response\",\"created_at\":1,\"model\":\""+modelName+"\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":1,\"total_tokens\":6}}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "compact-terminal-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses/compact",
		strings.NewReader(`{"model":"`+modelName+`","input":"compact this","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Session-Id", "wave3-r2-compact-session")
	req.Header.Set("X-Codex-Turn-Metadata", `{"turn_id":"turn-compact-terminal","session_id":"wave3-r2-compact-session"}`)
	c.Request = req
	c.Set("api_key_id", key.ID)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")

	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	after := op.StatsTotalGet()

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"type":"response.completed"`) {
		t.Fatalf("compact terminal stream failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := responsesSessionOwner("resp_compact_terminal"); !ok {
		t.Fatal("compact terminal stream did not record owner")
	}
	codexTurnStateStore.Lock()
	turnStates := len(codexTurnStateStore.items)
	codexTurnStateStore.Unlock()
	if turnStates != 1 {
		t.Fatalf("compact terminal stream turn-state entries=%d want 1", turnStates)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 1 || failed != 0 {
		t.Fatalf("stats success +%d failure +%d, want +1/+0", success, failed)
	}
}

func TestWave3R2RawCompletionsDeliveredUsageThenFailureBillsActualUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-raw-bill"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"cmpl_r2\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":500,\"total_tokens\":1500}}\n\n")
		_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"upstream exploded after usage\",\"type\":\"server_error\"}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "raw-bill-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}
	keyID := reloaded.Keys[0].ID

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/completions",
		strings.NewReader(`{"model":"`+modelName+`","prompt":"hello","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", key.ID)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")

	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/completions", Name: "completions"}, c)
	after := op.StatsTotalGet()

	const wantCost = 1000*10e-6 + 500*20e-6
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 100 - afterUser.Balance; math.Abs(charged-wantCost) > 1e-9 {
		t.Fatalf("user charged=%v want delivered authoritative usage %v (body=%s)", charged, wantCost, rec.Body.String())
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if got := afterChannel.Keys[0]; got.ID != keyID || math.Abs(got.TotalCost-wantCost) > 1e-9 {
		t.Fatalf("channel key cost=%v want %v (key=%+v)", got.TotalCost, wantCost, got)
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Fatalf("failed delivered request must stay failed: success +%d failure +%d", success, failed)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
		if err != nil {
			t.Fatalf("list relay logs: %v", err)
		}
		for i := range logs {
			if logs[i].RequestModelName != modelName {
				continue
			}
			if logs[i].InputTokens != 1000 || logs[i].OutputTokens != 500 || math.Abs(logs[i].Cost-wantCost) > 1e-9 {
				t.Fatalf("log usage/cost mismatch: input=%d output=%d cost=%v want %v",
					logs[i].InputTokens, logs[i].OutputTokens, logs[i].Cost, wantCost)
			}
			if op.RelayLogSeverityValue(logs[i]) == "success" || strings.TrimSpace(logs[i].Error) == "" {
				t.Fatal("delivered-then-failed raw completions logged as success/empty error")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no relay log for %s", modelName)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWave3R2RawCompactNonBillingFailureStaysUnbilled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	const modelName = "wave3-r2-compact-nonbill"
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_compact_nonbill\",\"object\":\"response\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_compact_nonbill\",\"object\":\"response\",\"status\":\"failed\",\"output\":[],\"error\":{\"message\":\"compact failed after usage\"},\"usage\":{\"input_tokens\":1000,\"output_tokens\":500,\"total_tokens\":1500}}}\n\n")
	}))
	t.Cleanup(upstream.Close)
	channel := createRawProtocolGroup(t, ctx, upstream.URL, modelName, modelName, "compact-nonbill-key")
	reloaded, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || reloaded == nil || len(reloaded.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, reloaded)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses/compact",
		strings.NewReader(`{"model":"`+modelName+`","input":"compact this","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", key.ID)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")
	before := op.StatsTotalGet()
	RawProtocolHandler(RawProtocolOptions{Endpoint: "/responses/compact", Name: "responses_compact", NonBilling: true}, c)
	after := op.StatsTotalGet()
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"type":"response.failed"`) {
		t.Fatalf("compact status=%d body=%s", rec.Code, rec.Body.String())
	}
	if success, failed := after.RequestSuccess-before.RequestSuccess, after.RequestFailed-before.RequestFailed; success != 0 || failed != 1 {
		t.Fatalf("compact failed stats success +%d failure +%d, want +0/+1", success, failed)
	}
	afterUser, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if afterUser.Balance != 100 {
		t.Fatalf("compact NonBilling charged user: balance=%v", afterUser.Balance)
	}
	afterChannel, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || afterChannel == nil || len(afterChannel.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, afterChannel)
	}
	if afterChannel.Keys[0].TotalCost != 0 {
		t.Fatalf("compact NonBilling charged channel key: cost=%v", afterChannel.Keys[0].TotalCost)
	}
}
