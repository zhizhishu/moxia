package handlers

// Credential-redaction audit endpoints (admin only, mounted under the existing
// /api/v1/redact group): statistics, the event list with short-retention snippets,
// clearing the table, and the retention switch.
//
// The snippets returned here may contain original text — this is the ONLY read
// path that ever exposes them, and it sits behind Auth + AdminOnly. Nothing on
// this page is exported by the backup (redact_events is not part of DBExportAll).

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

type redactRetentionRequest struct {
	// KeepDays is a pointer so that a missing field (400) is distinguishable from
	// an explicit 0, which is a valid value ("statistics only, no snippets").
	KeepDays *int `json:"keep_days"`
}

// getRedactStats returns the aggregate counters for one time window.
func getRedactStats(c *gin.Context) {
	rangeKey := strings.TrimSpace(c.Query("range"))
	if rangeKey == "" {
		rangeKey = op.RedactStatsRange24h
	}
	stats, err := op.RedactStatsQuery(c.Request.Context(), rangeKey)
	if err != nil {
		writeRedactAuditError(c, err)
		return
	}
	resp.Success(c, stats)
}

// getRedactEvents returns one page of audit rows, newest first.
func getRedactEvents(c *gin.Context) {
	limit, ok := redactAuditQueryInt(c, "limit", 0)
	if !ok {
		return
	}
	channelID, ok := redactAuditQueryInt(c, "channel_id", 0)
	if !ok {
		return
	}
	beforeID, ok := redactAuditQueryInt64(c, "before_id", 0)
	if !ok {
		return
	}
	page, err := op.RedactEventsList(c.Request.Context(), op.RedactEventFilter{
		Limit:     limit,
		BeforeID:  beforeID,
		ChannelID: channelID,
		Outcome:   c.Query("outcome"),
		Detector:  c.Query("detector"),
	})
	if err != nil {
		writeRedactAuditError(c, err)
		return
	}
	resp.Success(c, page)
}

// postRedactEventsClear deletes every audit row.
func postRedactEventsClear(c *gin.Context) {
	deleted, err := op.RedactEventsClear(c.Request.Context())
	if err != nil {
		writeRedactAuditError(c, err)
		return
	}
	resp.Success(c, gin.H{"deleted": deleted})
}

// postRedactRetention switches the short-retention window (0..90 days).
func postRedactRetention(c *gin.Context) {
	var req redactRetentionRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.KeepDays == nil {
		resp.Error(c, http.StatusBadRequest, "keep_days must be an integer between 0 and 90")
		return
	}
	days := *req.KeepDays
	if days < 0 || days > model.RedactAuditKeepDaysMax {
		resp.Error(c, http.StatusBadRequest, "keep_days must be an integer between 0 and 90")
		return
	}
	if err := op.RedactAuditSetKeepDays(c.Request.Context(), days); err != nil {
		writeRedactAuditError(c, err)
		return
	}
	resp.Success(c, gin.H{"keep_days": days})
}

// writeRedactAuditError maps caller-fixable filter errors to 400 and everything
// else to a 500 whose body never carries database internals.
func writeRedactAuditError(c *gin.Context, err error) {
	if errors.Is(err, op.ErrRedactQueryInvalid) {
		message := strings.TrimPrefix(err.Error(), op.ErrRedactQueryInvalid.Error()+": ")
		resp.Error(c, http.StatusBadRequest, message)
		return
	}
	resp.Error(c, http.StatusInternalServerError, "redact audit query failed")
}

func redactAuditQueryInt(c *gin.Context, name string, fallback int) (int, bool) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, name+" must be an integer")
		return 0, false
	}
	return value, true
}

func redactAuditQueryInt64(c *gin.Context, name string, fallback int64) (int64, bool) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, name+" must be an integer")
		return 0, false
	}
	return value, true
}
