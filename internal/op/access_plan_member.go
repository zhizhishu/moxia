package op

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 方案成员 = 一条显式的 (plan_id, channel_id) 关系（表 access_plan_channels，唯一键就是这两列）。
//
// 为什么要有这层：同步（AccessPlanSyncEnabledChannels）过去按「渠道启用了 + 模型对得上」就
// 自动往每条规则里补目标行，等于把全站渠道默认塞进每个方案 —— A 档的请求因此能打到只有 B 档
// 才该用的渠道。现在的口径是：**没有显式成员关系的渠道，同步绝不在目标侧建行**。共享渠道必须
// 逐档勾选，所以成员关系按 plan ID 存，不按路由档案存。
//
// 存量目标行（升级前自动补出来的）不因为「不是成员」被删：它们没有可靠来源，删掉等于替管理员
// 改存量路由；渠道停用/删除/不再服务该模型时，同步仍按原口径把它们清掉。非成员的渠道要进某个
// 档，只能由管理员显式勾选成员（本文件的写入口）。

// lockAccessPlanRowTx locks the plan row inside tx and returns its current
// committed state. Plan-side writes always re-read under this row lock instead
// of trusting a pre-lock snapshot (PostgreSQL concurrent writers).
func lockAccessPlanRowTx(tx *gorm.DB, planID int) (model.AccessPlan, error) {
	var plan model.AccessPlan
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&plan, planID).Error
	return plan, err
}

func lockAccessRouteProfileRowTx(tx *gorm.DB, profileID int) error {
	if profileID <= 0 || !tx.Migrator().HasTable(&model.AccessRouteProfile{}) {
		return nil
	}
	var profile model.AccessRouteProfile
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id").
		Where("id = ?", profileID).
		Take(&profile).Error
}

func lockAccessPlanRowsTx(tx *gorm.DB, planIDs []int) error {
	ids := sortedDistinctChannelPlanIDs(planIDs)
	if len(ids) == 0 || !tx.Migrator().HasTable(&model.AccessPlan{}) {
		return nil
	}
	var rows []model.AccessPlan
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id").
		Where("id IN ?", ids).
		Order("id ASC").
		Find(&rows).Error
}

// accessPlanMemberChannelIDsByPlan 一次读出全部方案的成员渠道：plan ID → 成员渠道 ID 集合。
func accessPlanMemberChannelIDsByPlan(q *gorm.DB) (map[int]map[int]bool, error) {
	var rows []model.AccessPlanChannel
	if err := q.Model(&model.AccessPlanChannel{}).Select("plan_id", "channel_id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load access plan members: %w", err)
	}
	out := make(map[int]map[int]bool, len(rows))
	for _, row := range rows {
		if row.PlanID <= 0 || row.ChannelID <= 0 {
			continue
		}
		if out[row.PlanID] == nil {
			out[row.PlanID] = make(map[int]bool)
		}
		out[row.PlanID][row.ChannelID] = true
	}
	return out, nil
}

