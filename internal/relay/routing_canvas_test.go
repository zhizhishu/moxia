package relay

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestRoutingCanvasActualPlanAttempts(t *testing.T) {
	ctx := setupRelayPauseDB(t)
	ResetRoutingTraceForTest()
	t.Cleanup(ResetRoutingTraceForTest)
	user := newPauseRelayUser(t, ctx, "canvas-use")
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-moxia-canvas-local-fixture-only")
	plan := seedRequestLimitPlan(t, ctx, user.ID, key.ID, "canvas-demo", 0)
	east, west := newGateUpstream(t, http.StatusOK, 0), newGateUpstream(t, http.StatusOK, 0)
	c1 := createPathTestChannel(t, ctx, "canvas-east", outbound.OutboundTypeOpenAIChat, east.URL, pauseRelayModel, nil)
	c2 := createPathTestChannel(t, ctx, "canvas-west", outbound.OutboundTypeOpenAIChat, west.URL, pauseRelayModel, nil)
	router := requestLimitGateRouter("/unused", func(c *gin.Context) { c.Status(http.StatusOK) })
	apply := func(mode model.GroupMode, second int) {
		t.Helper()
		changed := op.RouteCanvasChanges()
		makeTarget := func(channelID, p int) model.AccessRouteTarget {
			return model.AccessRouteTarget{AccessPlanID: plan.ID, RequestModel: pauseRelayModel, UpstreamModel: pauseRelayModel,
				ChannelID: channelID, Priority: p, Weight: 1, Enabled: true, PriorityOverridden: true, Mode: mode}
		}
		if _, err := op.AccessPlanUpdateRouteTargets(plan.ID, []model.AccessRouteTarget{makeTarget(c1.ID, 2), makeTarget(c2.ID, second)}, ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case <-changed:
		default:
			t.Fatal("published plan did not invalidate the canvas")
		}
	}
	for i, tc := range []struct {
		mode   model.GroupMode
		second int
		rotate bool
	}{{model.GroupModeSpreadTiered, 1, false}, {model.GroupModeSpreadTiered, 2, true}, {model.GroupModeSpreadTiered, 1, false}, {model.GroupModeFillFirst, 2, false}} {
		apply(tc.mode, tc.second)
		var hits []int
		for n := 0; n < 4; n++ {
			left, right := east.hitCount(), west.hitCount()
			resp := postPauseRelay(t, router, key.APIKey, map[string]string{"Session-Id": fmt.Sprintf("canvas-%d-%d", i, n)})
			if resp.Code != http.StatusOK {
				t.Fatalf("stage %d request %d: HTTP %d", i, n, resp.Code)
			}
			actual := 0
			switch {
			case east.hitCount() == left+1 && west.hitCount() == right:
				actual = c1.ID
			case west.hitCount() == right+1 && east.hitCount() == left:
				actual = c2.ID
			default:
				t.Fatal("expected one upstream delivery")
			}
			rows := GetRoutingSnapshot(user.ID, 1).Routes
			if len(rows) != 1 || len(rows[0].Tries) != 1 {
				t.Fatal("no unambiguous try")
			}
			a := rows[0].Tries[0]
			if a.ChannelID != actual || a.CanvasPlanID != plan.ID || a.CanvasModel != pauseRelayModel || !a.Done || a.Status != "success" {
				t.Fatalf("trace did not follow upstream: plan=%d got=%d actual=%d trace=%d, status=%s", plan.ID, a.CanvasPlanID, actual, a.ChannelID, a.Status)
			}
			hits = append(hits, actual)
		}
		t.Logf("mode=%d priority=2/%d delivered=%v", tc.mode, tc.second, hits)
		for n, got := range hits {
			if (!tc.rotate && got != c1.ID) || (tc.rotate && n > 0 && got == hits[n-1]) {
				t.Fatalf("unexpected schedule: %v", hits)
			}
		}
	}
	changed := op.RouteCanvasChanges()
	if err := op.ChannelEnabled(c2.ID, false, ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("channel disable did not invalidate the canvas")
	}
}

func TestRoutingCanvasUsesTheCurrentAttemptGroup(t *testing.T) {
	ResetRoutingTraceForTest()
	t.Cleanup(ResetRoutingTraceForTest)
	h := &relayHandlerPhases{requestState: &RequestState{ID: 88, StartedAt: time.Now(), Model: "client-alias"},
		group: model.Group{Name: "rule-a", AccessPlanID: 7, PlanRoute: true}}
	routingTraceState.insert(&RoutingTrace{ID: 88, StartedAt: formatRoutingTime(time.Now())})
	h.recordRoutingTryStart(12, "one", 1, "wire", false, false)
	h.recordRoutingTryEnd("error", 502, "", 2, 0)
	h.recordRoutingTryStart(12, "one", 1, "wire", true, false)
	h.recordRoutingTryEnd("error", 502, "", 2, 0)
	h.group.PlanRoute = false
	h.recordRoutingTryStart(12, "one", 1, "wire", false, false)
	rows := GetRoutingSnapshot(0, 8).Routes
	if len(rows) != 1 || len(rows[0].Tries) != 3 {
		t.Fatal("missing live trace")
	}
	tries := rows[0].Tries
	if tries[0].CanvasPlanID != 7 || tries[0].CanvasModel != "rule-a" || tries[1].CanvasPlanID != 0 || tries[2].CanvasPlanID != 0 {
		t.Fatalf("race or fallback attributed to the original plan: %+v", tries)
	}
}
