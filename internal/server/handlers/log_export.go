package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	adminlogs "github.com/zhizhishu/moxia/internal/admin/logs"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

func exportLog(c *gin.Context) {
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "5000"))
	if pageSize < 1 || pageSize > 20000 {
		pageSize = 5000
	}

	startTime, endTime, err := parseLogTimeRange(c)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}

	scope := logScopeFromContext(c)
	scope = parseLogFilterParams(c, scope)
	isAdmin := middleware.CurrentUserIsAdmin(c)
	if isAdmin {
		var err error
		scope, err = logScopeFromAdminQuery(c, scope)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
			return
		}
	} else {
		scope.Redact = true
	}
	scope.Severity = severityFromQuery(c)
	scope.RetriedOnly = retriedFromQuery(c)
	scope.HideModelTest = hideModelTestFromQuery(c)
	scope.UpstreamModelMismatch = upstreamModelMismatchFromQuery(c)
	scope.Search = strings.TrimSpace(c.Query("search"))
	viewer := adminlogs.ExportViewer{ActorUserID: middleware.CurrentUserID(c), IsAdmin: isAdmin}
	if err := viewer.Check(c.Request.Context(), &scope, true); err != nil {
		resp.Error(c, http.StatusForbidden, "log export session revoked")
		return
	}

	// Opt-in portable NDJSON/JSONL mode. The default (json array) behavior is
	// unchanged. NDJSON is line-delimited so each record parses independently,
	// which makes exports easy to back up, append to, and move across devices /
	// redeploys. For admins it additionally carries the FULL request/response
	// content; non-admins always get the redacted summary regardless of format.
	switch strings.ToLower(strings.TrimSpace(c.Query("format"))) {
	case "ndjson", "jsonl":
		// Admins may opt into full request/response content via include_content=1
		// (default keeps the lighter summary to match the existing array export).
		userSummary := true
		if isAdmin {
			switch strings.ToLower(strings.TrimSpace(c.Query("include_content"))) {
			case "1", "true", "yes", "full":
				userSummary = false
			}
		}
		filename := fmt.Sprintf("moxia-logs-%s.ndjson", time.Now().Format("20060102-150405"))
		c.Header("Content-Type", "application/x-ndjson; charset=utf-8")
		// An admin export can carry full request/response bodies; never let a browser
		// or intermediate proxy keep a copy.
		c.Header("Cache-Control", "no-store")
		c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		c.Header("X-Accel-Buffering", "no")
		c.Status(http.StatusOK)
		if err := adminlogs.ExportNDJSON(c.Request.Context(), c.Writer, startTime, endTime, pageSize, &scope, userSummary, viewer); err != nil {
			// Headers may already be sent; a partial chunked download cannot be
			// turned back into a JSON API error envelope.
			return
		}
		return
	}

	filename := fmt.Sprintf("moxia-logs-%s.json", time.Now().Format("20060102-150405"))
	c.Header("Content-Type", "application/json; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	if err := streamRelayLogExport(c, startTime, endTime, pageSize, &scope, true, viewer); err != nil {
		// Headers may already be sent. Log-side export errors cannot be turned into
		// a normal JSON API envelope once chunked download has started.
		return
	}
}

func streamRelayLogExport(c *gin.Context, startTime, endTime *int, pageSize int, scope *model.RelayLogScope, userSummary bool, viewer adminlogs.ExportViewer) error {
	ctx := c.Request.Context()
	writer := viewer.Writer(ctx, c.Writer, scope, userSummary)
	if _, err := writer.Write([]byte("[")); err != nil {
		return err
	}
	first := true
	encoder := json.NewEncoder(writer)
	for page := 1; ; page++ {
		if err := viewer.Check(ctx, scope, userSummary); err != nil {
			return err
		}
		logs, err := adminlogs.ExportPage(ctx, startTime, endTime, page, pageSize, scope)
		if err != nil {
			return err
		}
		if len(logs) == 0 {
			break
		}
		for _, relayLog := range logs {
			if !first {
				if _, err := writer.Write([]byte(",")); err != nil {
					return err
				}
			}
			first = false
			if userSummary {
				if err := encoder.Encode(adminlogs.ExportSummary(relayLog, scope != nil && scope.UserProjection)); err != nil {
					return err
				}
			} else if err := encoder.Encode(relayLog); err != nil {
				return err
			}
		}
		if err := viewer.Check(ctx, scope, userSummary); err != nil {
			return err
		}
		c.Writer.Flush()
		if len(logs) < pageSize {
			break
		}
	}
	if _, err := writer.Write([]byte("]")); err != nil {
		return err
	}
	if err := viewer.Check(ctx, scope, userSummary); err != nil {
		return err
	}
	c.Writer.Flush()
	return nil
}
