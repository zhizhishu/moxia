package relay

import (
	"strings"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/requestctx"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// request_audit_plan_scope.go — 让「发包前审查」的 gate 认方案的薄接线（Track 4）。
//
// 定向规则检查用户、业务渠道与访问方案。方案的唯一真值是这次请求**已经解析过**的那
// 一份（鉴权出口 requestctx.AccessPlanResolutionOf 的结果，或 selectRouteGroup 返回的
// routeResult.AccessPlan）。这里只读，绝不二次选档：再解一次就可能按 A 档放行、按 B 档审。
//
// 方案与用户 ID 都只在第一次生效（已有非零不覆盖）且互相独立：planID 已经绑定时仍会补
// userID，所以同一请求内换渠道、换 Key、救援换家都按同一个方案判定。
// 旧配置不进指纹缓存键，定向配置带独立的策略域。绑定先于任何候选的审查。

// newRequestAuditPlan 按已解析的配置造一份请求级快照；不审时返回 nil。
func newRequestAuditPlan(cfg *requestaudit.Config, apiKeyID int) *requestAuditPlan {
	return buildRequestAuditPlan(cfg, cfg, apiKeyID)
}

func buildRequestAuditPlan(source, cfg *requestaudit.Config, apiKeyID int) *requestAuditPlan {
	if !requestAuditSnapshotEnabled(cfg) {
		return nil
	}
	// 三种方法任一可用即进链（Fusion 15:50 阻断修复）：入口不再只看决策模型——
	// 决策渠道+模型 / OpenAI 方法块 / 本地字面规则，任一成立都要审。各方法在链内
	// 按自己的开关执行：决策渠道缺失只跳过决策阶段，OpenAI 块缺省只跳过 OpenAI 阶段。
	model := strings.TrimSpace(cfg.Model)
	decisionsReady := cfg.ChannelID > 0 && model != ""
	hasLocal := false
	for _, r := range cfg.Rules {
		if r.Enabled && len(r.Literals) > 0 {
			hasLocal = true
			break
		}
	}
	// 一种方法都不可用也不返回 nil（用户 11-29 升级裁定）：多半是旧配置「启用+模型留空」
	// 升级而来——审查链照常进，决策方法逐笔记 unaudited/config_incomplete（见
	// Auditor.AuditRequest 阶段 3 前段），绝不能静默跳过。
	if !decisionsReady && cfg.OpenAI == nil && !hasLocal && !cfg.IntentionalSkip() {
		log.Warnf("request audit enabled but no method ready (decisions/openai/local), recording config_incomplete unaudited")
	}
	p := &requestAuditPlan{cfg: cfg, model: model, apiKeyID: apiKeyID}
	if cfg.HasTargetRules() {
		p.targetVersion = auditTargetVersions.version(source, cfg)
	}
	return p
}

// auditsChannel checks scope before sampling any client input.
func (p *requestAuditPlan) auditsChannel(channelID int) bool {
	if p == nil || p.cfg == nil {
		return false
	}
	if p.targetVersion == 0 {
		return p.cfg.AuditsTarget(p.planID, channelID)
	}
	return p.cfg.AppliesTo(p.userID, p.planID, channelID)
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
