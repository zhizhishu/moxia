package op

import (
	"context"
	"fmt"
	"sort"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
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

// AccessPlanMemberChannels 读一个方案的显式成员渠道 ID（升序）。
func AccessPlanMemberChannels(planID int, ctx context.Context) ([]int, error) {
	if planID <= 0 {
		return nil, fmt.Errorf("invalid access plan id")
	}
	members, err := accessPlanMemberChannelIDsTx(db.GetDB().WithContext(ctx), planID)
	if err != nil {
		return nil, err
	}
	ids := make([]int, 0, len(members))
	for id := range members {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids, nil
}

// AccessPlanMemberChannelsSet 显式设置一个方案的成员渠道集合（管理员「逐档勾选成员」入口）。
// 只动成员表，不动 route targets；两侧要一起改时用 AccessPlanUpdateRouteTargets（同一事务）。
func AccessPlanMemberChannelsSet(planID int, channelIDs []int, ctx context.Context) error {
	if planID <= 0 {
		return fmt.Errorf("invalid access plan id")
	}
	var plan model.AccessPlan
	if err := db.GetDB().WithContext(ctx).Select("id").First(&plan, planID).Error; err != nil {
		return err
	}
	return db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return replaceAccessPlanMembersTx(tx, planID, channelIDs)
	})
}
