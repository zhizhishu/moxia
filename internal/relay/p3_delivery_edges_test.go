package relay

import (
	"context"
	"fmt"
	"math"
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
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// A tool_use block already reached the client, then the upstream interrupted the turn
// with an in-band error event instead of message_stop. The delivered tool turn is a
// committed failure: no replay (one upstream dispatch), the authoritative cumulative
// usage from message_delta is settled once, and the client sees the error frame rather
// than a synthesized success terminal.
func TestMessagesToolUseInterruptedByUpstreamErrorBillsAuthoritativeUsageOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	model := fmt.Sprintf("p3-tool-use-error-%d", time.Now().UnixNano())
	price.SetLLMPrice(model, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(model, dbmodel.LLMPrice{}) })

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_tool_err\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"" + model + "\",\"content\":[],\"usage\":{\"input_tokens\":100,\"output_tokens\":1}}}\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_p3","name":"lookup","input":{}}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"x\"}"}}` + "\n\n",
			`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n",
			`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":23}}` + "\n\n",
			`event: error` + "\n" + `data: {"type":"error","error":{"type":"overloaded_error","message":"boom"}}` + "\n\n",
		}
		_, _ = w.Write([]byte(strings.Join(events, "")))
	}))
	t.Cleanup(upstream.Close)

	ch := createPathTestChannel(t, ctx, "p3-tool-use-error", outbound.OutboundTypeAnthropic, upstream.URL, model, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	body := `{"model":"` + model + `","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	rec := wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages", body, nil, key.ID, user.ID)
	wire := rec.Body.String()
	if hits.Load() != 1 {
		t.Fatalf("delivered tool turn re-dispatched upstream: hits=%d", hits.Load())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("committed tool stream must stay HTTP 200, got %d body=%q", rec.Code, wire)
	}
	for _, want := range []string{"toolu_p3", "lookup", "input_json_delta", `"partial_json":"{\"q\":\"x\"}"`, "event: error"} {
		if !strings.Contains(wire, want) {
			t.Fatalf("delivered tool turn missing %q on the wire: %s", want, wire)
		}
	}
	if strings.Contains(wire, "message_stop") {
		t.Fatalf("interrupted tool turn must not synthesize message_stop: %s", wire)
	}

	rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, &dbmodel.RelayLogScope{APIKeyID: key.ID, Model: model})
	if err != nil || len(rows) != 1 {
		t.Fatalf("relay logs=%d err=%v", len(rows), err)
	}
	row := rows[0]
	if row.InputTokens != 100 || row.OutputTokens != 23 || row.UsageSource != dbmodel.RelayLogUsageSourceUpstream {
		t.Errorf("authoritative tool-turn usage lost: input=%d output=%d source=%s", row.InputTokens, row.OutputTokens, row.UsageSource)
	}
	if row.Error == "" {
		t.Errorf("interrupted tool turn was logged as success: %+v", row)
	}

	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || stored == nil || len(stored.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, stored)
	}
	wantCost := 100*10e-6 + 23*20e-6
	if math.Abs(100-after.Balance-wantCost) > 1e-9 || math.Abs(stored.Keys[0].TotalCost-wantCost) > 1e-9 {
		t.Fatalf("tool-turn interruption must settle once: user=%g key=%g want=%g",
			100-after.Balance, stored.Keys[0].TotalCost, wantCost)
	}
}

// A rescue heartbeat that cannot be written means the client is already gone. The
// relay must stop the rescue immediately (one upstream dispatch, no second round),
// bill nothing (no business content was delivered), and record the client-abort
// terminal instead of a success.
func TestRescueFirstHeartbeatWriteFailureStopsBeforeSecondDispatchAndBillsNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	enableAutomaticRescue(t)
	withAutoRescueCap(t, 2*time.Second)
	withZeroRescueJitter(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "8"); err != nil {
		t.Fatal(err)
	}
	if err := op.SettingSetString(dbmodel.SettingKeyRelayStreamKeepaliveSec, "1"); err != nil {
		t.Fatal(err)
	}
	key, user := seedRelayTestPrincipal(t)
	model := fmt.Sprintf("p3-heartbeat-undelivered-%d", time.Now().UnixNano())
	price.SetLLMPrice(model, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(model, dbmodel.LLMPrice{}) })

	upstream, stamps := countingUpstream(t, http.StatusTooManyRequests, `{"error":{"message":"slow down"}}`)
	channel := createPathTestChannel(t, ctx, "p3-heartbeat-undelivered", outbound.OutboundTypeAnthropic, upstream.URL, model, func(ch *dbmodel.Channel) {
		ch.DisableCircuitBreaker = true
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})

	writer := &heartbeatFailRecorder{}
	c, _ := gin.CreateTestContext(writer)
	body := `{"model":"` + model + `","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", key.ID)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")

	Handler(inbound.InboundTypeAnthropic, c)

	if got := writer.firstWrite(); got != ":\n\n" {
		t.Fatalf("expected the rescue first-heartbeat write to be attempted, got %q", got)
	}
	if got := len(stamps()); got != 1 {
		t.Fatalf("failed first heartbeat must stop rescue before another dispatch: hits=%d", got)
	}
	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(100-after.Balance) > 1e-12 {
		t.Fatalf("heartbeat-only failure billed user: balance=%v", after.Balance)
	}
	stored, err := op.ChannelGet(channel.ID, ctx)
	if err != nil || stored == nil || len(stored.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, stored)
	}
	if math.Abs(stored.Keys[0].TotalCost) > 1e-12 {
		t.Fatalf("heartbeat-only failure charged channel key: cost=%v", stored.Keys[0].TotalCost)
	}
	rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, &dbmodel.RelayLogScope{APIKeyID: key.ID, Model: model})
	if err != nil || len(rows) != 1 {
		t.Fatalf("relay logs=%d err=%v", len(rows), err)
	}
	row := rows[0]
	if row.Error == "" || row.ErrorStatus != statusClientClosedRequest || row.ErrorCode != "moxia_client_canceled" {
		t.Fatalf("failed heartbeat must record the client-gone terminal: status=%d code=%q error=%q",
			row.ErrorStatus, row.ErrorCode, row.Error)
	}
}