// accessPlanMemberChannelIDsTx 读单个方案的成员渠道集合。
func accessPlanMemberChannelIDsTx(q *gorm.DB, planID int) (map[int]bool, error) {
	ids := make([]int, 0)
	if err := q.Model(&model.AccessPlanChannel{}).Where("plan_id = ?", planID).Pluck("channel_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("load plan %d member channels: %w", planID, err)
	}
	out := make(map[int]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// sortedAccessPlanMemberChannelIDs 把成员集合摊成升序切片；没有成员时返回空切片（非 nil），
// 这样方案 JSON 里的 member_channel_ids 永远是数组而不是 null。
func sortedAccessPlanMemberChannelIDs(members map[int]bool) []int {
	ids := make([]int, 0, len(members))
	for channelID := range members {
		ids = append(ids, channelID)
	}
	sort.Ints(ids)
	return ids
}

// replaceAccessPlanMembersTx 把一个方案的成员集合整体换成 channelIDs。调用方在自己的事务里调用，
// 这样「成员」和「该档 route targets」是一次写：整表保存方案页时两者本来就一起提交。
func replaceAccessPlanMembersTx(tx *gorm.DB, planID int, channelIDs []int) error {
	if planID <= 0 {
		return fmt.Errorf("invalid access plan id")
	}
	want := make([]int, 0, len(channelIDs))
	seen := make(map[int]bool, len(channelIDs))
	for _, channelID := range channelIDs {
		if channelID <= 0 || seen[channelID] {
			continue
		}
		seen[channelID] = true
		want = append(want, channelID)
	}
	sort.Ints(want)
	if err := tx.Where("plan_id = ?", planID).Delete(&model.AccessPlanChannel{}).Error; err != nil {
		return fmt.Errorf("clear plan %d members: %w", planID, err)
	}
	if len(want) == 0 {
		return nil
	}
	rows := make([]model.AccessPlanChannel, 0, len(want))
	for _, channelID := range want {
		rows = append(rows, model.AccessPlanChannel{PlanID: planID, ChannelID: channelID})
	}
	if err := tx.Create(&rows).Error; err != nil {
		return fmt.Errorf("store plan %d members: %w", planID, err)
	}
	return nil
}

// addAccessPlanMemberTx 幂等加一条成员关系（单目标显式写入走这里）。
func addAccessPlanMemberTx(tx *gorm.DB, planID, channelID int) error {
	if planID <= 0 || channelID <= 0 {
		return fmt.Errorf("invalid access plan member (%d, %d)", planID, channelID)
	}
	var count int64
	if err := tx.Model(&model.AccessPlanChannel{}).
		Where("plan_id = ? AND channel_id = ?", planID, channelID).Count(&count).Error; err != nil {
		return fmt.Errorf("check plan %d member %d: %w", planID, channelID, err)
	}
	if count > 0 {
		return nil
	}
	if err := tx.Create(&model.AccessPlanChannel{PlanID: planID, ChannelID: channelID}).Error; err != nil {
		return fmt.Errorf("add plan %d member %d: %w", planID, channelID, err)
	}
	return nil
}

// addAccessPlanMemberForRouteRuleTx 把渠道记到「拥有这条路由规则的方案」名下。路由规则本身不带方案 ID
// （它挂在路由档案上），所以按档案反查方案；共享同一档案的几个方案一起记，反正这条目标行对它们都生效。
func addAccessPlanMemberForRouteRuleTx(tx *gorm.DB, routeRuleID, channelID int) error {
	if routeRuleID <= 0 || channelID <= 0 {
		return fmt.Errorf("invalid route rule member write (%d, %d)", routeRuleID, channelID)
	}
	var rule model.AccessRouteRule
	if err := tx.Select("id", "route_profile_id").First(&rule, routeRuleID).Error; err != nil {
		return fmt.Errorf("load route rule %d: %w", routeRuleID, err)
	}
	planIDs := make([]int, 0)
	if err := tx.Model(&model.AccessPlan{}).
		Where("route_profile_id = ?", rule.RouteProfileID).
		Pluck("id", &planIDs).Error; err != nil {
		return fmt.Errorf("load plans for route profile %d: %w", rule.RouteProfileID, err)
	}
	for _, planID := range planIDs {
		if err := addAccessPlanMemberTx(tx, planID, channelID); err != nil {
			return err
		}
	}
	return nil
}

// AccessPlanMemberChannelsSet 显式设置一个方案的成员渠道集合（管理员「逐档勾选成员」入口）。
// 只动成员表，不动 route targets；两侧要一起改时用 AccessPlanUpdateRouteTargets（同一事务）。
func AccessPlanMemberChannelsSet(planID int, channelIDs []int, ctx context.Context) error {
	if planID <= 0 {
		return fmt.Errorf("invalid access plan id")
	}
	want, err := normalizeAccessPlanMemberChannelIDs(channelIDs)
	if err != nil {
		return err
	}
	lockPlanWrite()
	defer unlockPlanWrite()
	var affected []int
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if _, err := lockAccessPlansAndProfilesTx(tx, []int{planID}); err != nil {
			return err
		}
		if _, err := lockAccessPlanRowTx(tx, planID); err != nil {
			return err
		}
		prev, err := accessPlanMemberChannelIDsTx(tx, planID)
		if err != nil {
			return err
		}
		for id := range prev {
			affected = append(affected, id)
		}
		affected = append(affected, want...)
		affected = sortedDistinctChannelPlanIDs(affected)
		if _, err := lockChannelsByIDTx(tx, affected); err != nil {
			return err
		}
		// Re-read memberships after locking the channel rows so a membership
		// added while we were waiting is included in the replacement's bump set.
		prevAfter, err := accessPlanMemberChannelIDsTx(tx, planID)
		if err != nil {
			return err
		}
		for id := range prevAfter {
			affected = append(affected, id)
		}
		affected = sortedDistinctChannelPlanIDs(affected)
		if _, err := lockChannelsByIDTx(tx, affected); err != nil {
			return err
		}
		if err := replaceAccessPlanMembersTx(tx, planID, want); err != nil {
			return err
		}
		_, err = bumpChannelRevisionsTx(tx, affected)
		return err
	}); err != nil {
		return err
	}
	for _, id := range sortedDistinctChannelPlanIDs(affected) {
		if err := channelRefreshCacheByID(id, ctx); err != nil {
			markChannelSyncPending(id, err)
		}
	}
	return nil
}

