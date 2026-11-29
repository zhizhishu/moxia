package relay

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

func TestRequestLimitRealtimeReturnsSlotWithoutSuccessfulResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const responseFailed = `{"type":"response.failed","response":{"id":"fixture-response","status":"failed"}}`
	const doneFailed = `{"type":"response.done","response":{"id":"fixture-response","status":"failed"}}`
	for _, tc := range []struct {
		name      string
		reply     string
		replyType string
		closeCode int
	}{
		{name: "session_created_only_1000", closeCode: websocket.CloseNormalClosure},
		{name: "response_failed_1000", reply: responseFailed, replyType: "response.failed", closeCode: websocket.CloseNormalClosure},
		{name: "response_failed_1001", reply: responseFailed, replyType: "response.failed", closeCode: websocket.CloseGoingAway},
		{name: "response_done_failed_1001", reply: doneFailed, replyType: "response.done", closeCode: websocket.CloseGoingAway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayErrorDB(t)
			middleware.ResetRequestLimits()
			t.Cleanup(middleware.ResetRequestLimits)
			user := seedRequestLimitUser(t, ctx)
			key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-rt-release-"+tc.name)
			setReservationLimit(t, 1)

			var rounds atomic.Int32
			upstream := newFakeRealtimeUpstream(t, 0, func(conn *websocket.Conn) {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created"}`)); err != nil {
					t.Errorf("fake write session.created: %v", err)
				}
			}, func(conn *websocket.Conn, _ int, _ []byte) {
				rounds.Add(1)
				if tc.reply == "" {
					t.Error("initialization-only fixture sent a business frame")
					return
				}
				if err := conn.WriteMessage(websocket.TextMessage, []byte(tc.reply)); err != nil {
					t.Errorf("fake write failure terminal: %v", err)
				}
			})
			createRawProtocolGroup(t, ctx, upstream.srv.URL, GrokRealtimeDefaultModel, GrokRealtimeDefaultModel, "fixture-release-key")
			gateway, settled := newTerminalRealtimeGateway(t)
			dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
			client, resp, err := dialer.Dial(realtimeWSURL(gateway, ""), http.Header{"Authorization": {"Bearer " + key.APIKey}})
			if err != nil {
				t.Fatalf("dial realtime gateway: %v (response=%v)", err, resp)
			}
			defer client.Close()
			if ev, err := readRealtimeEvent(t, client, 3*time.Second); err != nil || ev["type"] != "session.created" {
				t.Fatalf("expected session.created first: event=%v err=%v", ev, err)
			}
			if tc.reply != "" {
				if err := client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create"}`)); err != nil {
					t.Fatal(err)
				}
				if ev, err := readRealtimeEvent(t, client, 3*time.Second); err != nil || ev["type"] != tc.replyType || rounds.Load() != 1 {
					t.Fatalf("expected %s for one business round: rounds=%d event=%v err=%v", tc.replyType, rounds.Load(), ev, err)
				}
			}
			if err := client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(tc.closeCode, "fixture close"), time.Now().Add(3*time.Second)); err != nil {
				t.Fatal(err)
			}
			if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			_, _, err = client.ReadMessage()
			var closed *websocket.CloseError
			if !errors.As(err, &closed) || closed.Code != tc.closeCode {
				t.Fatalf("expected close acknowledgement %d, got %v", tc.closeCode, err)
			}
			waitTerminalRealtimeSettled(t, settled)

			probe, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
				writeReservationChatSuccess(w)
			})
			createPathTestChannel(t, ctx, "realtime-release-probe-"+tc.name, outbound.OutboundTypeOpenAIChat, probe.URL, reservationChatModel, nil)
			router := newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat)
			rec := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", reservationChatBody)
			if rec.Code != http.StatusOK || atomic.LoadInt32(hits) != 1 {
				t.Fatalf("after realtime close %d: probe status=%d upstream=%d body=%s, want 200 and one call", tc.closeCode, rec.Code, atomic.LoadInt32(hits), rec.Body.String())
			}
			rec = runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", reservationChatBody)
			if rec.Code != http.StatusTooManyRequests || atomic.LoadInt32(hits) != 1 {
				t.Errorf("successful probe must consume the only slot: status=%d upstream=%d", rec.Code, atomic.LoadInt32(hits))
			}
		})
	}
}
