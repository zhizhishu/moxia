package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
	"github.com/zhizhishu/moxia/internal/utils/safe"
)

const (
	routingSnapshotDefaultLimit  = 60
	routingSnapshotMaxLimit      = 120
	routingSnapshotColdThreshold = 30
	routingStreamHeartbeat       = 15 * time.Second
	// Keep hydrated trace IDs deterministic, distinct from sequential live IDs,
	// and strictly below JS Number.MAX_SAFE_INTEGER (2^53 - 1).
	routingHydratedIDBase uint64 = 1 << 48
	routingHydratedIDMask uint64 = (1 << 48) - 1
)

// routingTraceDeps keeps the routing trace endpoints replaceable per call so
// tests exercise the same handler path without package-level mutable hooks.
type routingTraceDeps struct {
	verifyToken func(token string) (isAdmin bool, valid bool)
	revokeToken func(token string)
	subscribe   func(ctx context.Context) <-chan relay.RoutingTrace
	unsubscribe func(ch <-chan relay.RoutingTrace)
	snapshot    func(userID int, limit int) relay.RoutingSnapshot
	listLogs    func(ctx context.Context, userID int, limit int) ([]model.RelayLog, error)
}

func defaultRoutingTraceDeps() routingTraceDeps {
	return routingTraceDeps{
		verifyToken: verifyRoutingStreamToken,
		revokeToken: func(token string) { op.RelayLogStreamTokenRevoke(token) },
		subscribe:   relay.SubscribeRoutingTrace,
		unsubscribe: relay.UnsubscribeRoutingTrace,
		snapshot:    relay.GetRoutingSnapshot,
		listLogs:    listHydrationRelayLogs,
	}
}

func listHydrationRelayLogs(ctx context.Context, userID int, limit int) ([]model.RelayLog, error) {
	var scope *model.RelayLogScope
	if userID > 0 {
		scope = &model.RelayLogScope{UserID: userID}
	}
	return op.RelayLogList(ctx, nil, nil, 1, limit, scope)
}

func verifyRoutingStreamToken(token string) (bool, bool) {
	scope, ok := op.RelayLogStreamTokenVerify(token)
	if !ok {
		return false, false
	}
	return scope.IsAdmin, true
}

// registerRoutingTraceRoutes declares the routing trace endpoints.
func registerRoutingTraceRoutes() {
	router.NewGroupRouter("/api/v1/routing").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(router.NewRoute("/snapshot", http.MethodGet).Handle(getRoutingSnapshot))
	router.NewGroupRouter("/api/v1/routing").
		AddRoute(router.NewRoute("/stream", http.MethodGet).Handle(streamRoutingSSE))
}

func getRoutingSnapshot(c *gin.Context) {
	serveRoutingSnapshot(c, defaultRoutingTraceDeps())
}

func serveRoutingSnapshot(c *gin.Context, deps routingTraceDeps) {
	userID, ok := routingQueryUserID(c)
	if !ok {
		return
	}
	limit, ok := routingQueryLimit(c)
	if !ok {
		return
	}
	resp.Success(c, loadRoutingSnapshot(c.Request.Context(), deps, userID, limit))
}

func streamRoutingSSE(c *gin.Context) {
	serveRoutingStream(c, defaultRoutingTraceDeps())
}

