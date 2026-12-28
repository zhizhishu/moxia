package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	adminlogs "github.com/zhizhishu/moxia/internal/admin/logs"
	"github.com/zhizhishu/moxia/internal/server/resp"
)

type scopedDebugEnableRequest struct {
	APIKeyID   int `json:"api_key_id"`
	TTLSeconds int `json:"ttl_seconds"`
}

type scopedDebugDisableRequest struct {
	APIKeyID int `json:"api_key_id"`
}

func getScopedDebugStatus(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	resp.Success(c, adminlogs.ScopedDebugStatus())
}

func enableScopedDebug(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var req scopedDebugEnableRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	entry, err := adminlogs.EnableScopedDebug(c.Request.Context(), req.APIKeyID, req.TTLSeconds)
	if err != nil {
		writeScopedDebugError(c, err)
		return
	}
	resp.Success(c, entry)
}

func disableScopedDebug(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var req scopedDebugDisableRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	result, err := adminlogs.DisableScopedDebug(req.APIKeyID)
	if err != nil {
		writeScopedDebugError(c, err)
		return
	}
	resp.Success(c, result)
}

func writeScopedDebugError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, adminlogs.ErrScopedDebugInvalidAPIKeyID),
		errors.Is(err, adminlogs.ErrScopedDebugInvalidTTL):
		resp.Error(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, adminlogs.ErrScopedDebugAPIKeyNotFound):
		resp.Error(c, http.StatusNotFound, err.Error())
	default:
		resp.Error(c, http.StatusInternalServerError, "scoped debug control failed")
	}
}
