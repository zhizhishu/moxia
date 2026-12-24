package relay

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/requestctx"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
)

type routeGroupResult struct {
	Group           dbmodel.Group
	AccessPlan      *dbmodel.AccessPlan
	AccessRouteRule *dbmodel.AccessRouteRule
	AccessRouteUsed bool
	// PlanMembersOnly 表示这次请求的方案是 Key **显式持有**的档（见
	// op.AccessPlanExplicitlyHeldByKey）：候选池被钉死在这一档的成员里。
	//
	// 档内没有这个模型 = 404，档内有模型但没有可用成员渠道 = 503；档内候选全失败也绝不
	// 回落到全站模型池（shouldReturnToOriginalGroup 在这个标记为真时一律拒绝）。
	// 没有显式持有（空绑定推导出来的主人主档 / 站点默认）不置这个标记：那条路径是兜底，
	// 收窄成硬边界会把所有未显式授权的存量请求打成 404。
	PlanMembersOnly bool
}

func selectRouteGroup(c *gin.Context, apiKeyID int, requestModel string, aliases ...string) (routeGroupResult, int, string, error) {
	ctx := c.Request.Context()
	plan, err := resolveRequestAccessPlan(c, apiKeyID)
	if err != nil {
		return routeGroupResult{}, http.StatusForbidden, err.Error(), err
	}

	// 这一档是不是「显式授权范围内的候选池」：是的话首发路由只在档内成员里选。
	planMembersOnly := false
	if plan != nil {
		held, heldErr := op.AccessPlanExplicitlyHeldByKey(apiKeyID, plan.ID, ctx)
		if heldErr != nil {
			return routeGroupResult{}, http.StatusInternalServerError, heldErr.Error(), heldErr
		}
		planMembersOnly = held
	}

	var rule *dbmodel.AccessRouteRule
	for _, candidate := range routeModelCandidates(requestModel, aliases...) {
		exact := strings.EqualFold(strings.TrimSpace(candidate), strings.TrimSpace(requestModel))
		if plan != nil {
			group, matchedRule, ok, err := op.AccessPlanGroupForModel(plan, candidate, ctx)
			if err != nil {
				return routeGroupResult{}, http.StatusInternalServerError, err.Error(), err
			}
			if matchedRule != nil && exact {
				rule = matchedRule
			}
			if ok {
				return routeGroupResult{
					Group:           group,
					AccessPlan:      plan,
					AccessRouteRule: matchedRule,
					AccessRouteUsed: true,
					PlanMembersOnly: planMembersOnly,
				}, 0, "", nil
			}
			// 档内有这条模型的规则但没有可用成员渠道：503。显式持有的档一律如此
			//（档外渠道不许进来充数）；非严格模式下只有 fallback_mode=none 才停在这里，
			// 其余模式沿用「回落到模型池」的既有语义。
			if matchedRule != nil && (planMembersOnly || (exact && matchedRule.FallbackMode == dbmodel.AccessRouteFallbackNone)) {
				return routeGroupResult{
					AccessPlan:      plan,
					AccessRouteRule: matchedRule,
					AccessRouteUsed: true,
					PlanMembersOnly: planMembersOnly,
				}, http.StatusServiceUnavailable, "no available channel", nil
			}
		}
		if planMembersOnly {
			// 显式持有的档是硬边界：档内没有这个模型，不许拿全站模型池顶上。
			continue
		}

		group, err := op.GroupGetEnabledMap(candidate, ctx)
		if err == nil {
			return routeGroupResult{
				Group:           group,
				AccessPlan:      plan,
				AccessRouteRule: rule,
				AccessRouteUsed: false,
			}, 0, "", nil
		}
	}
	return routeGroupResult{}, http.StatusNotFound, "model not found", nil
}

