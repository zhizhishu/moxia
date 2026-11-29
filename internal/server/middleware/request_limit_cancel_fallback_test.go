package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
)

func TestRequestLimitFallbackReturnsSlotOnClientCancellation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	for _, tc := range []struct {
		name      string
		writeHead bool
	}{
		{name: "no_bytes_written"},
		{name: "flushed_http_200", writeHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ResetRequestLimits()
			t.Cleanup(ResetRequestLimits)
			key := seedRequestLimitSlot(t, ctx, user, "cancel-fallback-"+tc.name, "sk-octopus-cancel-fallback-"+tc.name,
				model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxSuccess: 1})
			requestCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			var planID requestLimitSlotPlanID
			requestsHandled := 0
			router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) {
				requestsHandled++
				if requestsHandled != 1 {
					c.Status(http.StatusOK)
					return
				}
				completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load())
				if !ok || completed != 0 || inFlight != 1 {
					t.Fatalf("before cancellation: completed=%d in-flight=%d bucket=%t, want (0,1,true)", completed, inFlight, ok)
				}
				if tc.writeHead {
					c.Status(http.StatusOK)
					c.Writer.Flush()
				}
				if c.Writer.Written() != tc.writeHead || c.Writer.Status() != http.StatusOK {
					t.Fatalf("bad fixture: written=%t status=%d", c.Writer.Written(), c.Writer.Status())
				}
				cancel()
				if !errors.Is(c.Request.Context().Err(), context.Canceled) {
					t.Fatal("handler did not observe client cancellation")
				}
				// Return without calling an explicit terminal settlement.
			})
			req := httptest.NewRequestWithContext(requestCtx, http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
			req.Header.Set("Authorization", "Bearer "+key.APIKey)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if requestsHandled != 1 || rec.Code != http.StatusOK || rec.Flushed != tc.writeHead {
				t.Fatalf("bad cancellation fixture: handled=%d status=%d flushed=%t", requestsHandled, rec.Code, rec.Flushed)
			}
			if completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load()); !ok || completed != 0 || inFlight != 0 {
				t.Errorf("canceled fallback: completed=%d in-flight=%d bucket=%t, want (0,0,true)", completed, inFlight, ok)
			}
			if probe := doRequestLimitSlotRequest(router, key.APIKey); probe.Code != http.StatusOK || requestsHandled != 2 {
				t.Fatalf("released-slot probe: status=%d handled=%d body=%s, want 200 and a second handler call", probe.Code, requestsHandled, probe.Body.String())
			}
			if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 1 || inFlight != 0 {
				t.Errorf("successful probe: completed=%d in-flight=%d, want (1,0)", completed, inFlight)
			}
		})
	}
}
