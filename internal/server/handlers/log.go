package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	adminlogs "github.com/zhizhishu/moxia/internal/admin/logs"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
	"gorm.io/gorm"
)

// relayLogStreamHeartbeatInterval 是历史日志流的存活心跳；var 仅为测试可压低（同 userQuotaReserveDefault 先例）。
var relayLogStreamHeartbeatInterval = 15 * time.Second

const relayLogStreamReplayLimit = 200

func registerLogRoutes() {
	router.NewGroupRouter("/api/v1/log").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(listLog),
		).
		AddRoute(
			router.NewRoute("/count", http.MethodGet).
				Handle(countLog),
		).
		AddRoute(
			router.NewRoute("/export", http.MethodGet).
				Handle(exportLog),
		).
		AddRoute(
			router.NewRoute("/stream-token", http.MethodGet).
				Handle(getStreamToken),
		).
		AddRoute(
			router.NewRoute("/state-snapshot", http.MethodGet).
				Handle(LogSnapshotJSON),
		).
		AddRoute(
			router.NewRoute("/model-facets", http.MethodGet).
				Handle(listLogModelFacets),
		).
		AddRoute(
			router.NewRoute("/:id", http.MethodGet).
				Handle(getLog),
		)

	router.NewGroupRouter("/api/v1/log").
		AddRoute(
			router.NewRoute("/stream", http.MethodGet).
				Handle(streamLog),
		).
		AddRoute(
			router.NewRoute("/stream-state", http.MethodGet).
				Handle(LogStreamSSE),
		)

	// 日志落库队列健康: 系统级运维指标, 只给管理员(普通用户拿不到别人的落库积压)。
	router.NewGroupRouter("/api/v1/log").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(
			router.NewRoute("/clear", http.MethodDelete).
				Handle(clearLog),
		).
		AddRoute(
			router.NewRoute("/storage", http.MethodGet).
				Handle(getLogStorage),
		).
		AddRoute(router.NewRoute("/diagnostics", http.MethodGet).Handle(getLogDiagnostics)).
		AddRoute(
			router.NewRoute("/health", http.MethodGet).
				Handle(getLogQueueHealth),
		).
		AddRoute(
			// 手动触发一次容量清理。定时任务本身会跑，但磁盘已经涨上来时
			// 用户不该被迫等到下一个调度周期(生产曾出现 10GB 上限涨到 59GB，
			// 期间没有任何入口可以立刻收缩)。
			router.NewRoute("/cleanup", http.MethodPost).
				Handle(runLogCleanup),
		).
		AddRoute(
			router.NewRoute("/scoped-debug", http.MethodGet).
				Handle(getScopedDebugStatus),
		).
		AddRoute(
			router.NewRoute("/scoped-debug/enable", http.MethodPost).
				Handle(enableScopedDebug),
		).
		AddRoute(
			router.NewRoute("/scoped-debug/disable", http.MethodPost).
				Handle(disableScopedDebug),
		)
}

func listLog(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	startTime, endTime, err := parseLogTimeRange(c)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}

	scope := logScopeFromContext(c)
	scope = parseLogFilterParams(c, scope)
	if middleware.CurrentUserIsAdmin(c) {
		var err error
		scope, err = logScopeFromAdminQuery(c, scope)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
	} else {
		// Defense in depth: non-admins are already reduced to RelayLogUserSummary
		// below, but keep the scope redacted too so the rows loaded from the store
		// carry no IP/content/attempts even if the summary step is ever bypassed.
		scope.Redact = true
	}
	scope.Severity = severityFromQuery(c)
	scope.RetriedOnly = retriedFromQuery(c)
	scope.HideModelTest = hideModelTestFromQuery(c)
	scope.UpstreamModelMismatch = upstreamModelMismatchFromQuery(c)
	scope.Search = strings.TrimSpace(c.Query("search"))

	logs, err := adminlogs.List(c.Request.Context(), startTime, endTime, page, pageSize, scope, middleware.CurrentUserIsAdmin(c))
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, logs)
}

func countLog(c *gin.Context) {
	startTime, endTime, err := parseLogTimeRange(c)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}

	scope := logScopeFromContext(c)
	scope = parseLogFilterParams(c, scope)
	if middleware.CurrentUserIsAdmin(c) {
		var err error
		scope, err = logScopeFromAdminQuery(c, scope)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
	} else {
		scope.Redact = false
	}

	scope.RetriedOnly = retriedFromQuery(c)
	scope.HideModelTest = hideModelTestFromQuery(c)
	scope.UpstreamModelMismatch = upstreamModelMismatchFromQuery(c)
	scope.Search = strings.TrimSpace(c.Query("search"))

	counts, err := adminlogs.Count(c.Request.Context(), startTime, endTime, &scope)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}

	resp.Success(c, counts)
}

