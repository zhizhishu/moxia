package relay

import (
	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/requestctx"
)

// request_audit_plan_scope.go — 让「发包前审查」的 gate 认方案的薄接线（Track 4）。
//
// 审查范围现在有两维：业务渠道 + 访问方案。方案的唯一真值是这次请求**已经解析过**的那
// 一份（鉴权出口 requestctx.AccessPlanResolutionOf 的结果，或 selectRouteGroup 返回的
// routeResult.AccessPlan）。这里只读，绝不二次选档：再解一次就可能按 A 档放行、按 B 档审。
//
// 方案与用户 ID 都只在第一次生效（已有非零不覆盖）且互相独立：planID 已经绑定时仍会补
// userID，所以同一请求内换渠道、换 Key、救援换家都按同一个方案判定；范围仍只决定 gate，
// 不进指纹缓存键（见 requestaudit.fingerprint）。调用点都在发包前的主 goroutine 上，不加锁。

// auditsChannel 报告这个业务渠道要不要审（范围判定，不触发决策调用）：
// 除业务渠道外还要看「这一档」（方案维度范围，见 requestaudit.AuditsTarget）。
func (p *requestAuditPlan) auditsChannel(channelID int) bool {
	if p == nil || p.cfg == nil {
		return false
	}
	return p.cfg.AuditsTarget(p.planID, channelID)
}

// bindPlan 补设一次请求级方案 ID 与来源用户 ID，返回同一份快照（nil 快照原样返回，
// 调用点不必判空）。
func (p *requestAuditPlan) bindPlan(c *gin.Context, resolved *dbmodel.AccessPlan) *requestAuditPlan {
	if p == nil {
		return p
	}
	// 用户 ID 独立于方案绑定：planID 已落下时仍要补用户，已有非零用户则不覆盖。
	if c != nil && p.userID == 0 {
		p.userID = c.GetInt("user_id")
	}
	if p.planID == 0 {
		if planID := requestAuditPlanID(c, p.apiKeyID, resolved); planID > 0 {
			p.planID = planID
		}
	}
	return p
}

// requestAuditPlanID 取这次请求的方案 ID：优先用鉴权出口已经解析好的那一份（与选路共享
// 同一次解析，解析失败/不属于这把 Key 就不认），没有再退回 selectRouteGroup 的
// routeResult.AccessPlan。两者都拿不到 = 0（无方案），方案维度的规则因此不参与判定。
func requestAuditPlanID(c *gin.Context, apiKeyID int, resolved *dbmodel.AccessPlan) int {
	if c != nil {
		if resolution, ok := requestctx.AccessPlanResolutionOf(c); ok &&
			resolution.APIKeyID == apiKeyID && resolution.Err == nil && resolution.PlanID > 0 {
			return resolution.PlanID
		}
	}
	if resolved != nil {
		return resolved.ID
	}
	return 0
}
