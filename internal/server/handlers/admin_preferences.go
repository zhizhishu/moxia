package handlers

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/assistant"
	"github.com/zhizhishu/moxia/internal/admin/audit"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"gorm.io/gorm"
)

func privateDataError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		resp.Error(c, http.StatusNotFound, "记录不存在或已过期")
	case errors.Is(err, audit.ErrReviewInput), errors.Is(err, assistant.ErrPreference), errors.Is(err, assistant.ErrPreferenceLimit):
		resp.Error(c, http.StatusBadRequest, err.Error())
	default:
		resp.Error(c, http.StatusInternalServerError, "暂时无法读取或保存，请稍后再试")
	}
}

func privateAdminID(c *gin.Context) int {
	c.Header("Cache-Control", "no-store")
	if !requireAdminLogin(c) {
		return 0
	}
	id := middleware.CurrentUserID(c)
	if id <= 0 {
		resp.Error(c, http.StatusForbidden, "请重新登录")
		return 0
	}
	return id
}

func privateParamID(c *gin.Context) uint {
	id, err := strconv.ParseUint(c.Param("id"), 10, 63)
	if err != nil || id == 0 || uint64(uint(id)) != id {
		resp.Error(c, http.StatusBadRequest, "记录编号无效")
		return 0
	}
	return uint(id)
}

func listAssistantMemories(c *gin.Context) {
	adminID := privateAdminID(c)
	if adminID == 0 {
		return
	}
	items, err := assistant.ListMemories(c.Request.Context(), adminID, c.Query("scope"))
	if err != nil {
		privateDataError(c, err)
		return
	}
	resp.Success(c, gin.H{"items": items})
}

func saveAssistantMemory(c *gin.Context) {
	adminID := privateAdminID(c)
	if adminID == 0 {
		return
	}
	var req struct {
		ID    uint   `json:"id"`
		Scope string `json:"scope"`
		Text  string `json:"text"`
	}
	if err := bindAssistantJSON(c, &req, 4<<10); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	item, err := assistant.SaveMemory(c.Request.Context(), adminID, req.Scope, req.ID, req.Text)
	if err != nil {
		privateDataError(c, err)
		return
	}
	resp.Success(c, item)
}

func forgetAssistantMemory(c *gin.Context) {
	adminID := privateAdminID(c)
	if adminID == 0 {
		return
	}
	id := privateParamID(c)
	if id == 0 {
		return
	}
	if err := assistant.ForgetMemory(c.Request.Context(), adminID, id); err != nil {
		privateDataError(c, err)
		return
	}
	resp.Success(c, gin.H{"deleted": true})
}

func getAuditReview(c *gin.Context) {
	adminID := privateAdminID(c)
	if adminID == 0 {
		return
	}
	id := privateParamID(c)
	if id == 0 {
		return
	}
	item, err := audit.Review(c.Request.Context(), adminID, id)
	if err != nil {
		privateDataError(c, err)
		return
	}
	resp.Success(c, item)
}

func saveAuditReview(c *gin.Context) {
	adminID := privateAdminID(c)
	if adminID == 0 {
		return
	}
	var req struct {
		RecordID uint    `json:"record_id"`
		Label    *string `json:"label"`
		Note     string  `json:"note"`
	}
	if err := bindAssistantJSON(c, &req, 4<<10); err != nil || req.Label == nil {
		resp.Error(c, http.StatusBadRequest, "请提交复核结论")
		return
	}
	item, err := audit.SaveReview(c.Request.Context(), adminID, req.RecordID, *req.Label, req.Note)
	if err != nil {
		privateDataError(c, err)
		return
	}
	resp.Success(c, item)
}
