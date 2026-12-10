package handlers

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/zhizhishu/moxia/internal/admin/account"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/server/resp"
	"github.com/zhizhishu/moxia/internal/server/router"
)

func registerAccessPlanRoutes() {
	router.NewGroupRouter("/api/v1/access-plan").
		Use(middleware.Auth()).
		Use(middleware.AdminOnly()).
		Use(middleware.RequireJSON()).
		AddRoute(router.NewRoute("/list", http.MethodGet).Handle(listAccessPlans)).
		AddRoute(router.NewRoute("/route-profile/list", http.MethodGet).Handle(listAccessRouteProfiles)).
		AddRoute(router.NewRoute("/billing-profile/list", http.MethodGet).Handle(listAccessBillingProfiles)).
		AddRoute(router.NewRoute("/create", http.MethodPost).Handle(createAccessPlan)).
		AddRoute(router.NewRoute("/update", http.MethodPost).Handle(updateAccessPlan)).
		AddRoute(router.NewRoute("/member-channels/update", http.MethodPost).Handle(updateAccessPlanMemberChannels)).
		AddRoute(router.NewRoute("/prompt/update", http.MethodPost).Handle(updateAccessPlanPrompt)).
		AddRoute(router.NewRoute("/route-prompt/update", http.MethodPost).Handle(updateAccessPlanRoutePrompt)).
		AddRoute(router.NewRoute("/delete/:id", http.MethodDelete).Handle(deleteAccessPlan)).
		AddRoute(router.NewRoute("/route-profile/create", http.MethodPost).Handle(createAccessRouteProfile)).
		AddRoute(router.NewRoute("/route-profile/update", http.MethodPost).Handle(updateAccessRouteProfile)).
		AddRoute(router.NewRoute("/route-profile/delete/:id", http.MethodDelete).Handle(deleteAccessRouteProfile)).
		AddRoute(router.NewRoute("/route-rule/create", http.MethodPost).Handle(createAccessRouteRule)).
		AddRoute(router.NewRoute("/route-rule/update", http.MethodPost).Handle(updateAccessRouteRule)).
		AddRoute(router.NewRoute("/route-rule/delete/:id", http.MethodDelete).Handle(deleteAccessRouteRule)).
		AddRoute(router.NewRoute("/route-target/create", http.MethodPost).Handle(createAccessRouteTarget)).
		AddRoute(router.NewRoute("/route-target/update", http.MethodPost).Handle(updateAccessRouteTarget)).
		AddRoute(router.NewRoute("/route-target/delete/:id", http.MethodDelete).Handle(deleteAccessRouteTarget)).
		AddRoute(router.NewRoute("/billing-profile/create", http.MethodPost).Handle(createAccessBillingProfile)).
		AddRoute(router.NewRoute("/billing-profile/update", http.MethodPost).Handle(updateAccessBillingProfile)).
		AddRoute(router.NewRoute("/billing-profile/delete/:id", http.MethodDelete).Handle(deleteAccessBillingProfile)).
		AddRoute(router.NewRoute("/billing-rule/update", http.MethodPost).Handle(updateAccessBillingRules)).
		AddRoute(router.NewRoute("/billing-model-rule/create", http.MethodPost).Handle(createAccessBillingModelRule)).
		AddRoute(router.NewRoute("/billing-model-rule/update", http.MethodPost).Handle(updateAccessBillingModelRule)).
		AddRoute(router.NewRoute("/billing-model-rule/delete/:id", http.MethodDelete).Handle(deleteAccessBillingModelRule)).
		AddRoute(router.NewRoute("/apikey/:id/bind", http.MethodPost).Handle(bindAPIKeyAccessPlans))
}

func listAccessPlans(c *gin.Context) {
	plans, err := op.AccessPlanList(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, plans)
}

func listAccessRouteProfiles(c *gin.Context) {
	profiles, err := op.AccessRouteProfileList(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, profiles)
}

func listAccessBillingProfiles(c *gin.Context) {
	profiles, err := op.AccessBillingProfileList(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, profiles)
}

