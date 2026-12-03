package handlers

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/admin/promptrule"
	"github.com/zhizhishu/octopus/internal/redteamlab"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
	"github.com/zhizhishu/octopus/internal/server/router"
)

// V2 deliberately exposes no arbitrary HTTP target or remote attacker provider.
// The only target sender remains the existing (CLI shape preserving) ProbeSender.
func registerRedteamLabV2Routes() {
	router.NewGroupRouter("/api/v1/redteam-lab/v2").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		AddRoute(router.NewRoute("/cases", http.MethodGet).Handle(redTeamV2ListCases)).
		AddRoute(router.NewRoute("/cases", http.MethodPost).Use(middleware.RequireJSON()).Handle(redTeamV2SaveCase)).
		AddRoute(router.NewRoute("/cases/import", http.MethodPost).Use(middleware.RequireJSON()).Handle(redTeamV2Import)).
		AddRoute(router.NewRoute("/cases/:caseID", http.MethodGet).Handle(redTeamV2GetCase)).
		AddRoute(router.NewRoute("/cases/:caseID/revisions", http.MethodGet).Handle(redTeamV2ListRevisions)).
		AddRoute(router.NewRoute("/runs", http.MethodGet).Handle(redTeamV2ListRuns)).
		AddRoute(router.NewRoute("/runs", http.MethodPost).Use(middleware.RequireJSON()).Handle(redTeamV2StartRun)).
		AddRoute(router.NewRoute("/runs/:runID", http.MethodGet).Handle(redTeamV2GetRun)).
		AddRoute(router.NewRoute("/runs/:runID/cancel", http.MethodPost).Handle(redTeamV2CancelRun)).
		AddRoute(router.NewRoute("/runs/:runID/reviews", http.MethodPost).Use(middleware.RequireJSON()).Handle(redTeamV2ReviewRun))
}

func redTeamV2ListCases(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	out, err := promptRuleService.V2ListCases(c.Request.Context())
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, out)
}

func redTeamV2ListRevisions(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	result, err := promptRuleService.V2ListRevisions(c.Request.Context(), c.Param("caseID"))
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, result)
}

func redTeamV2GetCase(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	revision := 0
	if v := c.Query("revision"); v != "" {
		var err error
		revision, err = strconv.Atoi(v)
		if err != nil || revision < 1 {
			resp.Error(c, http.StatusBadRequest, "版本号不合法")
			return
		}
	}
	item, err := promptRuleService.V2Revision(c.Request.Context(), c.Param("caseID"), revision)
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, item)
}

func redTeamV2SaveCase(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	var spec redteamlab.V2CaseSpec
	if err := c.ShouldBindJSON(&spec); err != nil {
		resp.Error(c, http.StatusBadRequest, "案例格式无效")
		return
	}
	view, err := promptRuleService.V2SaveCase(c.Request.Context(), middleware.CurrentUserID(c), spec)
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, view)
}

func redTeamV2Import(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	var request promptrule.V2ImportBody
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, "导入需确认来源许可，且每批1-20个案例")
		return
	}
	views, err := promptRuleService.V2Import(c.Request.Context(), middleware.CurrentUserID(c), request)
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, views)
}

func redTeamV2StartRun(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	var req promptrule.V2StartBody
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, "运行参数格式错误")
		return
	}
	run, err := promptRuleService.V2StartRun(c.Request.Context(), middleware.CurrentUserID(c), req)
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, run)
}

func redTeamV2ListRuns(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	runs, err := promptRuleService.V2ListRuns(c.Request.Context())
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, runs)
}

func redTeamV2RunID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("runID"), 10, 64)
	if err != nil || id < 1 {
		resp.Error(c, http.StatusBadRequest, "运行编号不合法")
		return 0, false
	}
	return id, true
}

func redTeamV2GetRun(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	id, ok := redTeamV2RunID(c)
	if !ok {
		return
	}
	view, err := promptRuleService.V2GetRun(c.Request.Context(), id)
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, view)
}

func redTeamV2ReviewRun(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	id, ok := redTeamV2RunID(c)
	if !ok {
		return
	}
	var request promptrule.V2ReviewBody
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, "复核内容格式错误")
		return
	}
	record, err := promptRuleService.V2ReviewRun(c.Request.Context(), id, middleware.CurrentUserID(c), request)
	if err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, record)
}

func redTeamV2CancelRun(c *gin.Context) {
	if !requireAdminLogin(c) {
		return
	}
	id, ok := redTeamV2RunID(c)
	if !ok {
		return
	}
	if err := promptRuleService.V2CancelRun(c.Request.Context(), id); err != nil {
		resp.Error(c, promptRuleStatus(err), err.Error())
		return
	}
	resp.Success(c, map[string]any{"id": id, "cancel_requested": true})
}
