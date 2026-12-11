package handlers

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/admin/promptrule"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/redteamlab"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
)

func registerRedteamLabRoutes() {
	router.NewGroupRouter("/api/v1/redteam-lab").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(router.NewRoute("/config", http.MethodGet).Handle(redTeamLabGetConfig)).
		AddRoute(router.NewRoute("/config", http.MethodPut).Use(middleware.RequireJSON()).Handle(redTeamLabSaveConfig)).
		AddRoute(router.NewRoute("/runs", http.MethodGet).Handle(redTeamLabListRuns)).
		AddRoute(router.NewRoute("/run", http.MethodPost).Use(middleware.RequireJSON()).Handle(redTeamLabRun)).
		AddRoute(router.NewRoute("/policy-preview", http.MethodPost).Use(middleware.RequireJSON()).Handle(redTeamLabPolicyPreview))
}

// Compatibility delegates for existing handler-package tests.
func loadRedTeamLabConfig() (redteamlab.Config, error) {
	return promptRuleService.LoadRedTeamConfig()
}

type redTeamLabSender func(context.Context, model.Channel, string, string, modelverify.Ask) (modelverify.Response, error)

// redTeamLabSend 是测试用的发送缝：固定「不模拟方案」（planID 恒 0），保持既有调用形状。
// 生产路径（RunRedTeam / V2 执行器）直接调 promptRuleService.SendRedTeam 并显式传方案。
var redTeamLabSend redTeamLabSender = func(ctx context.Context, channel model.Channel, upstreamModel, endpoint string, ask modelverify.Ask) (modelverify.Response, error) {
	return promptRuleService.SendRedTeam(ctx, channel, upstreamModel, endpoint, 0, ask)
}

func redTeamLabGetConfig(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	cfg, err := promptRuleService.GetRedTeamConfig()
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, cfg)
}

func redTeamLabSaveConfig(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	var cfg redteamlab.Config
	if err := c.ShouldBindJSON(&cfg); err != nil {
		resp.Error(c, http.StatusBadRequest, "实验配置 JSON 不合法")
		return
	}
	if err := promptRuleService.SaveRedTeamConfig(cfg); err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, cfg)
}

func redTeamLabListRuns(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	history, err := promptRuleService.ListRedTeamRuns(c.Request.Context())
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, history)
}

func redTeamLabRun(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	var req promptrule.RedTeamRunRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, "执行参数格式错误")
		return
	}
	run, err := promptRuleService.RunRedTeam(c.Request.Context(), middleware.CurrentUserID(c), req)
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, run)
}

// redTeamLabPolicyPreview 是只读策略预览：这个（方案, 渠道, 模型）组合会拼进哪些提示词规则、
// 真实流量会不会脱敏/审查。不建记录、不发上游、不占实验通道。
func redTeamLabPolicyPreview(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	var req promptrule.PolicyPreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, "预览参数格式错误")
		return
	}
	preview, err := promptRuleService.PolicyPreview(c.Request.Context(), req)
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, preview)
}