func clearLog(c *gin.Context) {
	if err := adminlogs.Clear(c.Request.Context(), &model.RelayLogScope{}); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func getLog(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, err := strconv.ParseInt(strings.TrimSpace(c.Param("id")), 10, 64)
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	scope := logScopeFromContext(c)
	if middleware.CurrentUserIsAdmin(c) {
		var scopeErr error
		scope, scopeErr = logScopeFromAdminQuery(c, scope)
		if scopeErr != nil {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
	} else {
		scope.Redact = true
	}
	item, err := adminlogs.Detail(c.Request.Context(), id, &scope, middleware.CurrentUserIsAdmin(c))
	if err != nil {
		if err == gorm.ErrRecordNotFound || errors.Is(err, gorm.ErrRecordNotFound) {
			resp.Error(c, http.StatusNotFound, "log not found")
			return
		}
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}

	resp.Success(c, item)
}

func getLogStorage(c *gin.Context) {
	storage, err := adminlogs.Storage(c.Request.Context(), &model.RelayLogScope{})
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, storage)
}

// runLogCleanup 立即执行一次容量清理，并回报清理前后的真实占用。
//
// 返回 before/after 而不是只回 "ok"，是因为用户真正关心的是"到底释放了多少"。
// 单飞由 op 层的锁保证(见 op.RelayLogCleanupNow)，重复点不会并发跑两份。
func runLogCleanup(c *gin.Context) {
	result, err := adminlogs.Cleanup(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, result)
}

// getLogQueueHealth 返回日志落库队列的只读健康快照(积压/丢弃/写失败)。
// 目的是把“日志里查不到这条”与“请求根本没发生”区分开: 落库跟不上时列表看着一样完整。
// 只读内存计数, 不查 DB、不触发落库, 因此可以随管理页轮询。
func getLogQueueHealth(c *gin.Context) {
	health, err := adminlogs.QueueHealth()
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, health)
}

// getLogDiagnostics only reads operational metadata; it does not flush pending logs.
func getLogDiagnostics(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	opts := op.RelayLogDiagnosticsOptions{Endpoint: strings.TrimSpace(c.Query("endpoint")), Model: strings.TrimSpace(c.Query("model")), HideModelTest: hideModelTestFromQuery(c)}
	if s := strings.TrimSpace(c.Query("provider")); s != "" {
		opts.Provider = providerFromQuery(c)
		if opts.Provider == "" {
			opts.Provider = "__unknown_rejected__"
		}
	}
	q := c.Request.URL.Query()
	if q.Has("start_time") || q.Has("end_time") {
		start, end, err := parseLogTimeRange(c)
		if q.Has("hours") || err != nil || start == nil || end == nil || *start <= 0 || *end < *start || int64(*end)-int64(*start) > int64(op.RelayLogDiagnosticsMaxWindow/time.Second) {
			resp.Error(c, http.StatusBadRequest, "provide a positive start_time and end_time within 30 days, without hours")
			return
		}
		opts.StartTime, opts.EndTime = int64(*start), int64(*end)
	} else {
		hours := op.RelayLogDiagnosticsDefaultHours
		if q.Has("hours") {
			var err error
			hours, err = strconv.Atoi(q.Get("hours"))
			if err != nil || hours < 1 || hours > int(op.RelayLogDiagnosticsMaxWindow/time.Hour) {
				resp.Error(c, http.StatusBadRequest, "hours must be between 1 and 720")
				return
			}
		}
		opts.EndTime = time.Now().Unix()
		opts.StartTime = opts.EndTime - int64(hours)*3600
	}
	for _, f := range []struct {
		name string
		dst  *int
	}{{"user_id", &opts.UserID}, {"api_key_id", &opts.APIKeyID}, {"channel_id", &opts.ChannelID}, {"limit", &opts.Limit}} {
		if !q.Has(f.name) {
			continue
		}
		n, err := strconv.Atoi(q.Get(f.name))
		if err != nil || n < 1 {
			resp.Error(c, http.StatusBadRequest, f.name+" must be a positive integer")
			return
		}
		*f.dst = n
	}
	opts.Limit = min(opts.Limit, op.RelayLogDiagnosticsMaxLimit)
	report, err := adminlogs.Diagnostics(c.Request.Context(), opts)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "log diagnostics unavailable")
		return
	}
	resp.Success(c, report)
}

func getStreamToken(c *gin.Context) {
	startTime, endTime, err := parseLogTimeRange(c)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	scope := parseLogFilterParams(c, logScopeFromContext(c))
	if middleware.CurrentUserIsAdmin(c) {
		scope, err = logScopeFromAdminQuery(c, scope)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
	}
	scope.Severity = severityFromQuery(c)
	scope.RetriedOnly = retriedFromQuery(c)
	scope.HideModelTest = hideModelTestFromQuery(c)
	scope.UpstreamModelMismatch = upstreamModelMismatchFromQuery(c)
	scope.Search = strings.TrimSpace(c.Query("search"))
	token, err := op.RelayLogStreamTokenCreateWithTimeRange(middleware.CurrentUserID(c), scope, middleware.CurrentUserIsAdmin(c), startTime, endTime)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, gin.H{"token": token})
}

