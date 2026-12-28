package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"testing"

	"github.com/zhizhishu/moxia/internal/relay"
)

func TestRoutingCanvasStreamScopeAndMinimalReceipts(t *testing.T) {
	stub := newRoutingTraceStub(true, true)
	deps := stub.deps()
	trace := relay.RoutingTrace{ID: 5, Seq: 8, Model: "private alias", AccessPlanName: "private display name", UserName: "private-user", UserID: 99,
		Tries: []relay.RoutingTry{
			{Round: 1, CanvasPlanID: 7, CanvasModel: "demo", ChannelID: 2, UpstreamModel: "shown", ErrorMsg: "private detail", Status: "trying"},
			{Round: 2, CanvasPlanID: 8, CanvasModel: "demo", ChannelID: 2, UpstreamModel: "private-other"},
			{Round: 3, ChannelID: 2, UpstreamModel: "private-fallback"},
			{Round: 4, CanvasPlanID: 7, CanvasModel: "demo", ChannelID: 5, UpstreamModel: "private-race", RaceMode: true},
		},
	}
	history := trace
	history.ID, history.Hydrated = 6, true
	deps.snapshot = func(int, int) relay.RoutingSnapshot {
		return relay.RoutingSnapshot{Routes: []relay.RoutingTrace{trace, history}}
	}
	stub.traces <- trace
	close(stub.traces)
	engine := gin.New()
	engine.GET("/stream", func(c *gin.Context) { serveRoutingStream(c, deps) })
	server := httptest.NewServer(engine)
	defer server.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	r, err := client.Get(server.URL + "/stream?token=stub&canvas_plan_id=7")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := string(payload)
	if r.StatusCode != http.StatusOK || strings.Contains(body, "private") || strings.Contains(body, "user_id") ||
		!strings.Contains(body, "event: canvas-snapshot") || !strings.Contains(body, "event: canvas-route") ||
		strings.Count(body, `"upstream_model":"shown"`) != 2 || strings.Count(body, `"route_model":"demo"`) != 2 {
		t.Fatalf("unexpected scope or evidence: %s", body)
	}
	raw, err := json.Marshal(trace.Tries[0])
	if err != nil || strings.Contains(string(raw), "demo") || strings.Contains(string(raw), "plan_id") {
		t.Fatal("internal join keys escaped into the ordinary trace")
	}
}

func TestRoutingCanvasInvalidOrUnauthorized(t *testing.T) {
	for _, tc := range []struct {
		admin bool
		query string
		code  int
	}{
		{false, "7", 403}, {true, "0", 400}, {true, "", 400}, {true, "-7", 400}, {true, "7&user_id=4", 400}, {true, "7&canvas_plan_id=8", 400},
	} {
		stub := newRoutingTraceStub(tc.admin, true)
		close(stub.traces)
		ctx, w := newRoutingTestContext("/api/v1/routing/stream?token=stub&canvas_plan_id=" + tc.query)
		serveRoutingStream(ctx, stub.deps())
		if w.Code != tc.code || stub.subscribes != 0 {
			t.Fatalf("scope %q: status %d, subscriptions %d", tc.query, w.Code, stub.subscribes)
		}
	}
}
