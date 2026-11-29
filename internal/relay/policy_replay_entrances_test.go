package relay

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/zhizhishu/octopus/internal/db"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

const entranceReplaySafeMessage = "identical request content was refused by upstream content policy; identical resends stay blocked until the block expires or an administrator releases it"

func startEntranceReplayAudit(t *testing.T, ctx context.Context) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/decisions" {
			t.Errorf("unexpected audit request: %s %s", r.Method, r.URL.Path)
		}
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests) // Never populate the decision cache.
	}))
	t.Cleanup(up.Close)
	ch := createPathTestChannel(t, ctx, "replay-entrance-audit-"+t.Name(), outbound.OutboundTypeOpenAIChat, up.URL, "fixture-audit", nil)
	cfg := fmt.Sprintf(`{"enabled":true,"scope":"global","channel_id":%d,"model":"fixture-audit","rules":[{"id":"fixture","enabled":true,"instructions":"Check the fictional fixture.","action":"block","threshold":0.5}]}`, ch.ID)
	if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, cfg); err != nil {
		t.Fatal(err)
	}
	// Independently show that eligible content reaches the fake decisions endpoint.
	p := loadRequestAuditPlan(ctx, 0)
	if p.blocksChannel(ctx, ch.ID, auditSampleOf([]byte("A standalone fixture control."))) || calls.Load() != 1 {
		t.Fatalf("audit fixture did not dispatch once and fail open, calls=%d", calls.Load())
	}
	return &calls
}

func TestPolicyReplayEntranceRealtimeBusinessRound(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, ""); err != nil {
		t.Fatal(err)
	}
	owner := seedRequestLimitUser(t, ctx)
	other := seedRequestLimitUser(t, ctx)
	businessFrame := fmt.Sprintf(`{"type":"response.create","event_id":"garden-round","response":{"conversation":"none","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"A watercolor of a quiet garden. Study %s."}]}]}}`, rand.Text())
	var businessCalls atomic.Int32
	up := newFakeRealtimeUpstream(t, 0, nil, func(conn *websocket.Conn, typ int, data []byte) {
		var event struct {
			Type    string `json:"type"`
			EventID string `json:"event_id"`
		}
		if typ != websocket.TextMessage || json.Unmarshal(data, &event) != nil ||
			event.Type != "response.create" || event.EventID != "garden-round" {
			t.Errorf("fake upstream received an unexpected business event")
		}
		response := `{"type":"response.done","response":{"id":"garden-result","status":"completed"}}`
		if businessCalls.Add(1) == 1 {
			response = `{"type":"error","error":{"type":"invalid_request_error","event_id":"garden-round","code":"cyber_policy","message":"fixture private upstream diagnostic"}}`
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(response)); err != nil {
			t.Errorf("write fake upstream event: %v", err)
		}
	})
	createRawProtocolGroup(t, ctx, up.srv.URL, GrokRealtimeDefaultModel, "grok-voice-3.0", "fixture-rt-key")
	ownerGateway := newRealtimeGateway(t, owner.ID)
	otherGateway := newRealtimeGateway(t, other.ID)
	const query = "?conversation_id=fixture-replay"
	round := func(gateway *httptest.Server) map[string]any {
		t.Helper()
		dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
		conn, response, err := dialer.Dial(realtimeWSURL(gateway, query), nil)
		if err != nil {
			t.Fatalf("dial realtime gateway: %v (response=%v)", err, response)
		}
		defer conn.Close()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(businessFrame)); err != nil {
			t.Fatal(err)
		}
		event, err := readRealtimeEvent(t, conn, 3*time.Second)
		if err != nil {
			t.Fatalf("read realtime result: %v", err)
		}
		return event
	}
	if ev := round(ownerGateway); ev["type"] != "error" || businessCalls.Load() != 1 {
		t.Fatalf("first refusal: type=%v business=%d, want error after one business frame", ev["type"], businessCalls.Load())
	}
	audits := startEntranceReplayAudit(t, ctx)

	// The socket handshake precedes the request content; only complete business
	// frames count as realtime business upstream calls.
	beforeBusiness, beforeAudit := businessCalls.Load(), audits.Load()
	replay := round(ownerGateway)
	if gotBusiness, gotAudit := businessCalls.Load()-beforeBusiness, audits.Load()-beforeAudit; gotBusiness != 0 || gotAudit != 0 {
		t.Errorf("realtime replay called business=%d audit=%d, want (0,0)", gotBusiness, gotAudit)
	}
	replayError, _ := replay["error"].(map[string]any)
	if replay["type"] != "error" || replayError["message"] != entranceReplaySafeMessage {
		t.Errorf("realtime replay: event=%v, want fixed policy error", replay)
	}
	beforeBusiness = businessCalls.Load()
	if ev := round(otherGateway); ev["type"] != "response.done" || businessCalls.Load()-beforeBusiness != 1 {
		t.Errorf("other user: event=%v business delta=%d, want response.done after one business frame", ev, businessCalls.Load()-beforeBusiness)
	}
}

