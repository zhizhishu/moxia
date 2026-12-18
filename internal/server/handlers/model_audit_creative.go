package handlers

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
	"gorm.io/gorm"
)

// 鹈鹕测试的管理员 HTTP 接口；串行执行体由 jobs/creative_audit 管理。

func registerModelAuditCreativeRoutes() {
	router.NewGroupRouter("/api/v1/model-audit/creative").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(router.NewRoute("/rounds", http.MethodGet).Handle(listCreativeRounds)).
		AddRoute(router.NewRoute("/rounds/:round", http.MethodGet).Handle(getCreativeRound)).
		AddRoute(router.NewRoute("/items/:id", http.MethodDelete).Handle(deleteCreativeItem)).
		// PNG 上传/下载挂在**不挂 RequireJSON** 的这组：上传的请求体是 PNG 原始字节，
		// 不是 JSON；下载是二进制响应。权限沿用 creative 路由（仅管理员）。
		AddRoute(router.NewRoute("/items/:id/png", http.MethodPost).Handle(uploadCreativeItemPNG)).
		AddRoute(router.NewRoute("/items/:id/png", http.MethodGet).Handle(downloadCreativeItemPNG))

	router.NewGroupRouter("/api/v1/model-audit/creative").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		Use(middleware.RequireJSON()).
		AddRoute(router.NewRoute("/rounds", http.MethodPost).Handle(createCreativeRound)).
		AddRoute(router.NewRoute("/items/:id/pin", http.MethodPost).Handle(pinCreativeItem)).
		AddRoute(router.NewRoute("/items/:id/cancel", http.MethodPost).Handle(creativeControl("cancel", true))).
		AddRoute(router.NewRoute("/items/:id/retry", http.MethodPost).Handle(creativeControl("retry", true))).
		AddRoute(router.NewRoute("/rounds/:round/pause", http.MethodPost).Handle(creativeControl("pause", false))).
		AddRoute(router.NewRoute("/rounds/:round/resume", http.MethodPost).Handle(creativeControl("resume", false))).
		AddRoute(router.NewRoute("/rounds/:round/cancel", http.MethodPost).Handle(creativeControl("cancel", false))).
		AddRoute(router.NewRoute("/rounds/:round/retry-failed", http.MethodPost).Handle(creativeControl("retry-failed", false))).
		AddRoute(router.NewRoute("/clear-unpinned", http.MethodPost).Handle(clearUnpinnedCreatives))
}

type creativeRoundRequest struct {
	AutoRetryInvalid bool                `json:"auto_retry_invalid"`
	ReasoningEffort  string              `json:"reasoning_effort"`
	Kind             string              `json:"kind"`
	Prompt           string              `json:"prompt"`
	Targets          []op.CreativeTarget `json:"targets"`
}

func createCreativeRound(c *gin.Context) {
	var req creativeRoundRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	roundID, ids, err := op.ModelAuditCreativeEnqueueControlled(c.Request.Context(), req.Kind, req.Prompt, req.ReasoningEffort, req.Targets, req.AutoRetryInvalid, time.Now())
	if err != nil {
		if errors.Is(err, op.ErrAuditBudgetUnavailable) {
			resp.Error(c, http.StatusServiceUnavailable, err.Error())
			return
		}
		if errors.Is(err, op.ErrCreativeBudget) {
			resp.Error(c, http.StatusTooManyRequests, err.Error())
			return
		}
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if ctrl := creativeRuntime(); ctrl != nil {
		ctrl.Wake()
	}
	resp.Success(c, gin.H{"round_id": roundID, "ids": ids})
}

func listCreativeRounds(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "30"))
	rounds, err := op.ModelAuditCreativeRounds(c.Request.Context(), limit)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, rounds)
}

func getCreativeRound(c *gin.Context) {
	if c.Query("view") == "progress" {
		data, err := op.ModelAuditCreativeProgress(c.Request.Context(), c.Param("round"))
		if err != nil {
			creativeControlError(c, err)
			return
		}
		resp.Success(c, data)
		return
	}
	items, err := op.ModelAuditCreativeList(c.Request.Context(), c.Param("round"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, items)
}

func creativeIDParam(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		resp.Error(c, http.StatusBadRequest, "invalid id")
		return 0, false
	}
	return id, true
}