// A single upstream turn that repeats its terminal sequence after message_stop must
// end at the first terminal: the client sees exactly one message_delta/message_stop,
// the relay does not re-dispatch, and settlement uses the first turn's usage (17),
// never a later post-terminal usage frame (99).
func TestMessagesDuplicateTerminalFrameIgnoredAfterFirstStopBillsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	model := fmt.Sprintf("p3-duplicate-terminal-%d", time.Now().UnixNano())
	price.SetLLMPrice(model, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(model, dbmodel.LLMPrice{}) })

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_dup_stop\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"" + model + "\",\"content\":[],\"usage\":{\"input_tokens\":100,\"output_tokens\":1}}}\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}` + "\n\n",
			`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n",
			`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":17}}` + "\n\n",
			`event: message_stop` + "\n" + `data: {"type":"message_stop"}` + "\n\n",
			`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":99}}` + "\n\n",
			`event: message_stop` + "\n" + `data: {"type":"message_stop"}` + "\n\n",
		}
		_, _ = w.Write([]byte(strings.Join(events, "")))
	}))
	t.Cleanup(upstream.Close)

	ch := createPathTestChannel(t, ctx, "p3-duplicate-terminal", outbound.OutboundTypeAnthropic, upstream.URL, model, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	body := `{"model":"` + model + `","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	rec := wave3P2Post(t, inbound.InboundTypeAnthropic, "/v1/messages", body, nil, key.ID, user.ID)
	wire := rec.Body.String()
	if hits.Load() != 1 {
		t.Fatalf("duplicate terminal re-dispatched upstream: hits=%d", hits.Load())
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate terminal stream status=%d body=%s", rec.Code, wire)
	}
	clientEvents := parseAnthropicClientSSE(t, wire)
	if len(clientEvents["message_stop"]) != 1 || len(clientEvents["message_delta"]) != 1 {
		t.Fatalf("duplicate terminal leaked to client: message_stop=%d message_delta=%d body=%s",
			len(clientEvents["message_stop"]), len(clientEvents["message_delta"]), wire)
	}
	if strings.Contains(wire, "event: error") {
		t.Fatalf("a turn with a real message_stop must not gain an error frame: %s", wire)
	}

	rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, &dbmodel.RelayLogScope{APIKeyID: key.ID, Model: model})
	if err != nil || len(rows) != 1 {
		t.Fatalf("relay logs=%d err=%v", len(rows), err)
	}
	row := rows[0]
	if row.InputTokens != 100 || row.OutputTokens != 17 || row.UsageSource != dbmodel.RelayLogUsageSourceUpstream {
		t.Errorf("first terminal usage must win: input=%d output=%d source=%s", row.InputTokens, row.OutputTokens, row.UsageSource)
	}
	if row.Error != "" {
		t.Errorf("completed turn logged as failure: %q", row.Error)
	}

	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || stored == nil || len(stored.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, stored)
	}
	wantCost := 100*10e-6 + 17*20e-6
	if math.Abs(100-after.Balance-wantCost) > 1e-9 || math.Abs(stored.Keys[0].TotalCost-wantCost) > 1e-9 {
		t.Fatalf("duplicate terminal turn must settle once with first usage: user=%g key=%g want=%g",
			100-after.Balance, stored.Keys[0].TotalCost, wantCost)
	}
}

// A client cancel after tool arguments were delivered is a committed client abort:
// one upstream dispatch, no retry, no synthesized terminal, the log records 499
// moxia_client_canceled, and the delivered authoritative usage is settled once.
func TestMessagesClientCancelAfterToolUseLogs499AndBillsDeliveredUsageOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayChannelGateDB(t)
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	key, user := seedRelayTestPrincipal(t)
	model := fmt.Sprintf("p3-client-cancel-tool-%d", time.Now().UnixNano())
	price.SetLLMPrice(model, dbmodel.LLMPrice{Input: 10, Output: 20})
	t.Cleanup(func() { price.SetLLMPrice(model, dbmodel.LLMPrice{}) })

	var hits atomic.Int32
	upstreamCanceled := make(chan struct{})
	var closeCanceled sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_cancel_tool\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"" + model + "\",\"content\":[],\"usage\":{\"input_tokens\":100,\"output_tokens\":1}}}\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_cancel","name":"lookup","input":{}}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"x\"}"}}` + "\n\n",
			`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n",
			`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":23}}` + "\n\n",
		}
		_, _ = w.Write([]byte(strings.Join(events, "")))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
		closeCanceled.Do(func() { close(upstreamCanceled) })
	}))
	t.Cleanup(func() {
		upstream.CloseClientConnections()
		upstream.Close()
	})

	ch := createPathTestChannel(t, ctx, "p3-client-cancel-tool", outbound.OutboundTypeAnthropic, upstream.URL, model, func(ch *dbmodel.Channel) {
		ch.DisableCircuitBreaker = true
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	rec := &toolUseSignalRecorder{ResponseRecorder: httptest.NewRecorder(), readyCh: make(chan struct{})}
	c, _ := gin.CreateTestContext(rec)
	body := `{"model":"` + model + `","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)).WithContext(reqCtx)
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("api_key_id", key.ID)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")

	done := make(chan struct{})
	go func() {
		Handler(inbound.InboundTypeAnthropic, c)
		close(done)
	}()
	select {
	case <-rec.readyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not deliver the tool arguments and message_delta before the cancel window")
	}
	cancelReq()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not stop after the client canceled")
	}
	select {
	case <-upstreamCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("the in-flight upstream request was not canceled with the client")
	}
	if hits.Load() != 1 {
		t.Fatalf("client cancel re-dispatched upstream: hits=%d", hits.Load())
	}
	time.Sleep(100 * time.Millisecond)
	if hits.Load() != 1 {
		t.Fatalf("late upstream dispatch after client cancel: hits=%d", hits.Load())
	}

	wire := rec.Body.String()
	if !strings.Contains(wire, "toolu_cancel") || !strings.Contains(wire, "input_json_delta") {
		t.Fatalf("delivered tool arguments missing from the committed stream: %s", wire)
	}
	if strings.Contains(wire, "message_stop") || strings.Contains(wire, "event: error") {
		t.Fatalf("a client abort must not add a terminal frame: %s", wire)
	}

	rows, err := op.RelayLogList(ctx, nil, nil, 1, 10, &dbmodel.RelayLogScope{APIKeyID: key.ID, Model: model})
	if err != nil || len(rows) != 1 {
		t.Fatalf("relay logs=%d err=%v", len(rows), err)
	}
	row := rows[0]
	if row.ErrorStatus != statusClientClosedRequest || row.ErrorCode != "moxia_client_canceled" {
		t.Fatalf("client cancel must log 499 moxia_client_canceled: status=%d code=%q", row.ErrorStatus, row.ErrorCode)
	}
	if row.InputTokens != 100 || row.OutputTokens != 23 || row.UsageSource != dbmodel.RelayLogUsageSourceUpstream {
		t.Errorf("delivered tool-turn usage lost on cancel: input=%d output=%d source=%s", row.InputTokens, row.OutputTokens, row.UsageSource)
	}

	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := op.ChannelGet(ch.ID, ctx)
	if err != nil || stored == nil || len(stored.Keys) != 1 {
		t.Fatalf("reload channel: %v %#v", err, stored)
	}
	wantCost := 100*10e-6 + 23*20e-6
	if math.Abs(100-after.Balance-wantCost) > 1e-9 || math.Abs(stored.Keys[0].TotalCost-wantCost) > 1e-9 {
		t.Fatalf("client cancel after tool delivery must settle once: user=%g key=%g want=%g",
			100-after.Balance, stored.Keys[0].TotalCost, wantCost)
	}
}

// toolUseSignalRecorder signals after both the tool arguments and the
// content_block_stop generated from the upstream message_delta have been written,
// so the cancel cannot race ahead of the authoritative usage frame.
type toolUseSignalRecorder struct {
	*httptest.ResponseRecorder
	once    sync.Once
	readyCh chan struct{}
	sawArgs bool
}

func (w *toolUseSignalRecorder) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	text := string(p)
	if strings.Contains(text, "input_json_delta") {
		w.sawArgs = true
	}
	if w.sawArgs && strings.Contains(text, "content_block_stop") {
		w.once.Do(func() { close(w.readyCh) })
	}
	return n, err
}

type heartbeatFailRecorder struct {
	failingResponseWriter
	mu     sync.Mutex
	writes [][]byte
}

func (w *heartbeatFailRecorder) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes = append(w.writes, append([]byte(nil), p...))
	w.mu.Unlock()
	return w.failingResponseWriter.Write(p)
}

func (w *heartbeatFailRecorder) firstWrite() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.writes) == 0 {
		return ""
	}
	return string(w.writes[0])
}