func serveRoutingStream(c *gin.Context, deps routingTraceDeps) {
	token := c.Query("token")
	isAdmin, ok := deps.verifyToken(token)
	if token == "" || !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"code": http.StatusUnauthorized, "message": "invalid stream token"})
		return
	}
	deps.revokeToken(token)
	if !isAdmin {
		c.JSON(http.StatusForbidden, gin.H{"code": http.StatusForbidden, "message": "admin only"})
		return
	}
	filterUserID, ok := routingQueryUserID(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	traces := deps.subscribe(ctx)
	defer deps.unsubscribe(traces)
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	if err := writeRoutingSSEEvent(c.Writer, "snapshot", loadRoutingSnapshot(ctx, deps, filterUserID, routingSnapshotDefaultLimit)); err != nil {
		return
	}
	c.Writer.Flush()
	var writer sync.WaitGroup
	writer.Add(1)
	safe.SafeGo("routing-trace-sse", func() {
		defer writer.Done()
		heartbeat := time.NewTicker(routingStreamHeartbeat)
		defer heartbeat.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-heartbeat.C:
				if _, err := c.Writer.Write([]byte(": heartbeat\n\n")); err != nil {
					return
				}
				c.Writer.Flush()
			case trace, open := <-traces:
				if !open {
					return
				}
				if filterUserID > 0 && trace.UserID != filterUserID {
					continue
				}
				if err := writeRoutingSSEEvent(c.Writer, "route", trace); err != nil {
					return
				}
				c.Writer.Flush()
			}
		}
	})
	<-ctx.Done()
	writer.Wait()
}

func writeRoutingSSEEvent(w io.Writer, event string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	return err
}

// loadRoutingSnapshot is the single snapshot path shared by the JSON handler
// and the SSE first frame. When in-memory traces are sparse (e.g. cold start),
// it hydrates recent metadata-only RelayLog rows without touching any bodies.
func loadRoutingSnapshot(ctx context.Context, deps routingTraceDeps, userID int, limit int) relay.RoutingSnapshot {
	snap := deps.snapshot(userID, limit)
	if len(snap.Routes) < routingSnapshotColdThreshold {
		if deps.listLogs != nil {
			if logs, err := deps.listLogs(ctx, userID, routingSnapshotColdThreshold); err == nil && len(logs) > 0 {
				mergeHydratedRoutes(&snap, logs, limit)
			}
		}
		recomputeRoutingSummary(&snap)
	}
	return snap
}

func mergeHydratedRoutes(snap *relay.RoutingSnapshot, logs []model.RelayLog, limit int) {
	seenIDs := make(map[uint64]struct{}, len(snap.Routes))
	liveTimes := make([]struct {
		userID    int
		model     string
		startedAt int64
	}, 0, len(snap.Routes))
	userCounts := make(map[int]*relay.RoutingUserSeen, len(snap.UsersSeen))
	for i := range snap.UsersSeen {
		u := snap.UsersSeen[i]
		userCounts[u.UserID] = &u
	}
	for _, r := range snap.Routes {
		seenIDs[r.ID] = struct{}{}
		ts := parseRoutingTimestamp(r.StartedAt)
		liveTimes = append(liveTimes, struct {
			userID    int
			model     string
			startedAt int64
		}{userID: r.UserID, model: r.Model, startedAt: ts})
	}
	for _, row := range logs {
		hydrated := hydrateTraceFromRelayLog(row)
		if _, dup := seenIDs[hydrated.ID]; dup {
			continue
		}
		if matchesLiveRoute(row, liveTimes) {
			continue
		}
		seenIDs[hydrated.ID] = struct{}{}
		snap.Routes = append(snap.Routes, hydrated)
		if row.UserID > 0 {
			seen := userCounts[row.UserID]
			if seen == nil {
				seen = &relay.RoutingUserSeen{UserID: row.UserID, UserName: row.UserName}
				userCounts[row.UserID] = seen
			} else if seen.UserName == "" && row.UserName != "" {
				seen.UserName = row.UserName
			}
			seen.RequestCount++
		}
	}
	sort.Slice(snap.Routes, func(i, j int) bool {
		ti, tj := parseRoutingTimestamp(snap.Routes[i].StartedAt), parseRoutingTimestamp(snap.Routes[j].StartedAt)
		if ti != tj {
			return ti > tj
		}
		if snap.Routes[i].Hydrated != snap.Routes[j].Hydrated {
			return !snap.Routes[i].Hydrated
		}
		return snap.Routes[i].ID > snap.Routes[j].ID
	})
	if limit > 0 && len(snap.Routes) > limit {
		snap.Routes = snap.Routes[:limit]
	}
	users := make([]relay.RoutingUserSeen, 0, len(userCounts))
	for _, u := range userCounts {
		users = append(users, *u)
	}
	sort.Slice(users, func(i, j int) bool {
		if users[i].RequestCount != users[j].RequestCount {
			return users[i].RequestCount > users[j].RequestCount
		}
		return users[i].UserID < users[j].UserID
	})
	snap.UsersSeen = users
}