func streamLog(c *gin.Context) {
	token := c.Query("token")
	// 一次原子消费：验证 + 保质期 + 核销在同一把锁内完成（重放/并发只能成功一次）。
	tokenScope, ok := op.RelayLogStreamTokenConsume(token, op.RelayLogStreamTokenMaxAge)
	if token == "" || !ok {
		resp.Error(c, http.StatusUnauthorized, "invalid stream token")
		return
	}
	ctx := c.Request.Context()
	viewer := newLiveStreamViewer(tokenScope.ActorUserID, tokenScope.IsAdmin)
	if alive, _ := viewer.observe(ctx); !alive || (tokenScope.IsAdmin && !viewer.isAdmin && tokenScope.RelayLogScope != (model.RelayLogScope{})) {
		resp.Error(c, http.StatusForbidden, "session revoked")
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	logChan := op.RelayLogSubscribe()
	defer op.RelayLogUnsubscribe(logChan)

	heartbeat := time.NewTicker(relayLogStreamHeartbeatInterval)
	defer heartbeat.Stop()

	if !writeLogStreamComment(c, "connected") {
		return
	}

	scope := model.RelayLogScope{UserID: tokenScope.UserID, APIKeyID: tokenScope.APIKeyID, Endpoint: tokenScope.Endpoint, Provider: tokenScope.Provider, Model: tokenScope.Model, Redact: !tokenScope.IsAdmin, UserProjection: !tokenScope.IsAdmin}
	scope.RequestSource = logRequestSource(c, tokenScope.RequestSource)
	scope.Severity = tokenScope.Severity
	scope.Search = tokenScope.Search
	scope.RetriedOnly = tokenScope.RetriedOnly
	scope.HideModelTest = tokenScope.HideModelTest
	scope.UpstreamModelMismatch = tokenScope.UpstreamModelMismatch
	scope = liveLogScope(scope, viewer)
	var startTime, endTime *int
	if tokenScope.HasTimeRange {
		startTime = &tokenScope.StartTime
		endTime = &tokenScope.EndTime
	}
	observe := func() bool {
		alive, changed := viewer.observe(ctx)
		if !alive || (changed && tokenScope.RelayLogScope != (model.RelayLogScope{})) {
			_ = writeLogStreamComment(c, "session_revoked")
			return false
		}
		if changed {
			scope = liveLogScope(scope, viewer)
			return writeLogStreamEvent(c, "resync")
		}
		return true
	}
	deliver := func(row model.RelayLog) bool {
		if !observe() {
			return false
		}
		if !relayLogMatchesScope(row, &scope) || !relayLogMatchesTimeRange(row, startTime, endTime) {
			return true
		}
		return writeScopedLogStreamData(c, row, scope.Redact)
	}
	if sinceID, err := strconv.ParseInt(strings.TrimSpace(c.Query("since_id")), 10, 64); err == nil && sinceID > 0 {
		if !observe() {
			return
		}
		queryCtx, cancel := context.WithTimeout(ctx, streamQueryTimeout)
		rows, err := op.RelayLogListSinceRange(queryCtx, sinceID, relayLogStreamReplayLimit, &scope, startTime, endTime)
		expired := queryCtx.Err() != nil
		cancel()
		if err != nil || expired {
			return
		}
		for _, row := range rows {
			if !deliver(row) {
				return
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if !observe() || !writeLogStreamComment(c, "ping") {
				return
			}
		case row, ok := <-logChan:
			if !ok || !deliver(row) {
				return
			}
		}
	}
}

// liveLogScope 按**当前**角色收敛实时日志的可见范围。
//
// 带管理员筛选的票在降级时关闭；无筛选管理员票退到本人。绝不清除已签 Key 范围。
// 同时强制脱敏投影（管理员看原样，普通用户只看摘要），与历史日志 list/detail 同口径。
func liveLogScope(scope model.RelayLogScope, viewer *liveStreamViewer) model.RelayLogScope {
	if viewer.isAdmin {
		return scope
	}
	scope.UserID = viewer.userID
	scope.Redact = true
	scope.UserProjection = true
	return scope
}

func writeScopedLogStreamData(c *gin.Context, log model.RelayLog, redact bool) bool {
	var payload any = log
	if redact {
		payload = op.RelayLogUserSummary(log)
	} else {
		// Live stream should stay light; detail dialog loads bodies on demand.
		log = op.RelayLogOmitContent(log)
		op.ProjectOperatorLogContent(&log)
		payload = log
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return true
	}
	return writeLogStreamData(c, data)
}

func writeLogStreamComment(c *gin.Context, comment string) bool {
	return writeStreamFrame(c, ": "+comment+"\n\n")
}

func writeLogStreamData(c *gin.Context, data []byte) bool {
	return writeStreamFrame(c, fmt.Sprintf("data: %s\n\n", data))
}

func writeLogStreamEvent(c *gin.Context, event string) bool {
	return writeStreamFrame(c, "event: "+event+"\ndata: {}\n\n")
}

func relayLogMatchesScope(log model.RelayLog, scope *model.RelayLogScope) bool {
	return op.RelayLogMatchesScope(log, scope)
}

func relayLogMatchesTimeRange(log model.RelayLog, startTime, endTime *int) bool {
	if startTime == nil || endTime == nil {
		return true
	}
	return log.Time >= int64(*startTime) && log.Time <= int64(*endTime)
}