// ErrInvalidAccessPlanMemberChannels 是成员渠道入参本身不合法（方案 ID 或某个渠道 ID <= 0、
// 渠道不存在）。handler 据此回 400；方案不存在仍回 gorm.ErrRecordNotFound。
var ErrInvalidAccessPlanMemberChannels = errors.New("invalid access plan member channels")

// AccessPlanUpdateMemberChannels 显式重设一个方案的成员渠道集合，并立刻把该档的 route targets
// 对齐到新集合（管理员「逐档勾选成员」的主入口）：
//   - 成员表整体换成去重升序后的 channelIDs（channel 必须全存在）；
//   - 本次被移出成员集合、且同一路由档案下没有别的方案还保留的渠道，其 target 行一并删除；
//   - 本入口自己不删规则行（规则是档案级的：mode/fallback/计费/提示词都不动，删目标不等于删规则）；
//     但提交后跑的那次同步会在收尾遍里删掉「0 目标且没有任何定制」的空壳规则（见
//     access_plan_sync_prune.go）—— 定制过的规则哪怕 0 目标也永远留着；
//   - 提交后先重建方案缓存、再跑一次同步，最后从缓存读回最新方案返回。
func AccessPlanUpdateMemberChannels(planID int, channelIDs []int, ctx context.Context) (*model.AccessPlan, error) {
	if planID <= 0 {
		return nil, ErrInvalidAccessPlanMemberChannels
	}
	want, err := normalizeAccessPlanMemberChannelIDs(channelIDs)
	if err != nil {
		return nil, err
	}
	lockPlanWrite()
	defer unlockPlanWrite()

	var affected []int
	var lockedPlan model.AccessPlan
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if _, err := lockAccessPlansAndProfilesTx(tx, []int{planID}); err != nil {
			return err
		}
		plan, err := lockAccessPlanRowTx(tx, planID)
		if err != nil {
			return err
		}
		lockedPlan = plan
		if err := accessPlanEnsureMemberChannelsExist(tx, want); err != nil {
			return err
		}
		prevMembers, err := accessPlanMemberChannelIDsTx(tx, plan.ID)
		if err != nil {
			return err
		}
		prevTargetChs, err := accessPlanProfileTargetChannelIDsTx(tx, plan.RouteProfileID)
		if err != nil {
			return err
		}
		for id := range prevMembers {
			affected = append(affected, id)
		}
		for id := range prevTargetChs {
			affected = append(affected, id)
		}
		affected = append(affected, want...)
		affected = sortedDistinctChannelPlanIDs(affected)
		if _, err := lockChannelsByIDTx(tx, affected); err != nil {
			return err
		}
		// Re-read after locking channels/profile so concurrent membership/target
		// additions are not silently dropped by the whole-table replacement.
		prevMembers, err = accessPlanMemberChannelIDsTx(tx, plan.ID)
		if err != nil {
			return err
		}
		prevTargetChs, err = accessPlanProfileTargetChannelIDsTx(tx, plan.RouteProfileID)
		if err != nil {
			return err
		}
		for id := range prevMembers {
			affected = append(affected, id)
		}
		for id := range prevTargetChs {
			affected = append(affected, id)
		}
		affected = sortedDistinctChannelPlanIDs(affected)
		if _, err := lockChannelsByIDTx(tx, affected); err != nil {
			return err
		}
		if err := replaceAccessPlanMembersTx(tx, plan.ID, want); err != nil {
			return err
		}
		if err := deleteAccessPlanCancelledChannelTargetsTx(tx, plan, want, prevMembers, prevTargetChs); err != nil {
			return err
		}
		_, err = bumpChannelRevisionsTx(tx, affected)
		return err
	}); err != nil {
		return nil, err
	}
	for _, id := range sortedDistinctChannelPlanIDs(affected) {
		if err := channelRefreshCacheByID(id, ctx); err != nil {
			markChannelSyncPending(id, err)
		}
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return nil, err
	}
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		for _, id := range sortedDistinctChannelPlanIDs(affected) {
			markChannelSyncPending(id, err)
		}
	} else {
		for _, id := range sortedDistinctChannelPlanIDs(affected) {
			clearChannelSyncPending(id)
		}
	}
	latest, err := accessPlanGetCached(lockedPlan.ID, ctx)
	if err != nil {
		return nil, err
	}
	return copyAccessPlan(latest), nil
}

