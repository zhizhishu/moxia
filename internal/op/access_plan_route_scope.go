package op

import (
	"context"

	"github.com/zhizhishu/octopus/internal/db"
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
		// 主人没有可读的授权集（未指派/待确认）：不拿「查不到」当授权。
		return false, nil
	}
	_, ok = allowed[planID]
	return ok, nil
}

// AccessPlanHasChannelMember 报告某渠道是不是这一档的显式成员（(plan_id, channel_id) 一行）。
// 任务来源校验（后续出站是否还落在原档）与同步同口径：成员表是唯一真值。
func AccessPlanHasChannelMember(planID, channelID int, ctx context.Context) (bool, error) {
	if planID <= 0 || channelID <= 0 {
		return false, nil
	}
	members, err := accessPlanMemberChannelIDsTx(db.GetDB().WithContext(ctx), planID)
	if err != nil {
		return false, err
	}
	return members[channelID], nil
}
