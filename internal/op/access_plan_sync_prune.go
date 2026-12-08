package op

import (
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 0 目标「空壳」规则的清理（bare dead rule pruning），是同步事务的收尾遍。
//
// 为什么需要：同步只给「方案显式勾选的成员渠道」建目标行（见 access_plan_member.go）。一个渠道
// 被停用、被删除，或者某档把成员全部清空之后，规则行会剩在那里 —— 画布上还挂着一个桶，下面一条
// 目标都没有，它永远选不出候选，只会把画布和管理页塞满空壳。这一遍把这些壳删掉。
//
// 边界（宁可留着，也不许删错）：
//   - 只在「本轮同步的所有方案都处理完之后」跑：同一个路由档案可能被多个方案共用，A 档刚清空成员、
//     B 档还勾着这条渠道时，目标行必须留下。先跑完所有档，再按事务内的**写后**状态判断，才不会把
//     兄弟档还要用的规则删掉。
//   - 只删「纯空壳」：提示词层没开也没文本、受众是全用户、计费源是请求模型且没有覆盖模型、回退模式
//     是默认的那两种（failover / return_group）、优先级没被管理员手调过。任何一项被改过 = 管理员在
//     这条规则上表达过意图，删它就是替他改配置。
//   - 规则必须真的 0 目标，而且必须在事务里查（缓存里的是同步开始前的旧快照）。

// pruneBareEmptyAccessRouteRulesTx 对本轮涉及的每个路由档案（去重、升序）删掉 0 目标且通过
// isBareEmptyRouteRule 的规则行；返回是否有行被删（供调用方决定要不要刷新缓存）。
func pruneBareEmptyAccessRouteRulesTx(tx *gorm.DB, plans []model.AccessPlan) (bool, error) {
	profileIDs := make([]int, 0, len(plans))
	seen := make(map[int]bool, len(plans))
	for _, plan := range plans {
		if plan.RouteProfileID <= 0 || seen[plan.RouteProfileID] {
			continue
		}
		seen[plan.RouteProfileID] = true
		profileIDs = append(profileIDs, plan.RouteProfileID)
	}
	if len(profileIDs) == 0 {
		return false, nil
	}
	sort.Ints(profileIDs)

	changed := false
	for _, profileID := range profileIDs {
		pruned, err := pruneBareEmptyAccessRouteRulesForProfileTx(tx, profileID)
		if pruned {
			changed = true
		}
		if err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// pruneBareEmptyAccessRouteRulesForProfileTx 处理一个路由档案：载入它全部的规则（事务内）、载入这些
// 规则里还有目标行的 rule ID 集合，然后把「不在目标集合里 + 纯空壳」的规则删掉。
func pruneBareEmptyAccessRouteRulesForProfileTx(tx *gorm.DB, routeProfileID int) (bool, error) {
	if routeProfileID <= 0 {
		return false, nil
	}
	rules := make([]model.AccessRouteRule, 0)
	if err := tx.Where("route_profile_id = ?", routeProfileID).Order("id ASC").Find(&rules).Error; err != nil {
		return false, fmt.Errorf("load route profile %d rules: %w", routeProfileID, err)
	}
	if len(rules) == 0 {
		return false, nil
	}
	ruleIDs := make([]int, 0, len(rules))
	for _, rule := range rules {
		ruleIDs = append(ruleIDs, rule.ID)
	}
	targetRuleIDs := make([]int, 0, len(ruleIDs))
	if err := tx.Model(&model.AccessRouteTarget{}).
		Where("route_rule_id IN ?", ruleIDs).
		Distinct().Pluck("route_rule_id", &targetRuleIDs).Error; err != nil {
		return false, fmt.Errorf("load route profile %d target rule ids: %w", routeProfileID, err)
	}
	hasTargets := make(map[int]bool, len(targetRuleIDs))
	for _, ruleID := range targetRuleIDs {
		hasTargets[ruleID] = true
	}

	changed := false
	for _, rule := range rules {
		if hasTargets[rule.ID] || !isBareEmptyRouteRule(rule) {
			continue
		}
		if err := tx.Delete(&model.AccessRouteRule{}, rule.ID).Error; err != nil {
			return changed, fmt.Errorf("delete bare empty route rule %d: %w", rule.ID, err)
		}
		changed = true
	}
	return changed, nil
}

// isBareEmptyRouteRule 判断一条规则是不是「同步/历史自动长出来、没带任何管理员配置」的空壳。
// 保守口径：只有全部字段都还是默认值才返回 true；任何一项被改过都算定制规则，永远不删。
func isBareEmptyRouteRule(rule model.AccessRouteRule) bool {
	// 提示词层：开关没开、没有文本、受众是全用户（空值等于默认全用户）。
	if rule.PromptOverrideEnabled || strings.TrimSpace(rule.SystemPromptOverride) != "" {
		return false
	}
	if rule.PromptAudience != "" && rule.PromptAudience != model.PromptAudienceAll {
		return false
	}
	// 计费：按请求模型计费，且没有覆盖计费模型。
	if rule.BillingModelSource != "" && rule.BillingModelSource != model.AccessBillingModelSourceRequest {
		return false
	}
	if strings.TrimSpace(rule.BillingModelOverride) != "" {
		return false
	}
	// 回退：只有默认的 failover / return_group 算默认；none 是显式选择（出错就报错、不回落），
	// 删掉等于把「这条路由不许兜底」的意图一起删掉。
	switch rule.FallbackMode {
	case "", model.AccessRouteFallbackGroup, model.AccessRouteFallbackReturnGroup:
		// 默认（或没写）的回退口径：不算定制。
	default:
		return false
	}
	// 优先级被手调过：这条规则的顺序是管理员定的，空着也不能删。
	if rule.PriorityOverridden {
		return false
	}
	return true
}