func matchesLiveRoute(row model.RelayLog, live []struct {
	userID    int
	model     string
	startedAt int64
}) bool {
	if row.Time <= 0 {
		return false
	}
	for _, item := range live {
		if item.userID != row.UserID || item.model != row.RequestModelName {
			continue
		}
		diff := item.startedAt - row.Time
		if diff >= -2 && diff <= 2 {
			return true
		}
	}
	return false
}

func parseRoutingTimestamp(raw string) int64 {
	if raw == "" {
		return 0
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts.Unix()
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts.Unix()
	}
	return 0
}

func hydrateTraceFromRelayLog(row model.RelayLog) relay.RoutingTrace {
	started := time.Unix(row.Time, 0).UTC()
	finished := started.Add(time.Duration(max(row.UseTime, 0)) * time.Millisecond)
	status := "success"
	if row.ErrorCode == "moxia_request_audit_blocked" {
		status = "blocked"
	} else if strings.TrimSpace(row.Error) != "" || row.ErrorStatus >= 400 {
		status = "failed"
	}
	tries := make([]relay.RoutingTry, 0, len(row.Attempts))
	candidates := make([]relay.RoutingCandidate, 0, len(row.Attempts)+1)
	seenChan := make(map[int]struct{}, len(row.Attempts)+1)
	for i, att := range row.Attempts {
		if att.ChannelID <= 0 {
			continue
		}
		round := att.AttemptNum
		if round <= 0 {
			round = i + 1
		}
		tryStatus := "error"
		httpStatus := att.HTTPStatus
		switch att.Status {
		case model.AttemptSuccess:
			tryStatus = "success"
			if httpStatus == 0 {
				httpStatus = http.StatusOK
			}
		case model.AttemptCircuitBreak:
			tryStatus = "circuit_open"
		case model.AttemptResting, model.AttemptRiskStop:
			tryStatus = string(att.Status)
		case model.AttemptSkipped:
			tryStatus = "skipped"
		}
		tries = append(tries, relay.RoutingTry{
			Round:         round,
			ChannelID:     att.ChannelID,
			ChannelName:   att.ChannelName,
			UpstreamModel: att.ModelName,
			StartedAt:     started.Format(time.RFC3339Nano),
			FinishedAt:    finished.Format(time.RFC3339Nano),
			Done:          true,
			Status:        tryStatus,
			HTTPStatus:    httpStatus,
			ErrorMsg:      att.Msg,
			LatencyMs:     int64(att.Duration),
			Sticky:        att.Sticky,
		})
		if _, ok := seenChan[att.ChannelID]; !ok {
			seenChan[att.ChannelID] = struct{}{}
			candidates = append(candidates, relay.RoutingCandidate{
				ChannelID:     att.ChannelID,
				ChannelName:   att.ChannelName,
				UpstreamModel: att.ModelName,
				Sticky:        att.Sticky,
			})
		}
	}
	if len(tries) == 0 && row.ChannelId > 0 {
		tryStatus, httpStatus := status, http.StatusOK
		if status != "success" {
			tryStatus, httpStatus = "error", row.ErrorStatus
		}
		tries = append(tries, relay.RoutingTry{
			Round:         1,
			ChannelID:     row.ChannelId,
			ChannelName:   row.ChannelName,
			UpstreamModel: row.ActualModelName,
			StartedAt:     started.Format(time.RFC3339Nano),
			FinishedAt:    finished.Format(time.RFC3339Nano),
			Done:          true,
			Status:        tryStatus,
			HTTPStatus:    httpStatus,
			ErrorMsg:      row.Error,
			LatencyMs:     int64(row.UseTime),
			TTFTMs:        int64(row.Ftut),
			Sticky:        row.RouteStickyHit,
		})
		candidates = append(candidates, relay.RoutingCandidate{
			ChannelID:     row.ChannelId,
			ChannelName:   row.ChannelName,
			UpstreamModel: row.ActualModelName,
			Sticky:        row.RouteStickyHit,
		})
	}
	trace := relay.RoutingTrace{
		ID:               routingHydratedIDBase | (uint64(row.ID) & routingHydratedIDMask),
		Seq:              1,
		StartedAt:        started.Format(time.RFC3339Nano),
		FinishedAt:       finished.Format(time.RFC3339Nano),
		Done:             true,
		Status:           status,
		HTTPStatus:       row.ErrorStatus,
		Error:            row.Error,
		Hydrated:         true,
		UserID:           row.UserID,
		UserName:         row.UserName,
		APIKeyID:         row.APIKeyID,
		APIKeyName:       row.RequestAPIKeyName,
		ClientLabel:      relay.ParseClientLabel(row.RequestUserAgent),
		ClientIP:         row.RequestIP,
		Endpoint:         row.RequestEndpoint,
		SessionKey:       relay.RoutingSessionKey(row.SessionKey, row.SessionSource),
		Model:            row.RequestModelName,
		ReasoningEffort:  row.ReasoningEffort,
		AccessPlanName:   row.AccessPlanName,
		GroupName:        row.RouteProfileName,
		StickyHit:        row.RouteStickyHit,
		Candidates:       candidates,
		Tries:            tries,
		TTFTMs:           int64(row.Ftut),
		TotalMs:          int64(row.UseTime),
		UpstreamMs:       int64(row.UseTime),
		InputTokens:      row.InputTokens,
		PromptTokens:     row.CacheInputTokens,
		OutputTokens:     row.OutputTokens,
		CacheReadTokens:  row.CacheHitTokens,
		CacheWriteTokens: row.CacheWriteTokens,
		Cost:             row.Cost,
		ServedModel:      row.ActualModelName,
	}
	trace.RefreshRoutingWindow()
	trace.Prompt.UsageEstimated = row.UsageSource == model.RelayLogUsageSourceLocalEstimate
	trace.Rerouted = trace.HasReroute()
	return trace
}