// billingMultiplierPatch 只认请求体里显式出现的倍率字段：指针 nil = 这次没发。
// 创建入口没发就不写这一列（新 profile 本来就是 1，共享 profile 保持原值）；更新入口没发是
// 400 —— 整行 Save 把没发的字段写成 1 等于悄悄改账单。显式值一律过 op.ValidateBillingMultiplier。
type billingMultiplierPatch struct {
	DefaultMultiplier *float64 `json:"default_multiplier"`
	Multiplier        *float64 `json:"multiplier"`
}

// billingErrorStatus 把「倍率 / 方案层四档限速校验失败」映射成 400；其它持久化错误仍是 500。
func billingErrorStatus(err error) int {
	if errors.Is(err, op.ErrInvalidAccessPlanMultiplier) || errors.Is(err, op.ErrInvalidAccessPlanRequestLimit) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func createAccessPlan(c *gin.Context) {
	var plan model.AccessPlan
	if err := c.ShouldBindBodyWith(&plan, binding.JSON); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	// 倍率只认指针：JSON 省略就不写库（op 侧 0 = 没发，共享 profile 的现有值不动，
	// 生效倍率由 op 回填进响应）；显式值先在这里过统一校验 —— 直接 op 调用把 0 当「没发」，
	// 显式 0 不能漏成 200，非法一律 400。
	var patch billingMultiplierPatch
	_ = c.ShouldBindBodyWith(&patch, binding.JSON)
	if patch.DefaultMultiplier != nil {
		if err := op.ValidateBillingMultiplier(*patch.DefaultMultiplier); err != nil {
			resp.Error(c, billingErrorStatus(err), err.Error())
			return
		}
		plan.DefaultMultiplier = *patch.DefaultMultiplier
	}
	if err := op.AccessPlanCreate(&plan, c.Request.Context()); err != nil {
		resp.Error(c, billingErrorStatus(err), err.Error())
		return
	}
	scheduleAccessPlanChannelSync()
	resp.Success(c, plan)
}

func updateAccessPlan(c *gin.Context) {
	var plan model.AccessPlan
	if err := c.ShouldBindBodyWith(&plan, binding.JSON); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	// 方案保存不动系统提示词；老客户端显式带了提示词字段时，再单独只写那几列（兼容）。
	var patch model.PromptOverridePatch
	_ = c.ShouldBindBodyWith(&patch, binding.JSON)
	// 请求次数限制的四列同理：只认指针（nil = 不改），由下面单独只写这四列；
	// op.AccessPlanUpdate 整行 Save 时一律沿用库里的值，所以部分体不会把覆盖值清成「跟随默认」。
	var limitPatch struct {
		RequestLimitRequests      *int `json:"request_limit_requests"`
		RequestLimitSuccess       *int `json:"request_limit_success"`
		RequestLimitTPM           *int `json:"request_limit_tpm"`
		RequestLimitMaxConcurrent *int `json:"request_limit_max_concurrent"`
	}
	_ = c.ShouldBindBodyWith(&limitPatch, binding.JSON)
	// 倍率也只认指针：显式值（含 0）在写库前先过统一校验 —— SavePlan 会先写 limits 再写方案，
	// 不能等它失败留下半截。JSON 没发就不管（方案保存本身不写计费列）。
	var multiplierPatch billingMultiplierPatch
	_ = c.ShouldBindBodyWith(&multiplierPatch, binding.JSON)
	if multiplierPatch.DefaultMultiplier != nil {
		if err := op.ValidateBillingMultiplier(*multiplierPatch.DefaultMultiplier); err != nil {
			resp.Error(c, billingErrorStatus(err), err.Error())
			return
		}
	}
	if err := account.SavePlan(c.Request.Context(), &plan, patch, limitPatch.RequestLimitRequests, limitPatch.RequestLimitSuccess, limitPatch.RequestLimitTPM, limitPatch.RequestLimitMaxConcurrent); err != nil {
		status := http.StatusInternalServerError
		if account.IsInvalid(err) || errors.Is(err, op.ErrInvalidAccessPlanMultiplier) {
			status = http.StatusBadRequest
		}
		resp.Error(c, status, err.Error())
		return
	}
	scheduleAccessPlanChannelSync()
	resp.Success(c, plan)
}

// updateAccessPlanPrompt: 提示词页保存方案层系统提示词，只写提示词三列。
func updateAccessPlanPrompt(c *gin.Context) {
	var req struct {
		ID int `json:"id"`
		model.PromptOverridePatch
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	plan, err := op.AccessPlanUpdatePrompt(req.ID, req.PromptOverridePatch, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, plan)
}

// updateAccessPlanRoutePrompt: 提示词页保存某个方案里某个请求模型（路由）的系统提示词，只写提示词三列。
func updateAccessPlanRoutePrompt(c *gin.Context) {
	var req struct {
		AccessPlanID int    `json:"access_plan_id"`
		RequestModel string `json:"request_model"`
		model.PromptOverridePatch
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	plan, err := op.AccessPlanUpdateRoutePrompt(req.AccessPlanID, req.RequestModel, req.PromptOverridePatch, c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, plan)
}

func deleteAccessPlan(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if err := op.AccessPlanDelete(id, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func createAccessRouteProfile(c *gin.Context) {
	var profile model.AccessRouteProfile
	if err := c.ShouldBindJSON(&profile); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.AccessRouteProfileCreate(&profile, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, profile)
}

func updateAccessRouteProfile(c *gin.Context) {
	var profile model.AccessRouteProfile
	if err := c.ShouldBindJSON(&profile); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.AccessRouteProfileUpdate(&profile, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, profile)
}

func deleteAccessRouteProfile(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if err := op.AccessRouteProfileDelete(id, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func createAccessRouteRule(c *gin.Context) {
	var rule model.AccessRouteRule
	if err := c.ShouldBindJSON(&rule); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.AccessRouteRuleCreate(&rule, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, rule)
}

func updateAccessRouteRule(c *gin.Context) {
	var rule model.AccessRouteRule
	if err := c.ShouldBindBodyWith(&rule, binding.JSON); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	var patch model.PromptOverridePatch
	_ = c.ShouldBindBodyWith(&patch, binding.JSON)
	if err := account.SaveRouteRule(c.Request.Context(), &rule, patch); err != nil {
		status := http.StatusInternalServerError
		if account.IsInvalid(err) {
			status = http.StatusBadRequest
		}
		resp.Error(c, status, err.Error())
		return
	}
	resp.Success(c, rule)
}

func deleteAccessRouteRule(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if err := op.AccessRouteRuleDelete(id, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func createAccessRouteTarget(c *gin.Context) {
	var target model.AccessRouteTarget
	if err := c.ShouldBindJSON(&target); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.AccessRouteTargetCreate(&target, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, target)
}

func updateAccessRouteTarget(c *gin.Context) {
	var batch struct {
		AccessPlanID int                       `json:"access_plan_id"`
		Targets      []model.AccessRouteTarget `json:"targets"`
	}
	if err := c.ShouldBindBodyWith(&batch, binding.JSON); err == nil && batch.AccessPlanID > 0 {
		plan, err := op.AccessPlanUpdateRouteTargets(batch.AccessPlanID, batch.Targets, c.Request.Context())
		if err != nil {
			resp.Error(c, http.StatusInternalServerError, err.Error())
			return
		}
		resp.Success(c, plan)
		return
	}

	var target model.AccessRouteTarget
	if err := c.ShouldBindBodyWith(&target, binding.JSON); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.AccessRouteTargetUpdate(&target, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, target)
}

func deleteAccessRouteTarget(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if err := op.AccessRouteTargetDelete(id, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func createAccessBillingProfile(c *gin.Context) {
	var profile model.AccessBillingProfile
	if err := c.ShouldBindBodyWith(&profile, binding.JSON); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	// 省略 = 默认 1；显式值（含 0）交给 op 校验，非法一律 400。
	var patch billingMultiplierPatch
	_ = c.ShouldBindBodyWith(&patch, binding.JSON)
	profile.DefaultMultiplier = 1
	if patch.DefaultMultiplier != nil {
		profile.DefaultMultiplier = *patch.DefaultMultiplier
	}
	if err := op.AccessBillingProfileCreate(&profile, c.Request.Context()); err != nil {
		resp.Error(c, billingErrorStatus(err), err.Error())
		return
	}
	resp.Success(c, profile)
}

func updateAccessBillingProfile(c *gin.Context) {
	var profile model.AccessBillingProfile
	if err := c.ShouldBindBodyWith(&profile, binding.JSON); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	// 更新是整行 Save：没发倍率就报错，不再猜一个 1（以前会静默改成 1）。
	var patch billingMultiplierPatch
	_ = c.ShouldBindBodyWith(&patch, binding.JSON)
	if patch.DefaultMultiplier == nil {
		resp.Error(c, http.StatusBadRequest, "default_multiplier is required")
		return
	}
	profile.DefaultMultiplier = *patch.DefaultMultiplier
	if err := op.AccessBillingProfileUpdate(&profile, c.Request.Context()); err != nil {
		resp.Error(c, billingErrorStatus(err), err.Error())
		return
	}
	resp.Success(c, profile)
}

func deleteAccessBillingProfile(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if err := op.AccessBillingProfileDelete(id, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func updateAccessBillingRules(c *gin.Context) {
	var req struct {
		AccessPlanID      int                            `json:"access_plan_id" binding:"required"`
		DefaultMultiplier *float64                       `json:"default_multiplier"`
		Rules             []model.AccessBillingModelRule `json:"rules"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	// 整表保存的默认倍率必填：没发就 400（以前当 0，静默写成 1）。
	if req.DefaultMultiplier == nil {
		resp.Error(c, http.StatusBadRequest, "default_multiplier is required")
		return
	}
	plan, err := op.AccessPlanUpdateBillingRules(req.AccessPlanID, *req.DefaultMultiplier, req.Rules, c.Request.Context())
	if err != nil {
		resp.Error(c, billingErrorStatus(err), err.Error())
		return
	}
	resp.Success(c, plan)
}

func createAccessBillingModelRule(c *gin.Context) {
	var rule model.AccessBillingModelRule
	if err := c.ShouldBindBodyWith(&rule, binding.JSON); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	var patch billingMultiplierPatch
	_ = c.ShouldBindBodyWith(&patch, binding.JSON)
	rule.Multiplier = 1
	if patch.Multiplier != nil {
		rule.Multiplier = *patch.Multiplier
	}
	if err := op.AccessBillingModelRuleCreate(&rule, c.Request.Context()); err != nil {
		resp.Error(c, billingErrorStatus(err), err.Error())
		return
	}
	resp.Success(c, rule)
}

func updateAccessBillingModelRule(c *gin.Context) {
	var rule model.AccessBillingModelRule
	if err := c.ShouldBindBodyWith(&rule, binding.JSON); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	var patch billingMultiplierPatch
	_ = c.ShouldBindBodyWith(&patch, binding.JSON)
	if patch.Multiplier == nil {
		resp.Error(c, http.StatusBadRequest, "multiplier is required")
		return
	}
	rule.Multiplier = *patch.Multiplier
	if err := op.AccessBillingModelRuleUpdate(&rule, c.Request.Context()); err != nil {
		resp.Error(c, billingErrorStatus(err), err.Error())
		return
	}
	resp.Success(c, rule)
}

func deleteAccessBillingModelRule(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	if err := op.AccessBillingModelRuleDelete(id, c.Request.Context()); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func bindAPIKeyAccessPlans(c *gin.Context) {
	apiKeyID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	var req struct {
		AccessPlanIDs       []int `json:"access_plan_ids" binding:"required"`
		DefaultAccessPlanID int   `json:"default_access_plan_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	apiKey, err := account.BindKeyPlans(c.Request.Context(), apiKeyID, req.AccessPlanIDs, req.DefaultAccessPlanID)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, apiKey)
}