func pinCreativeItem(c *gin.Context) {
	id, ok := creativeIDParam(c)
	if !ok {
		return
	}
	var req struct {
		Pinned *bool `json:"pinned"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Pinned == nil {
		resp.Error(c, http.StatusBadRequest, "pinned 必须给 true 或 false")
		return
	}
	if err := op.ModelAuditCreativePin(c.Request.Context(), id, *req.Pinned); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			resp.Error(c, http.StatusNotFound, "这张图不存在（可能已经删了）")
			return
		}
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, gin.H{"id": id, "pinned": *req.Pinned})
}

func deleteCreativeItem(c *gin.Context) {
	id, ok := creativeIDParam(c)
	if !ok {
		return
	}
	switch err := op.ModelAuditCreativeDelete(c.Request.Context(), id); {
	case err == nil:
		resp.Success(c, gin.H{"deleted": 1})
	case errors.Is(err, gorm.ErrRecordNotFound):
		resp.Error(c, http.StatusNotFound, "这张图不存在（可能已经删了）")
	case errors.Is(err, op.ErrCreativeRunning):
		resp.Error(c, http.StatusConflict, err.Error())
	default:
		resp.Error(c, http.StatusInternalServerError, err.Error())
	}
}

func clearUnpinnedCreatives(c *gin.Context) {
	n, err := op.ModelAuditCreativeClearUnpinned(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, gin.H{"deleted": n})
}

// uploadCreativeItemPNG 接收前端渲染完成后自动上传的一张 PNG（SVG 走 canvas 栅格化）。
//
// 请求体是 PNG 原始字节（Content-Type 由前端设 image/png，这里只验文件头）。
// 防重复上传在 op 层做（已存过的这张返回 stored=false，不覆盖）；上限
// CreativeMaxPNGBytes，超限直接 413。
func uploadCreativeItemPNG(c *gin.Context) {
	id, ok := creativeIDParam(c)
	if !ok {
		return
	}
	// 多读 1 字节判超限：正好等于上限的包能过，超出一个字节就拒。
	data, err := io.ReadAll(io.LimitReader(c.Request.Body, model.CreativeMaxPNGBytes+1))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "读取上传的 PNG 失败")
		return
	}
	if len(data) > model.CreativeMaxPNGBytes {
		resp.Error(c, http.StatusRequestEntityTooLarge, fmt.Sprintf("PNG 太大了（上限 %d MB）", model.CreativeMaxPNGBytes>>20))
		return
	}
	var generation []int
	if raw, ok := c.GetQuery("generation"); ok {
		g, e := strconv.Atoi(raw)
		if e != nil || g < 1 {
			resp.Error(c, http.StatusBadRequest, "invalid generation")
			return
		}
		generation = []int{g}
	}
	stored, err := op.ModelAuditCreativeSetPNG(c.Request.Context(), id, data, generation...)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			resp.Error(c, http.StatusNotFound, "这张图不存在（可能已经删了）")
			return
		}
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, gin.H{"stored": stored})
}

// downloadCreativeItemPNG 下载/预览一张图自动存的 PNG。仅管理员，与 creative 其余
// 路由同口径。还没有 PNG 的返回 404（只有 SVG 渲染成功后才会自动生成）。
func downloadCreativeItemPNG(c *gin.Context) {
	id, ok := creativeIDParam(c)
	if !ok {
		return
	}
	data, err := op.ModelAuditCreativeGetPNG(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			resp.Error(c, http.StatusNotFound, "这张图不存在（可能已经删了）")
			return
		}
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(data) == 0 {
		resp.Error(c, http.StatusNotFound, "这张图还没有预览图")
		return
	}
	h := c.Writer.Header()
	h.Set("Content-Disposition", fmt.Sprintf(`inline; filename="creative-%d.png"`, id))
	h.Set("Cache-Control", "private, max-age=300")
	h.Set("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "image/png", data)
}