func TestPolicyReplayEntranceMidjourneyBoundSubmit(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	resetMJMemory(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, ""); err != nil {
		t.Fatal(err)
	}
	owner := seedRequestLimitUser(t, ctx)
	other := seedRequestLimitUser(t, ctx)
	requestBody := fmt.Sprintf(`{"taskId":"fixture-garden-origin","prompt":"A watercolor of a quiet garden. Study %s."}`, rand.Text())
	var businessCalls atomic.Int32
	up := newFakeMJ(t, func(w http.ResponseWriter, r *http.Request, call mjCall) {
		if call.path != "/mj/submit/video" || call.body["taskId"] != "fixture-garden-origin" {
			t.Errorf("unexpected fake MJ call: path=%s body=%v", call.path, call.body)
		}
		hit := businessCalls.Add(1)
		if hit == 1 {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"code":4,"description":"fixture private upstream diagnostic","error":{"code":"cyber_policy","message":"fixture private upstream diagnostic"}}`)
			return
		}
		fmt.Fprintf(w, `{"code":1,"result":"fixture-video-%d"}`, hit)
	})
	channel := createMJChannel(t, ctx, "replay-bound-mj-owner", up.srv.URL, []string{"fixture-mj-key"}, "mj_imagine", 1, outbound.OutboundTypeOpenAIChat)
	origin := dbmodel.MidjourneyTask{
		UpstreamTaskID: "fixture-garden-origin", Model: "mj_imagine",
		ChannelID: channel.ID, ChannelKeyID: channel.Keys[0].ID, OwnerUserID: owner.ID,
	}
	if err := op.MidjourneyTaskCreate(ctx, &origin); err != nil {
		t.Fatal(err)
	}
	if rec := mjSubmit(MidjourneyModeVideo, requestBody, 0, owner.ID); rec.Code != http.StatusForbidden || businessCalls.Load() != 1 {
		t.Fatalf("first refusal: status=%d business=%d body=%s, want 403 after one bound submission", rec.Code, businessCalls.Load(), rec.Body.String())
	}
	audits := startEntranceReplayAudit(t, ctx)

	beforeBusiness, beforeAudit := businessCalls.Load(), audits.Load()
	rec := mjSubmit(MidjourneyModeVideo, requestBody, 0, owner.ID)
	if gotBusiness, gotAudit := businessCalls.Load()-beforeBusiness, audits.Load()-beforeAudit; gotBusiness != 0 || gotAudit != 0 {
		t.Errorf("bound MJ replay called business=%d audit=%d, want (0,0)", gotBusiness, gotAudit)
	}
	var replay struct {
		Description string `json:"description"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &replay); err != nil || rec.Code != http.StatusForbidden ||
		replay.Description != entranceReplaySafeMessage {
		t.Errorf("bound MJ replay: status=%d body=%s decode=%v, want 403 with fixed policy message", rec.Code, rec.Body.String(), err)
	}

	// The store resolves an origin ID to only one owner. Re-seed the synthetic
	// origin for the second actor so ownership still applies and the request
	// bytes remain identical. Leave the replay state untouched.
	if err := db.GetDB().WithContext(ctx).Model(&origin).Update("owner_user_id", other.ID).Error; err != nil {
		t.Fatal(err)
	}
	resetMJMemory(t)
	beforeBusiness = businessCalls.Load()
	if rec := mjSubmit(MidjourneyModeVideo, requestBody, 0, other.ID); rec.Code != http.StatusOK || businessCalls.Load()-beforeBusiness != 1 {
		t.Errorf("other user: status=%d business delta=%d body=%s, want 200 after one bound submission", rec.Code, businessCalls.Load()-beforeBusiness, rec.Body.String())
	}
}