// selectRouteGroupScoped 是救援重选专用的选路：origin 是请求起始那一次的不可变身份。
//
// 显式持有档（PlanMembersOnly）与首发选路的区别只有三点，都是为了让「撤权」成为终止而不是
// 放宽（A02）：
//
//  1. 不重新解析方案（resolveRequestAccessPlan 会拿请求起始缓存的档 + 当前的持有判定，
//     两套身份混用）；这里先复核「仍持有」，再取**当前**这一档。
//  2. 不持有直接返回 errRescuePlanRevoked，不进入任何全站候选分支。
//  3. 返回的 PlanMembersOnly 永远为 true，本轮重选不可能把自己降级成兜底档。
//
// 非显式持有档（空绑定推导的主档 / 站点默认）完全走原选路逻辑，行为不变。
func selectRouteGroupScoped(c *gin.Context, apiKeyID int, requestModel string, origin routeGroupResult, aliases ...string) (routeGroupResult, int, string, error) {
	if !origin.PlanMembersOnly {
		return selectRouteGroup(c, apiKeyID, requestModel, aliases...)
	}
	ctx := c.Request.Context()
	if origin.AccessPlan == nil || apiKeyID <= 0 {
		return routeGroupResult{}, http.StatusForbidden, errRescuePlanRevoked.message, errRescuePlanRevoked
	}
	held, err := op.AccessPlanExplicitlyHeldByKey(apiKeyID, origin.AccessPlan.ID, ctx)
	if err != nil {
		return routeGroupResult{}, http.StatusInternalServerError, err.Error(), err
	}
	if !held {
		return routeGroupResult{}, http.StatusForbidden, errRescuePlanRevoked.message, errRescuePlanRevoked
	}
	plan, ok := currentAccessPlanByID(origin.AccessPlan.ID, ctx)
	if !ok {
		return routeGroupResult{}, http.StatusForbidden, errRescuePlanRevoked.message, errRescuePlanRevoked
	}
	for _, candidate := range routeModelCandidates(requestModel, aliases...) {
		group, matchedRule, found, err := op.AccessPlanGroupForModel(plan, candidate, ctx)
		if err != nil {
			return routeGroupResult{}, http.StatusInternalServerError, err.Error(), err
		}
		if found {
			return routeGroupResult{
				Group:           group,
				AccessPlan:      plan,
				AccessRouteRule: matchedRule,
				AccessRouteUsed: true,
				PlanMembersOnly: true,
			}, 0, "", nil
		}
		if matchedRule != nil {
			// 档内还有这条模型的规则、但没有可用成员渠道：503，不再往下猜。
			return routeGroupResult{
				AccessPlan:      plan,
				AccessRouteRule: matchedRule,
				AccessRouteUsed: true,
				PlanMembersOnly: true,
			}, http.StatusServiceUnavailable, "no available channel", nil
		}
	}
	// 档内没有这条模型了（档被改窄）：硬边界内就是找不到，不回全站池。
	return routeGroupResult{AccessPlan: plan, PlanMembersOnly: true}, http.StatusNotFound, "model not found", nil
}

func prepareAnthropicModelCompatibility(inboundType inbound.InboundType, req *transformermodel.InternalLLMRequest) []string {
	if inboundType != inbound.InboundTypeAnthropic || req == nil {
		return nil
	}
	if transformermodel.AnthropicModelWantsOneMillionBeta(req.Model) {
		req.TransformOptions.AnthropicOneMillionBeta = true
	}
	return transformermodel.AnthropicModelAliasCandidates(req.Model)
}

func isSupportedRequestModel(supportedModels, requestModel string, aliases []string) bool {
	if op.IsModelSupported(supportedModels, requestModel) {
		return true
	}
	for _, alias := range aliases {
		if op.IsModelSupported(supportedModels, alias) {
			return true
		}
	}
	return false
}

func routeModelCandidates(requestModel string, aliases ...string) []string {
	seen := map[string]bool{}
	candidates := make([]string, 0, 1+len(aliases))
	for _, value := range append([]string{requestModel}, aliases...) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, trimmed)
	}
	return candidates
}

// accessPlanHeader 返回这次请求点名的方案头（没有就是空串）。
//
// 解析只有一份：requestctx.PlanHeader，选路只认 Moxia 新名（X-Moxia-Plan > X-Moxia-Group）。
// 退役的 X-Octopus-Plan / X-Octopus-Group 解析不出任何档（它们只在剥离名单
// requestctx.StrippedPlanHeaderNames 里，保证一个字节都不出站）。限速计桶（middleware）、
// 模型清单与档内范围（handlers）走的是同一个函数——同一条请求若在两处解析出不同的档，
// 就会按 A 档计桶、按 B 档放行。
func accessPlanHeader(c *gin.Context) string {
	return requestctx.PlanHeader(c)
}

