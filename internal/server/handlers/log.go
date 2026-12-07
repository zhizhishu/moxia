package handlers

import (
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

const relayLogStreamHeartbeatInterval = 15 * time.Second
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
			router.NewRoute("/clear", http.MethodDelete).
				Handle(clearLog),
		).
		AddRoute(
			router.NewRoute("/storage", http.MethodGet).
				Handle(getLogStorage),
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
	scope := logScopeFromContext(c)
	if middleware.CurrentUserIsAdmin(c) {
		scope = model.RelayLogScope{}
	}
	if err := adminlogs.Clear(c.Request.Context(), &scope); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func getLog(c *gin.Context) {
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
	scope := logScopeFromContext(c)
	if middleware.CurrentUserIsAdmin(c) {
		scope = model.RelayLogScope{}
	}
	storage, err := adminlogs.Storage(c.Request.Context(), &scope)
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
	scope := logScopeFromContext(c)
	if endpoint := strings.TrimSpace(c.Query("endpoint")); endpoint != "" {
		scope.Endpoint = endpoint
	}
	if rawProv := strings.TrimSpace(c.Query("provider")); rawProv != "" {
		if prov := providerFromQuery(c); prov != "" {
			scope.Provider = prov
		} else {
			scope.Provider = "__unknown_rejected__"
		}
	}
	if modelParam := strings.TrimSpace(c.Query("model")); modelParam != "" {
		scope.Model = modelParam
	}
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
	token, err := op.RelayLogStreamTokenCreateWithTimeRange(scope, middleware.CurrentUserIsAdmin(c), startTime, endTime)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, gin.H{"token": token})
}

func streamLog(c *gin.Context) {
	token := c.Query("token")
	tokenScope, ok := op.RelayLogStreamTokenVerify(token)
	if token == "" || !ok {
		resp.Error(c, http.StatusUnauthorized, "invalid stream token")
		return
	}

	op.RelayLogStreamTokenRevoke(token)

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	logChan := op.RelayLogSubscribe()
	defer op.RelayLogUnsubscribe(logChan)

	ctx := c.Request.Context()
	heartbeat := time.NewTicker(relayLogStreamHeartbeatInterval)
	defer heartbeat.Stop()

	if !writeLogStreamComment(c, "connected") {
		return
	}

	scope := model.RelayLogScope{UserID: tokenScope.UserID, APIKeyID: tokenScope.APIKeyID, Endpoint: tokenScope.Endpoint, Provider: tokenScope.Provider, Model: tokenScope.Model, Redact: !tokenScope.IsAdmin, UserProjection: !tokenScope.IsAdmin}
	scope.Severity = tokenScope.Severity
	scope.Search = tokenScope.Search
	scope.RetriedOnly = tokenScope.RetriedOnly
	scope.HideModelTest = tokenScope.HideModelTest
	scope.UpstreamModelMismatch = tokenScope.UpstreamModelMismatch
	var startTime, endTime *int
	if tokenScope.HasTimeRange {
		startTime = &tokenScope.StartTime
		endTime = &tokenScope.EndTime
	}
	if sinceID, err := strconv.ParseInt(strings.TrimSpace(c.Query("since_id")), 10, 64); err == nil && sinceID > 0 {
		logs, listErr := op.RelayLogListSinceRange(ctx, sinceID, relayLogStreamReplayLimit, &scope, startTime, endTime)
		if listErr == nil {
			for _, log := range logs {
				if !writeScopedLogStreamData(c, log, scope.Redact) {
					return
				}
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if !writeLogStreamComment(c, "ping") {
				return
			}
		case log, ok := <-logChan:
			if !ok {
				return
			}
			if !relayLogMatchesScope(log, &scope) || !relayLogMatchesTimeRange(log, startTime, endTime) {
				continue
			}
			if !writeScopedLogStreamData(c, log, scope.Redact) {
				return
			}
		}
	}
}

func writeScopedLogStreamData(c *gin.Context, log model.RelayLog, redact bool) bool {
	var payload any = log
	if redact {
		payload = op.RelayLogUserSummary(log)
	} else {
		// Live stream should stay light; detail dialog loads bodies on demand.
		payload = op.RelayLogOmitContent(log)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return true
	}
	return writeLogStreamData(c, data)
}

func writeLogStreamComment(c *gin.Context, comment string) bool {
	if _, err := c.Writer.Write([]byte(fmt.Sprintf(": %s\n\n", comment))); err != nil {
		return false
	}
	c.Writer.Flush()
	return true
}

func writeLogStreamData(c *gin.Context, data []byte) bool {
	if _, err := c.Writer.Write([]byte(fmt.Sprintf("data: %s\n\n", data))); err != nil {
		return false
	}
	c.Writer.Flush()
	return true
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
