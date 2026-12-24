package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

// relayLogLiveHeartbeatInterval 是实时状态流的心跳间隔：只发 SSE 注释行，防止代理超时。
//
// var 而不是 const 仅为测试能把间隔压小（同 userQuotaReserveDefault 的先例）；
// 生产路径从不写它。它同时是「已建连的实时流多久复核一次权限」的上限：
// 每次心跳都会重读当前角色/启用状态，15s < 30s 的撤权要求。
var relayLogLiveHeartbeatInterval = 15 * time.Second

// 短查询、写入及 flush 各设期限；配合 15 秒心跳，空闲和慢连接均可及时收口。
const (
	streamQueryTimeout       = 3 * time.Second
	relayLogLiveWriteTimeout = 4 * time.Second
)

type liveStreamViewer struct {
	userID  int
	isAdmin bool
	revoked bool
}

func newLiveStreamViewer(actorUserID int, issuedAdmin bool) *liveStreamViewer {
	return &liveStreamViewer{userID: actorUserID, isAdmin: issuedAdmin}
}

func (v *liveStreamViewer) observe(ctx context.Context) (alive bool, roleChanged bool) {
	if v.revoked {
		return false, false
	}
	check, cancel := context.WithTimeout(ctx, streamQueryTimeout)
	defer cancel()
	admin, active, err := op.RelayLogStreamViewerState(check, v.userID)
	if err != nil || check.Err() != nil || !active {
		v.revoked = true
		return false, false
	}
	// 权限只可收窄；普通票不能因签发后升权而变成管理员票。
	changed := v.isAdmin && !admin
	v.isAdmin = v.isAdmin && admin
	return true, changed
}

// 期限不受支持时拒写，不以无限阻塞代替保护。空闲期间不留写期限。
func writeStreamFrame(c *gin.Context, payload string) bool {
	if c.Request.Context().Err() != nil {
		return false
	}
	controller := http.NewResponseController(c.Writer)
	if err := controller.SetWriteDeadline(time.Now().Add(relayLogLiveWriteTimeout)); err != nil {
		return false
	}
	if _, err := c.Writer.WriteString(payload); err != nil {
		return false
	}
	// Gin writes its status on WriteString above; flush the underlying writer to
	// observe FlushError rather than Gin's error-discarding http.Flusher wrapper.
	flusher := controller
	if wrapped, ok := c.Writer.(interface{ Unwrap() http.ResponseWriter }); ok {
		flusher = http.NewResponseController(wrapped.Unwrap())
	}
	if err := flusher.Flush(); err != nil {
		return false
	}
	return controller.SetWriteDeadline(time.Time{}) == nil
}

// allow 是实时状态行的归属判定：管理员看全局，其余（含刚被降级的前管理员）只看本人。
// 判定用的是**当前**角色，不是签票时的冻结值。
func (v *liveStreamViewer) allow(state *relay.RequestState) bool {
	return v.isAdmin || (state != nil && state.UserID == v.userID)
}

// LogStreamSSE 提供实时请求状态的 SSE 推送端点。
// 客户端连接后立即收到当前所有 running/finished 状态的快照，
// 然后持续接收增量更新，直到客户端断开或服务关闭。
//
// 这个 handler 是该连接**唯一**的写者：写循环就跑在 handler 自己的 goroutine 里，
// 不另起后台协程碰 c.Writer。后台协程（订阅 pump）只往通道里放帧，碰不到 Gin 上下文；
// 于是 handler 返回后不存在「还在写已归还的 Context/Writer」的窗口（B02/C09）。
func LogStreamSSE(c *gin.Context) {
	token := c.Query("token")
	// 一次原子消费：验证 + 保质期 + 核销在同一把锁内完成（重放/并发只能成功一次）。
	tokenScope, ok := op.RelayLogStreamTokenConsume(token, op.RelayLogStreamTokenMaxAge)
	if token == "" || !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"code": http.StatusUnauthorized, "message": "invalid stream token"})
		return
	}
	filter, supported := tokenScope.MetadataFilter()
	if !supported {
		c.JSON(http.StatusForbidden, gin.H{"code": http.StatusForbidden, "message": "ticket filters not supported by live stream"})
		return
	}
	viewer := newLiveStreamViewer(tokenScope.ActorUserID, tokenScope.IsAdmin)
	if alive, _ := viewer.observe(c.Request.Context()); !alive {
		c.JSON(http.StatusForbidden, gin.H{"code": http.StatusForbidden, "message": "session revoked"})
		return
	}

	// 设置 SSE 响应头
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no") // 禁用 nginx 缓冲

	// 订阅请求状态更新
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()

	if c.Query("view") == "2" {
		streamScopedLiveView(c, ctx, viewer, filter)
		return
	}
	frames := relay.SubscribeRequestState(ctx)
	defer relay.UnsubscribeRequestState(frames)

	if !writeLogStreamComment(c, "connected") {
		return
	}
	observe := func() bool {
		alive, changed := viewer.observe(ctx)
		if !alive {
			_ = writeLogStreamComment(c, "session_revoked")
			return false
		}
		return !changed || writeLogStreamEvent(c, "resync")
	}

	// 心跳 ticker：每 15 秒发送一次注释行，防止代理超时
	heartbeat := time.NewTicker(relayLogLiveHeartbeatInterval)
	defer heartbeat.Stop()

	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-ctx.Done():
			return
		case frame, open := <-frames:
			if !open {
				return
			}
			if !observe() {
				return
			}
			if frame.Reset {
				if !writeLogStreamEvent(c, "resync") {
					return
				}
				continue
			}
			state := frame.State
			if state == nil || !viewer.allow(state) {
				continue
			}
			metadata := model.RelayLog{UserID: state.UserID, APIKeyID: state.APIKeyID, RequestEndpoint: state.Endpoint, RequestModelName: state.Model}
			if !op.RelayLogMatchesScope(metadata, &filter) {
				continue
			}
			data, err := json.Marshal(relay.RedactRequestState(state, viewer.isAdmin))
			if err == nil && !writeLogStreamData(c, data) {
				return
			}
		case <-heartbeat.C:
			if !observe() || !writeLogStreamComment(c, "heartbeat") {
				return
			}
		}
	}
}