// normalizeAccessPlanMemberChannelIDs 去重升序；任何一个 ID <= 0 直接回哨兵错误。
func normalizeAccessPlanMemberChannelIDs(channelIDs []int) ([]int, error) {
	want := make([]int, 0, len(channelIDs))
	seen := make(map[int]bool, len(channelIDs))
	for _, channelID := range channelIDs {
		if channelID <= 0 {
			return nil, fmt.Errorf("%w: channel id %d", ErrInvalidAccessPlanMemberChannels, channelID)
		}
		if seen[channelID] {
			continue
		}
		seen[channelID] = true
		want = append(want, channelID)
	}
	sort.Ints(want)
	return want, nil
}

// accessPlanEnsureMemberChannelsExist 确认 channelIDs 全都在 channels 表里：成员只能指向真渠道，
// 否则同步会给一个已删渠道留下永远不生效的目标行。
func accessPlanEnsureMemberChannelsExist(q *gorm.DB, channelIDs []int) error {
	if len(channelIDs) == 0 {
		return nil
	}
	found := make([]int, 0, len(channelIDs))
	if err := q.Model(&model.Channel{}).Where("id IN ?", channelIDs).Pluck("id", &found).Error; err != nil {
		return fmt.Errorf("load access plan member channels: %w", err)
	}
	if len(found) == len(channelIDs) {
		return nil
	}
	have := make(map[int]bool, len(found))
	for _, channelID := range found {
		have[channelID] = true
	}
	for _, channelID := range channelIDs {
		if !have[channelID] {
			return fmt.Errorf("%w: channel %d not found", ErrInvalidAccessPlanMemberChannels, channelID)
		}
	}
	return nil
}

// accessPlanProfileTargetChannelIDsTx 读一个路由档案下所有规则已经建出来的 target 渠道集合。
func accessPlanProfileTargetChannelIDsTx(q *gorm.DB, routeProfileID int) (map[int]bool, error) {
	out := make(map[int]bool)
	if routeProfileID <= 0 {
		return out, nil
	}
	ruleIDs := make([]int, 0)
	if err := q.Model(&model.AccessRouteRule{}).Where("route_profile_id = ?", routeProfileID).Pluck("id", &ruleIDs).Error; err != nil {
		return nil, fmt.Errorf("load route profile %d rules: %w", routeProfileID, err)
	}
	if len(ruleIDs) == 0 {
		return out, nil
	}
	channelIDs := make([]int, 0)
	if err := q.Model(&model.AccessRouteTarget{}).Where("route_rule_id IN ?", ruleIDs).Distinct().Pluck("channel_id", &channelIDs).Error; err != nil {
		return nil, fmt.Errorf("load route profile %d target channels: %w", routeProfileID, err)
	}
	for _, channelID := range channelIDs {
		if channelID > 0 {
			out[channelID] = true
		}
	}
	return out, nil
}

