package relay

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/zhizhishu/moxia/internal/relay/intervention"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

var deliveredToolEOFSequence atomic.Uint64

const deliveredToolEOFMarker = "fixture_visible_argument"

type deliveredToolEOFFlushReceipt struct {
	*httptest.ResponseRecorder
	seen chan struct{}
	once sync.Once
}

// Only the downstream writer may open the gate. Opener and heartbeat bytes cannot open it.
func (w *deliveredToolEOFFlushReceipt) Flush() {
	w.ResponseRecorder.Flush()
	if bytes.Contains(w.Body.Bytes(), []byte(deliveredToolEOFMarker)) {
		w.once.Do(func() { close(w.seen) })
	}
}

func TestDeliveredToolArgumentsThenEOFNoReplayAndOneSettlement(t *testing.T) {
	dbctx := setupRelayChannelGateDB(t)
	key, user := seedRelayTestPrincipal(t)
	model := fmt.Sprintf("mx28-d5-tool-%d", deliveredToolEOFSequence.Add(1))
	const input, output, inputPrice, outputPrice = 31, 19, 7, 17
	price.SetLLMPrice(model, dbmodel.LLMPrice{Input: inputPrice, Output: outputPrice})
	t.Cleanup(func() { price.SetLLMPrice(model, dbmodel.LLMPrice{}) })

	// The shared DB fixture turns rescue off. A one-hit result with that knob off is not evidence.
	setForTest := func(k dbmodel.SettingKey, v string) {
		t.Helper()
		old, e := op.SettingGetString(k)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			if e := op.SettingSetString(k, old); e != nil {
				t.Errorf("restore fixture setting %s: %v", k, e)
			}
		})
		setRetryAfterTestSetting(t, k, v)
	}
	setForTest(dbmodel.SettingKeyRelayInterventionEnabled, "true")
	setForTest(dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "5")
	if !rescueAdminAllowed(intervention.NoBreakerRetryBudget()) {
		t.Fatal("fixture did not enable automatic rescue")
	}

	gin.SetMode(gin.TestMode)
	down := &deliveredToolEOFFlushReceipt{ResponseRecorder: httptest.NewRecorder(), seen: make(chan struct{})}
	const toolID, toolName = "toolu_d5", "local_probe"
	arg, err := json.Marshal(map[string]string{"stamp": deliveredToolEOFMarker})
	if err != nil {
		t.Fatal(err)
	}
	cut := bytes.Index(arg, []byte(deliveredToolEOFMarker))
	if cut < 1 {
		t.Fatal("invalid synthetic argument")
	}

	// This deadline may fail a wedged fixture. No elapsed interval is evidence of delivery or rescue.
	requestCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) != 1 {
			http.Error(w, "unexpected second dispatch", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(kind string, data map[string]any) {
			data["type"] = kind
			b, e := json.Marshal(data)
			if e != nil {
				t.Errorf("encode fixture event %s: %v", kind, e)
				return
			}
			if _, e = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b); e != nil {
				t.Errorf("write fixture event %s: %v", kind, e)
			}
		}
		emit("message_start", map[string]any{"message": map[string]any{
			"id": "msg_d5", "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "usage": map[string]int{"input_tokens": input, "output_tokens": 0},
		}})
		emit("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{
			"type": "tool_use", "id": toolID, "name": toolName, "input": map[string]any{},
		}})
		for _, part := range []string{string(arg[:cut]), string(arg[cut:])} {
			emit("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{
				"type": "input_json_delta", "partial_json": part,
			}})
		}
		emit("content_block_stop", map[string]any{"index": 0})
		w.(http.Flusher).Flush()
		select {
		case <-down.seen:
			// Only tool bytes could have released this gate: no output usage, turn terminal, or text was sent.
		case <-r.Context().Done():
			t.Error("upstream canceled before the downstream tool receipt")
			return
		case <-requestCtx.Done():
			t.Error("no downstream tool receipt before the watchdog")
			return
		}
		emit("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"},
			"usage": map[string]int{"output_tokens": output}})
		// Return EOF with cumulative usage but without message_stop.
	}))
	defer up.Close()
	ch := createPathTestChannel(t, dbctx, model, outbound.OutboundTypeAnthropic, up.URL, model, func(ch *dbmodel.Channel) {
		ch.Cloak = dbmodel.ChannelCloak{Mode: "never"}
	})
	startingChannelCost := ch.Keys[0].TotalCost
	reqBody, err := json.Marshal(map[string]any{
		"model": model, "stream": true, "max_tokens": 128,
		"messages": []any{map[string]string{"role": "user", "content": "Use the probe."}},
		"tools": []any{map[string]any{"name": toolName, "description": "Returns a synthetic stamp.",
			"input_schema": map[string]any{"type": "object", "required": []string{"stamp"},
				"properties": map[string]any{"stamp": map[string]string{"type": "string"}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := gin.CreateTestContext(down)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(reqBody)).WithContext(requestCtx)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("Anthropic-Version", "2023-06-01")
	c.Set("api_key_id", key.ID)
	c.Set("user_id", user.ID)
	c.Set("request_ip", "127.0.0.1")
	Handler(inbound.InboundTypeAnthropic, c)

	if n := hits.Load(); n != 1 {
		t.Fatalf("upstream received %d requests; want 1 original and 0 replays", n)
	}
	select {
	case <-down.seen:
	default:
		t.Fatal("downstream never acknowledged the tool argument")
	}
	ev := parseAnthropicClientSSE(t, down.Body.String())
	if down.Code != http.StatusOK || len(ev["error"]) != 1 || len(ev["message_stop"]) != 0 {
		t.Fatalf("truncation: HTTP=%d errors=%d stops=%d", down.Code, len(ev["error"]), len(ev["message_stop"]))
	}
	if len(ev["content_block_start"]) != 1 {
		t.Fatalf("got %d downstream tool starts", len(ev["content_block_start"]))
	}
	start := ev["content_block_start"][0]
	block, _ := start["content_block"].(map[string]any)
	if start["index"] != float64(0) || block["type"] != "tool_use" || block["id"] != toolID || block["name"] != toolName {
		t.Fatal("wrong downstream tool identity or block index")
	}
	var joined strings.Builder
	for _, part := range ev["content_block_delta"] {
		delta, _ := part["delta"].(map[string]any)
		fragment, ok := delta["partial_json"].(string)
		if part["index"] != float64(0) || delta["type"] != "input_json_delta" || !ok {
			t.Fatal("unexpected downstream tool delta")
		}
		joined.WriteString(fragment)
	}
	if joined.String() != string(arg) {
		t.Fatal("downstream tool arguments lost, changed, or duplicated")
	}

	matches := 0
	for _, s := range GetRequestStateSnapshot() {
		if s.Model == model && s.UserID == user.ID && s.APIKeyID == key.ID {
			matches++
			if s.RescueRounds != 0 || s.Status != "failed" || !s.BusinessCommitted {
				t.Errorf("admin terminal state: rescue=%d status=%s committed=%t", s.RescueRounds, s.Status, s.BusinessCommitted)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("matched %d admin terminal states; want exactly one", matches)
	}
	rows, err := op.RelayLogList(dbctx, nil, nil, 1, 10, &dbmodel.RelayLogScope{APIKeyID: key.ID, Model: model})
	if err != nil || len(rows) != 1 {
		t.Fatalf("settlement rows=%d err=%v", len(rows), err)
	}
	row := rows[0]
	if row.ChannelId != ch.ID || row.APIKeyID != key.ID || row.UserID != user.ID || row.RequestModelName != model {
		t.Fatal("settlement row did not bind to this request and channel")
	}
	if len(row.Attempts) != 1 || row.Attempts[0].Status != dbmodel.AttemptFailed || row.ErrorCode != upstreamStreamTruncatedCode {
		t.Fatalf("wrong relay-log outcome: attempts=%d error_code=%s", len(row.Attempts), row.ErrorCode)
	}
	if row.InputTokens != input || row.OutputTokens != output || row.UsageSource != dbmodel.RelayLogUsageSourceUpstream {
		t.Fatalf("usage: input=%d output=%d source=%s", row.InputTokens, row.OutputTokens, row.UsageSource)
	}
	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := op.ChannelGet(ch.ID, dbctx)
	if err != nil || stored == nil || len(stored.Keys) != 1 {
		t.Fatalf("channel readback: err=%v", err)
	}
	const want = (input*inputPrice + output*outputPrice) / 1e6
	userDelta := user.Balance - after.Balance
	channelDelta := stored.Keys[0].TotalCost - startingChannelCost
	if !(math.Abs(userDelta-want) < 1e-9 && math.Abs(channelDelta-want) < 1e-9) {
		t.Errorf("user debit=%g channel cost=%g; want %g exactly once on each", userDelta, channelDelta, want)
	}
}