// resolveRequestAccessPlan 取这次请求的方案，**优先用限速闸门已经在 APIKeyAuth 出口
// 解析过的那一份**（报告 H3 合并条件 2：授权、计数和实际处理共用一次解析结果）。
//
// 为什么要共用而不是各解一遍：中间件按解析出的方案 ID 计桶，选路再解一次就可能解出
// 另一个方案（两次调用之间缓存/绑定变了）——限速按 A 方案计、请求却按 B 方案发，
// 两边就都不是调用方看到的那条上限。
//
// 没拿到（限速层没启用、调用方绕过 APIKeyAuth 直接调 handler，例如内部渠道测试）就按
// 原样自己解析：与改造前逐字一致，不依赖中间件一定跑过。解析用**严格**口径
// （op.AccessPlanSelectStrict）：请求的档不可用时回 403，不用站点默认档顶替。
func resolveRequestAccessPlan(c *gin.Context, apiKeyID int) (*dbmodel.AccessPlan, error) {
	if resolution, ok := requestctx.AccessPlanResolutionOf(c); ok && resolution.APIKeyID == apiKeyID {
		return resolution.Plan, resolution.Err
	}
	return op.AccessPlanSelectStrict(apiKeyID, accessPlanHeader(c), c.Request.Context())
}

// routeOriginPlanID 取这次请求「发源档」的 ID，供异步任务持久化（origin_plan_id）。
//
// 只有方案真的是 Key 显式持有、候选池被它钉住（PlanMembersOnly）时才有可靠来源：兜底推导出来的
// 档（空绑定 → 主人主档 / 站点默认）不是管理员给的范围，记下来只会让后续轮询/放大按一个从没
// 约束过路由的档去拒绝。那种情况记 0 = 无可靠来源，与存量任务同一口径。
func routeOriginPlanID(routeResult routeGroupResult) int {
	if !routeResult.PlanMembersOnly || routeResult.AccessPlan == nil {
		return 0
	}
	return routeResult.AccessPlan.ID
}

// shouldReturnToOriginalGroup decides whether, after every targeted route candidate
// has failed at runtime, the request should fall back to the model pool (the original
// group) and try its channels. Every fallback mode except an explicit "none" spills to
// the pool — including the default AccessRouteFallbackGroup ("failover"), whose very
// name means "fall back to the group". Previously only "return_group" spilled, so a
// route left on the default mode would dead-end on its primary channel even when the
// pool held a healthy redundant channel (a single flaky upstream then took the model
// fully down). This mirrors the selection-time behaviour in selectRouteGroup, which
// already falls through to the pool for any non-"none" mode. Only "none" opts out.
//
// 唯一的另一个例外是用户档位的硬边界（PlanMembersOnly）：显式持有的方案之外没有候选池
// 可以回——那种请求的「原分组」本身就是这一档，回退再跨出去就等于越过授权。
func shouldReturnToOriginalGroup(routeResult routeGroupResult, alreadyTried bool) bool {
	// 档内回退永不跨档：显式持有的档失败后，模型池里的档外渠道一次都不许试——
	// 否则「VIP 的请求只在 VIP 成员里跑」这条边界被一次失败的回退直接绕过去。
	if routeResult.PlanMembersOnly {
		return false
	}
	return !alreadyTried &&
		routeResult.AccessRouteUsed &&
		routeResult.AccessRouteRule != nil &&
		routeResult.AccessRouteRule.FallbackMode != dbmodel.AccessRouteFallbackNone
}

// shouldReturnToOriginalPool 是 handler 生命周期里的回退判据：不只读本轮的 routeResult，
// 还读请求起始身份 origin。
//
// 为什么两条都要判：A02 的现场缺陷正是「本轮重选被撤权放宽成非硬边界，then 回落到全站」
// ——本轮标记被覆盖成 false 后，旧的单参数版本直接放行。只要请求起始是显式持有的档，
// 这条请求就永远不回到全站模型池（图片/视频/raw 等单次选路入口仍用单参数版本）。
func shouldReturnToOriginalPool(origin, current routeGroupResult, alreadyTried bool) bool {
	if origin.PlanMembersOnly {
		return false
	}
	return shouldReturnToOriginalGroup(current, alreadyTried)
}
