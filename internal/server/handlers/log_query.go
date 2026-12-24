package handlers

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
)

// severityFromQuery reads the optional ?severity= filter and validates it against
// the three known buckets; anything else (incl. empty) means "all severities".
func severityFromQuery(c *gin.Context) string {
	switch s := strings.ToLower(strings.TrimSpace(c.Query("severity"))); s {
	case "success", "warn", "error":
		return s
	default:
		return ""
	}
}

// retriedFromQuery reads the optional ?retried= flag ("1"/"true") that narrows to
// requests which took more than one channel attempt (a retry / failover happened).
func retriedFromQuery(c *gin.Context) bool {
	switch strings.ToLower(strings.TrimSpace(c.Query("retried"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// hideModelTestFromQuery reads the optional ?hide_model_test= flag ("1"/"true")
// that excludes channel-test probe rows (endpoint "model_test*") from the list,
// so repeat/capacity test bursts don't drown out real traffic.
func hideModelTestFromQuery(c *gin.Context) bool {
	switch strings.ToLower(strings.TrimSpace(c.Query("hide_model_test"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// upstreamModelMismatchFromQuery reads the optional ?upstream_model_mismatch= filter
// ("1"/"true" → only rows where the upstream declared a different model name than the
// one we sent; "0"/"false" → only rows where the declared name matched).
//
// Absent or unrecognized means no filter. Rows where the upstream declared nothing are
// deliberately excluded from BOTH buckets — that third state is "cannot judge", not a
// match and not a mismatch.
func upstreamModelMismatchFromQuery(c *gin.Context) *bool {
	switch strings.ToLower(strings.TrimSpace(c.Query("upstream_model_mismatch"))) {
	case "1", "true", "yes", "on":
		v := true
		return &v
	case "0", "false", "no", "off":
		v := false
		return &v
	default:
		return nil
	}
}

// providerFromQuery reads and normalizes ?provider=; unknown providers return "" (or rejection).
func providerFromQuery(c *gin.Context) string {
	p := strings.ToLower(strings.TrimSpace(c.Query("provider")))
	if p == "" {
		return ""
	}
	if !op.IsKnownProvider(p) {
		return ""
	}
	return p
}

// A stream URL may narrow an unfiltered token, never widen its original scope.
func logRequestSource(c *gin.Context, existing string) string {
	source := strings.ToLower(strings.TrimSpace(c.Query("request_source")))
	if source == "" {
		return existing
	}
	if source != "mcp" || (existing != "" && existing != source) {
		return "__unknown_rejected__"
	}
	return source
}

func parseLogFilterParams(c *gin.Context, scope model.RelayLogScope) model.RelayLogScope {
	scope.RequestSource = logRequestSource(c, scope.RequestSource)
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
	return scope
}

func parseLogTimeRange(c *gin.Context) (*int, *int, error) {
	startTimeStr := strings.TrimSpace(c.Query("start_time"))
	endTimeStr := strings.TrimSpace(c.Query("end_time"))
	if startTimeStr == "" && endTimeStr == "" {
		return nil, nil, nil
	}
	if startTimeStr == "" || endTimeStr == "" {
		return nil, nil, fmt.Errorf("start_time and end_time must be provided together")
	}
	startTime, err := strconv.Atoi(startTimeStr)
	if err != nil {
		return nil, nil, err
	}
	endTime, err := strconv.Atoi(endTimeStr)
	if err != nil {
		return nil, nil, err
	}
	return &startTime, &endTime, nil
}

func logScopeFromContext(c *gin.Context) model.RelayLogScope {
	if middleware.CurrentUserIsAdmin(c) {
		return model.RelayLogScope{}
	}
	return model.RelayLogScope{UserID: middleware.CurrentUserID(c), Redact: true, UserProjection: true}
}

func logScopeFromAdminQuery(c *gin.Context, scope model.RelayLogScope) (model.RelayLogScope, error) {
	if userIDStr := c.Query("user_id"); userIDStr != "" {
		userID, err := strconv.Atoi(userIDStr)
		if err != nil || userID <= 0 {
			return scope, fmt.Errorf("invalid user_id")
		}
		scope.UserID = userID
	}
	if apiKeyIDStr := c.Query("api_key_id"); apiKeyIDStr != "" {
		apiKeyID, err := strconv.Atoi(apiKeyIDStr)
		if err != nil || apiKeyID <= 0 {
			return scope, fmt.Errorf("invalid api_key_id")
		}
		scope.APIKeyID = apiKeyID
	}
	if endpoint := strings.TrimSpace(c.Query("endpoint")); endpoint != "" {
		scope.Endpoint = endpoint
	}
	return scope, nil
}
