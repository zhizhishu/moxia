package handlers

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/server/resp"
)

// 「Key 显式持有档」的模型边界：档内没有这个模型就是 404，档内有模型但没有可用成员渠道是
// 503，和聊天入口（internal/relay/access_plan.go 的 selectRouteGroup）一字不差。
//
// 只对**显式持有**的档生效（Key 自己绑定了这一档、主人当前也授予、档启用）：空绑定推导出来
// 的主人主档 / 站点默认不是管理员给的范围，收窄成硬边界会把存量请求全打成 404。
// 解析不出档（没有方案语义的路由、或解析失败）同样不动——那属于既有语义，不在这里改判。
func enforceHeldPlanModel(c *gin.Context, apiKeyID int, requestModel string) bool {
	plan := heldRequestAccessPlan(c, apiKeyID)
	if plan == nil {
		return true
	}
	ctx := c.Request.Context()
	held, err := op.AccessPlanExplicitlyHeldByKey(apiKeyID, plan.ID, ctx)
	if err != nil {
		resp.OpenAIError(c, http.StatusInternalServerError, "server_error", "access_plan_unavailable",
			"failed to resolve the access plan of this api key")
		return false
	}
	if !held {
		return true
	}
	group, rule, ok, err := op.AccessPlanGroupForModel(plan, requestModel, ctx)
	if err != nil {
		resp.OpenAIError(c, http.StatusInternalServerError, "server_error", "access_plan_unavailable",
			"failed to resolve the access plan members for the requested model")
		return false
	}
	if ok && len(group.Items) > 0 {
		return true
	}
	if rule != nil {
		// 档内认得这个模型，但这一档此刻没有可用成员渠道。
		resp.OpenAIError(c, http.StatusServiceUnavailable, "server_error", "no_available_channel",
			"the requested model has no available channel in this plan")
		return false
	}
	resp.OpenAIError(c, http.StatusNotFound, "invalid_request_error", "model_not_found",
		"the requested model is not available in this plan")
	return false
}

// heldRequestAccessPlan 取这次请求的档：优先用限速闸门在鉴权出口已经解析过的那一份（授权、
// 计数与实际处理共用一次解析），拿不到就按严格口径自己解析（与 relay 同源）。
func heldRequestAccessPlan(c *gin.Context, apiKeyID int) *model.AccessPlan {
	if apiKeyID <= 0 || c == nil || c.Request == nil {
		return nil
	}
	if resolution, ok := middleware.AccessPlanResolutionOf(c); ok && resolution.APIKeyID == apiKeyID {
		if resolution.Err != nil {
			return nil
		}
		return resolution.Plan
	}
	header := strings.TrimSpace(c.GetHeader("X-Octopus-Plan"))
	if header == "" {
		header = strings.TrimSpace(c.GetHeader("X-Octopus-Group"))
	}
	plan, err := op.AccessPlanSelectStrict(apiKeyID, header, c.Request.Context())
	if err != nil {
		return nil
	}
	return plan
}
