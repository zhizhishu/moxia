package op

import (
	"context"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 「这次请求只许在这一档的成员里选路」的口径。
//
// 为什么区别对待「显式持有」和「推导出来的档」：
//
//	空绑定 → 按主人主档 / 站点默认推导（keyPlanBindings、accessPlanDefault）是**兜底**，
//	不是管理员给这把 Key 的授权范围。把推导结果也当成硬边界，等于让所有没有显式授权的
//	存量请求（内部调用 api_key_id=0、只有站点默认的老 Key）突然全部 404 —— 那不是收窄
//	候选，是把站点打黑。
//
// 显式持有（api_key_access_plans 里真有这一行、主人此刻仍被授予、方案启用）才代表
// 「这一档就是这个请求的合法候选池」：首发路由只在档内成员里选，档内没有的模型 404、
// 档内模型没有可用渠道 503，失败后也绝不回落到全站模型池（见 relay.selectRouteGroup /
// shouldReturnToOriginalGroup）。
//
// 主人的授予必须一起查：管理员把 Key 显式绑在 VIP 上、之后把主人降到 SVIP 时，那把 Key
// 的绑定行还可能留着 VIP（显式绑定不跟随主档重写），但主人已经没有这一档了 —— 这时
// 「仍持有 VIP」必须是 false，否则降档形同没降。
//
// 「主人没有任何 user_access_plans」这件事对两类人含义相反：普通用户是**未指派**（查不到
// 就是没有授权），站点管理员则根本不走用户档位授权，只逐把 Key 显式绑定 —— 生产现场正是
// 管理员（role=admin）名下 user_access_plans 为空、Key 在 api_key_access_plans 里显式绑了
// VIP/SVIP。把管理员这一态也判成 false，等于这些 Key 全部 PlanMembersOnly=false：档内失败或
// 缺模型时直接跨档漏到全站池，显式绑定形同虚设。所以「未指派」这一条只对非管理员成立；
// 管理员（主人存在且 role=admin）按 Key 自己的绑定行算显式持有。
//
// 这个例外**只在 !restricted 分支里**生效（用户指定的修复点）：主人只要在 user_access_plans
// 里还有行（restricted=true，含只剩停用档、一条启用档都没有的情况），管理员就和普通用户
// 一样交给授权集判定 —— 那种管理员同样是被派了档的人，降档 / 撤权必须同样生效，不能因为
// role=admin 就拿回全档。
func AccessPlanExplicitlyHeldByKey(apiKeyID, planID int, ctx context.Context) (bool, error) {
	if apiKeyID <= 0 || planID <= 0 {
		return false, nil
	}
	if err := ensureAccessPlanCache(ctx); err != nil {
		return false, err
	}
	bindings, ok := apiKeyAccessPlanCache.Get(apiKeyID)
	if !ok || len(bindings) == 0 {
		return false, nil
	}
	held := false
	for _, binding := range enabledBindings(bindings) {
		if binding.AccessPlanID == planID {
			held = true
			break
		}
	}
	if !held {
		return false, nil
	}
	plan, ok := accessPlanCache.Get(planID)
	if !ok || !plan.Enabled {
		return false, nil
	}
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil {
		return false, err
	}
	// 无主 Key（user_id = 0）没有可以交叉核对的主人授权，只能认 Key 自己的绑定行。
	if apiKey.UserID <= 0 {
		return true, nil
	}
	allowed, restricted, err := userAllowedAccessPlanIDSet(apiKey.UserID, ctx)
	if err != nil {
		return false, err
	}
	if !restricted {
		// 主人没有可读的授权集。普通用户 = 未指派/待确认：不拿「查不到」当授权。
		// 管理员不走用户档位授权（user_access_plans 常为空），只看 Key 自己的绑定行。
		// UserGet 读的是缓存快照：查不到主人就退回改动前的口径（不持有），不是真实 DB 错误。
		owner, ownerErr := UserGet(apiKey.UserID)
		if ownerErr != nil {
			return false, nil
		}
		return owner.Role == model.UserRoleAdmin, nil
	}
	_, granted := allowed[planID]
	return granted, nil
}

// AccessPlanOriginChannelAllowed 报告某渠道是否还能作为「发源档 = planID」的任务的出站渠道。
//
// 返回值：allowed = 允许；enforce = 这一档到底有没有成员配置。
//   - enforce=false（这一档一条成员都没勾）: 不拿空成员表当拒绝理由 —— 存量方案与升级瞬间
//     的在途任务不该因为管理员还没逐档确认成员就集体失败（上线口径：先核对成员清单、排空不可
//     追溯的存量任务，而不是反向把存量当成违规）；
//   - enforce=true: 成员表就是这一档的授权真值，不在表里的渠道不允许再替这一档出站。
func AccessPlanOriginChannelAllowed(planID, channelID int, ctx context.Context) (bool, bool, error) {
	if planID <= 0 || channelID <= 0 {
		return false, false, nil
	}
	members, err := accessPlanMemberChannelIDsTx(db.GetDB().WithContext(ctx), planID)
	if err != nil {
		return false, false, err
	}
	if len(members) == 0 {
		return true, false, nil
	}
	return members[channelID], true, nil
}