// LogSnapshotJSON 提供当前所有请求状态的 JSON 快照（供轮询客户端使用）。
func LogSnapshotJSON(c *gin.Context) {
	snapshot := relay.GetRequestStateSnapshotForUser(middleware.CurrentUserID(c), middleware.CurrentUserIsAdmin(c))
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    snapshot,
	})
}

// Live rows may lack an eventual served model or image count. Match only from
// known metadata: unavailable fields cannot create positive matches.
func routeMatchesTicket(route relay.RoutingTrace, filter model.RelayLogScope) bool {
	if filter == (model.RelayLogScope{}) {
		return true
	}
	row := model.RelayLog{UserID: route.UserID, APIKeyID: route.APIKeyID, RequestEndpoint: route.Endpoint, RequestModelName: route.Model, ActualModelName: route.ServedModel}
	return op.RelayLogMatchesScope(row, &filter)
}

// All aggregate fields for a restricted ticket are rebuilt from allowed rows.
// A global chooser/count from the unfiltered snapshot is never forwarded.
func loadSignedRoutingSnapshot(ctx context.Context, deps routingTraceDeps, userID, limit int, filter model.RelayLogScope) relay.RoutingSnapshot {
	if filter == (model.RelayLogScope{}) {
		return loadRoutingSnapshot(ctx, deps, userID, limit)
	}
	filter.UserID = userID
	raw := deps.snapshot(userID, 0)
	snap := relay.RoutingSnapshot{ServerTimeMs: raw.ServerTimeMs, GatewayLabel: raw.GatewayLabel, Routes: []relay.RoutingTrace{}, UsersSeen: []relay.RoutingUserSeen{}}
	for _, route := range raw.Routes {
		if routeMatchesTicket(route, filter) {
			snap.Routes = append(snap.Routes, route)
			if len(snap.Routes) == limit {
				break
			}
		}
	}
	if len(snap.Routes) < routingSnapshotColdThreshold && deps.listLogs != nil {
		if rows, err := deps.listLogs(ctx, filter, routingSnapshotColdThreshold); err == nil {
			var allowed []model.RelayLog
			for _, row := range rows {
				if op.RelayLogMatchesScope(row, &filter) {
					allowed = append(allowed, row)
				}
			}
			mergeHydratedRoutes(&snap, allowed, limit)
		}
	}
	snap.UsersSeen = []relay.RoutingUserSeen{}
	counts := make(map[int]int)
	for _, route := range snap.Routes {
		if route.UserID <= 0 {
			continue
		}
		index, ok := counts[route.UserID]
		if !ok {
			index = len(snap.UsersSeen)
			counts[route.UserID] = index
			snap.UsersSeen = append(snap.UsersSeen, relay.RoutingUserSeen{UserID: route.UserID, UserName: route.UserName})
		}
		snap.UsersSeen[index].RequestCount++
	}
	sort.Slice(snap.UsersSeen, func(i, j int) bool {
		a, b := snap.UsersSeen[i], snap.UsersSeen[j]
		if a.RequestCount == b.RequestCount {
			return a.UserID < b.UserID
		}
		return a.RequestCount > b.RequestCount
	})
	recomputeRoutingSummary(&snap)
	return snap
}
