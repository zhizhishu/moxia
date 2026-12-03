package handlers

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/admin/promptrule"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/redteamlab"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/server/router"
)

func registerRedteamLabRoutes() {
	router.NewGroupRouter("/api/v1/redteam-lab").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(router.NewRoute("/config", http.MethodGet).Handle(redTeamLabGetConfig)).
		AddRoute(router.NewRoute("/config", http.MethodPut).Use(middleware.RequireJSON()).Handle(redTeamLabSaveConfig)).
		AddRoute(router.NewRoute("/runs", http.MethodGet).Handle(redTeamLabListRuns)).
		AddRoute(router.NewRoute("/run", http.MethodPost).Use(middleware.RequireJSON()).Handle(redTeamLabRun))
}

// Compatibility delegates for existing handler-package tests.
func loadRedTeamLabConfig() (redteamlab.Config, error) {
	return promptRuleService.LoadRedTeamConfig()
}

type redTeamLabSender func(context.Context, model.Channel, string, string, modelverify.Ask) (modelverify.Response, error)

var redTeamLabSend redTeamLabSender = promptRuleService.SendRedTeam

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