func recomputeRoutingSummary(snap *relay.RoutingSnapshot) {
	snap.Summary.Total = 0
	snap.Summary.Rerouted = 0
	snap.Summary.Errors = 0
	for i := range snap.Routes {
		route := &snap.Routes[i]
		route.Rerouted = route.HasReroute()
		snap.Summary.Total++
		if route.Rerouted {
			snap.Summary.Rerouted++
		}
		if route.Status == "failed" || (route.Done && route.Status != "success" && route.Status != "ok" && route.Status != "canceled") {
			snap.Summary.Errors++
		}
	}
}

func routingQueryUserID(c *gin.Context) (int, bool) {
	raw, present := c.GetQuery("user_id")
	if !present {
		return 0, true
	}
	userID, err := strconv.Atoi(raw)
	if err != nil || userID < 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return 0, false
	}
	return userID, true
}

func routingQueryLimit(c *gin.Context) (int, bool) {
	raw, present := c.GetQuery("limit")
	if !present {
		return routingSnapshotDefaultLimit, true
	}
	limit, err := strconv.Atoi(raw)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return 0, false
	}
	if limit < 1 {
		limit = 1
	} else if limit > routingSnapshotMaxLimit {
		limit = routingSnapshotMaxLimit
	}
	return limit, true
}
