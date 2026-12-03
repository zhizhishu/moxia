package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/admin/promptrule"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/server/router"
)

var promptRuleService = promptrule.New()

func registerPromptRuleRoutes() {
	router.NewGroupRouter("/api/v1/prompt-rule").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		Use(middleware.RequireJSON()).
		AddRoute(router.NewRoute("/list", http.MethodGet).Handle(listPromptRules)).
		AddRoute(router.NewRoute("/create", http.MethodPost).Handle(createPromptRule)).
		AddRoute(router.NewRoute("/update", http.MethodPost).Handle(updatePromptRule)).
		AddRoute(router.NewRoute("/delete", http.MethodPost).Handle(deletePromptRule)).
		AddRoute(router.NewRoute("/toggle", http.MethodPost).Handle(togglePromptRule)).
		AddRoute(router.NewRoute("/reorder", http.MethodPost).Handle(reorderPromptRules)).
		AddRoute(router.NewRoute("/preview", http.MethodPost).Handle(previewPromptRules))
}

// promptRuleStatus translates service failures without owning business decisions.
func promptRuleStatus(err error) int {
	switch promptrule.Kind(err) {
	case promptrule.Invalid:
		return http.StatusBadRequest
	case promptrule.NotFound:
		return http.StatusNotFound
	case promptrule.Forbidden:
		return http.StatusForbidden
	case promptrule.Conflict:
		return http.StatusConflict
	case promptrule.Upstream:
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

func listPromptRules(c *gin.Context) {
	rules, err := promptRuleService.List(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, rules)
}

func createPromptRule(c *gin.Context) {
	var rule model.PromptRule
	if err := c.ShouldBindJSON(&rule); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := promptRuleService.Create(c.Request.Context(), &rule); err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, rule)
}

func updatePromptRule(c *gin.Context) {
	var rule model.PromptRule
	if err := c.ShouldBindJSON(&rule); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	// 完整覆盖式更新：定位只认 body 里的 id；created_at 保留（body 不可伪造），
	// updated_at 由服务端推进。
	if err := promptRuleService.Update(c.Request.Context(), &rule); err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, rule)
}

func deletePromptRule(c *gin.Context) {
	var req struct {
		ID int `json:"id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := promptRuleService.Delete(c.Request.Context(), req.ID); err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, nil)
}

func togglePromptRule(c *gin.Context) {
	var req struct {
		ID      int  `json:"id"`
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := promptRuleService.Toggle(c.Request.Context(), req.ID, req.Enabled); err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, req)
}

func reorderPromptRules(c *gin.Context) {
	var req struct {
		IDs []int `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := promptRuleService.Reorder(c.Request.Context(), req.IDs); err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, req)
}

// previewPromptRule 是提示词页的一次性预览：body 是模拟请求，返回最终文本与来源段。
// 管理员只是把它当一条模拟规则的 is_admin 参与 Evaluate 匹配，不牵涉鉴权判定。
func previewPromptRules(c *gin.Context) {
	var req struct {
		PlanID       int    `json:"plan_id"`
		Model        string `json:"model"`
		ChannelID    int    `json:"channel_id"`
		IsAdmin      bool   `json:"is_admin"`
		ClientSystem string `json:"client_system"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	result, err := promptRuleService.Preview(c.Request.Context(), promptrule.PreviewRequest(req))
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, result)
}
