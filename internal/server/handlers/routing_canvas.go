package handlers

import (
	"context"
	"time"

	"github.com/zhizhishu/moxia/internal/relay"
)

func sendRoutingStart(ctx context.Context, deps routingTraceDeps, userID int, ticket routingStreamTicket, canvasID int, send func(string, any) bool) bool {
	if canvasID > 0 {
		return send("canvas-snapshot", canvasSnapshot(deps, canvasID))
	}
	query, cancel := context.WithTimeout(ctx, streamQueryTimeout)
	defer cancel()
	snapshot := loadSignedRoutingSnapshot(query, deps, userID, routingSnapshotDefaultLimit, ticket.filter)
	return query.Err() == nil && send("snapshot", snapshot)
}

// Only observed plan attempts belong on a canvas. Do not hydrate historical
// logs, match plan display names, or send prompts, identities or error bodies.
type canvasAttempt struct {
	Round         int    `json:"round"`
	ChannelID     int    `json:"channel_id"`
	Model         string `json:"route_model"`
	UpstreamModel string `json:"upstream_model"`
	Status        string `json:"status"`
	StartedAt     string `json:"started_at"`
	FinishedAt    string `json:"finished_at,omitempty"`
	Done          bool   `json:"done"`
}

type canvasRoute struct {
	ID        uint64          `json:"id"`
	Seq       uint64          `json:"seq"`
	PlanID    int             `json:"canvas_plan_id"`
	StartedAt string          `json:"started_at"`
	Done      bool            `json:"done"`
	Tries     []canvasAttempt `json:"tries"`
}

func canvasTrace(t relay.RoutingTrace, planID int) (canvasRoute, bool) {
	out := canvasRoute{ID: t.ID, Seq: t.Seq, PlanID: planID, StartedAt: t.StartedAt, Done: t.Done}
	if t.Hydrated || planID <= 0 {
		return out, false
	}
	for _, a := range t.Tries {
		if a.CanvasPlanID != planID || a.RaceMode || a.ChannelID <= 0 || a.CanvasModel == "" || a.UpstreamModel == "" {
			continue
		}
		out.Tries = append(out.Tries, canvasAttempt{
			Round: a.Round, ChannelID: a.ChannelID, Model: a.CanvasModel, UpstreamModel: a.UpstreamModel,
			Status: a.Status, StartedAt: a.StartedAt, FinishedAt: a.FinishedAt, Done: a.Done,
		})
	}
	return out, len(out.Tries) > 0
}

func canvasSnapshot(deps routingTraceDeps, planID int) routeCanvasSnapshot {
	rows := make([]canvasRoute, 0)
	for _, trace := range deps.snapshot(0, routingSnapshotMaxLimit).Routes {
		if item, ok := canvasTrace(trace, planID); ok {
			rows = append(rows, item)
		}
	}
	return routeCanvasSnapshot{planID, time.Now().UnixMilli(), rows}
}

type routeCanvasSnapshot struct {
	PlanID       int           `json:"canvas_plan_id"`
	ServerTimeMs int64         `json:"server_time_ms"`
	Routes       []canvasRoute `json:"routes"`
}