// deleteAccessPlanCancelledChannelTargetsTx 删除「这次明确取消的成员」在这个档案下留下的 target 行。
//
// 取消范围 =（原成员 ∪ 原档案已有 target 渠道）− 新成员集合：写入口一旦整体重设成员，就顺手把
// 「有 target 但从不是成员」的存量行一起收敛。还要满足「同一档案下没有别的方案仍把它当成员」：
// 档案级 target 行是多方案共用的，另一个档还勾着它时删掉就是替那个档改路由。
// 本函数只删 target 行、不删规则：目标被清空的规则留给随后的同步收尾遍处理（它只删「0 目标且
// 没有任何定制」的纯空壳，见 access_plan_sync_prune.go）。
func deleteAccessPlanCancelledChannelTargetsTx(tx *gorm.DB, plan model.AccessPlan, want []int, prevMembers, prevTargetChs map[int]bool) error {
	keep := make(map[int]bool, len(want))
	for _, channelID := range want {
		keep[channelID] = true
	}
	cancelled := make([]int, 0, len(prevMembers)+len(prevTargetChs))
	seen := make(map[int]bool, len(prevMembers)+len(prevTargetChs))
	for _, set := range []map[int]bool{prevMembers, prevTargetChs} {
		for channelID := range set {
			if channelID <= 0 || keep[channelID] || seen[channelID] {
				continue
			}
			seen[channelID] = true
			cancelled = append(cancelled, channelID)
		}
	}
	if len(cancelled) == 0 || plan.RouteProfileID <= 0 {
		return nil
	}
	sort.Ints(cancelled)

	siblingPlanIDs := make([]int, 0)
	if err := tx.Model(&model.AccessPlan{}).
		Where("route_profile_id = ? AND id <> ?", plan.RouteProfileID, plan.ID).
		Pluck("id", &siblingPlanIDs).Error; err != nil {
		return fmt.Errorf("load sibling plans for route profile %d: %w", plan.RouteProfileID, err)
	}
	if len(siblingPlanIDs) > 0 {
		shared := make([]int, 0)
		if err := tx.Model(&model.AccessPlanChannel{}).
			Where("plan_id IN ? AND channel_id IN ?", siblingPlanIDs, cancelled).
			Distinct().Pluck("channel_id", &shared).Error; err != nil {
			return fmt.Errorf("load sibling plan members: %w", err)
		}
		if len(shared) > 0 {
			sharedSet := make(map[int]bool, len(shared))
			for _, channelID := range shared {
				sharedSet[channelID] = true
			}
			remaining := make([]int, 0, len(cancelled))
			for _, channelID := range cancelled {
				if !sharedSet[channelID] {
					remaining = append(remaining, channelID)
				}
			}
			cancelled = remaining
		}
	}
	if len(cancelled) == 0 {
		return nil
	}

	ruleIDs := make([]int, 0)
	if err := tx.Model(&model.AccessRouteRule{}).
		Where("route_profile_id = ?", plan.RouteProfileID).
		Pluck("id", &ruleIDs).Error; err != nil {
		return fmt.Errorf("load route rules for route profile %d: %w", plan.RouteProfileID, err)
	}
	if len(ruleIDs) == 0 {
		return nil
	}
	if err := tx.Where("route_rule_id IN ? AND channel_id IN ?", ruleIDs, cancelled).
		Delete(&model.AccessRouteTarget{}).Error; err != nil {
		return fmt.Errorf("delete cancelled plan %d targets: %w", plan.ID, err)
	}
	return nil
}
