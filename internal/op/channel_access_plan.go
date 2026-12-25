package op

// 渠道 ↔ 方案（access plan）绑定：渠道方向的读与写。
//
// 【关系存在哪】一条成员关系 = access_plan_channels 里的一行 (plan_id, channel_id)。
// 方案页（按方案看成员渠道）与渠道页（按渠道看所属方案）看的是同一张表，只是方向不同。
// 本文件补的是**渠道方向**：channel.AccessPlanIDs 的读（ChannelAccessPlanIDs /
// ChannelAccessPlanIDsByChannel）与写（ChannelUpdateAccessPlans）。方案方向的读写已经在
// op/access_plan_member.go，两边共用同一张表，谁改都走自己的写入口，不各写一份 SQL。
//
// 【为什么写绑定时要动 route targets】成员关系是同步（AccessPlanSyncEnabledChannels）的
// 硬边界：没有成员关系的渠道不会被补进目标侧。反过来，把渠道从一个方案里摘掉却留着它在
// 这个档案下的目标行，等于「授权已撤销、请求还能打过去」——所以解绑必须在同一笔事务里把该
// 渠道在这些档案下的目标行一并清掉，且要避开与别的方案共享的档案（见
// channelUnlinkPlanTargetsTx）。

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// ErrInvalidChannelAccessPlans 是渠道方案绑定入参本身不合法（ID <= 0、方案不存在）。
// handler 据此回 400；渠道不存在仍回既有的 "channel not found"。
var ErrInvalidChannelAccessPlans = errors.New("invalid channel access plans")

// errChannelAccessPlanStorage 是「方案 / 成员表的结构本身缺失」这类真正的存储错误（迁移没跑到）。
// 它**不**包 ErrInvalidChannelAccessPlans：调用方的参数没问题，不该被 handler 判成 400。
var errChannelAccessPlanStorage = errors.New("channel access plan storage is unavailable")

// channelAccessPlanMembershipsQ 返回一个**已确认能读成员表**的句柄。
//
// 为什么要判表存在：本仓大量测试只建渠道相关表（channels / channel_keys / stats …），
// 它们的 ChannelList / ChannelGet / ChannelUpdate 不该因为「方案体系整套不存在」而报错
// ——那会让一次纯渠道改动退回 500。表不存在的语义就是「这个库里没有任何成员关系」，
// 所以返回 ok=false，调用方给空集合（不是 nil）。
func channelAccessPlanMembershipsQ(ctx context.Context) (*gorm.DB, bool) {
	handle := db.GetDB()
	if handle == nil {
		return nil, false
	}
	q := handle.WithContext(ctx)
	if !q.Migrator().HasTable(&model.AccessPlanChannel{}) {
		return nil, false
	}
	return q, true
}

// channelEnsureExistsForAccessPlans 用最小查询（只取 id、Limit 1）确认渠道存在。
//
// 为什么必须查：access_plan_channels 没有外键约束，直接给一个已删 / 不存在的渠道建关系行，
// 库会照收——于是留下一行永远不生效、方案页还点不进去的孤儿成员。
// 错误口径与具体渠道入口一致（"channel not found"），并额外包上 gorm.ErrRecordNotFound，
// 让 errors.Is 判法也能成立；它**不是** ErrInvalidChannelAccessPlans——入参那个 ID 本身合法，
// 只是目标已经不在了，回 400（参数错）会把运维引到错误方向。
func channelEnsureExistsForAccessPlans(q *gorm.DB, channelID int) error {
	ids := make([]int, 0, 1)
	if err := q.Model(&model.Channel{}).Where("id = ?", channelID).Limit(1).Pluck("id", &ids).Error; err != nil {
		return fmt.Errorf("load channel %d: %w", channelID, err)
	}
	if len(ids) == 0 {
		return fmt.Errorf("channel not found: %w", gorm.ErrRecordNotFound)
	}
	return nil
}

// sortedDistinctChannelPlanIDs 升序去重并丢掉非正数，返回永不为 nil 的切片。
// （方案 ID 与路由档案 ID 共用：两者都只需要「去重 + 升序 + 非 nil」。）
func sortedDistinctChannelPlanIDs(planIDs []int) []int {
	want := make([]int, 0, len(planIDs))
	seen := make(map[int]bool, len(planIDs))
	for _, planID := range planIDs {
		if planID <= 0 || seen[planID] {
			continue
		}
		seen[planID] = true
		want = append(want, planID)
	}
	sort.Ints(want)
	return want
}

// channelValidateAccessPlanIDs 是渠道方案绑定的**唯一**入参校验/归一入口：
//   - 任何 <= 0 的 ID 直接回哨兵错误，不静默丢弃（丢弃等于替调用方改意图）；
//   - 去重 + 升序：同一集合的不同书写顺序写出来是同一行序，diff 稳定；
//   - 每个 ID 都必须在 access_plans 里存在：绑一个不存在的方案只会留下永不适用的关系行。
//
// 返回的切片永不为 nil（空集合 = []）；错误一律包 ErrInvalidChannelAccessPlans，
// handler 才能把它判成 400 而不是 500。
func channelValidateAccessPlanIDs(q *gorm.DB, planIDs []int) ([]int, error) {
	want := make([]int, 0, len(planIDs))
	seen := make(map[int]bool, len(planIDs))
	for _, planID := range planIDs {
		if planID <= 0 {
			return nil, fmt.Errorf("%w: plan id %d", ErrInvalidChannelAccessPlans, planID)
		}
		if seen[planID] {
			continue
		}
		seen[planID] = true
		want = append(want, planID)
	}
	sort.Ints(want)
	if len(want) == 0 {
		return want, nil
	}
	if q == nil {
		return nil, fmt.Errorf("%w: database is not initialized", ErrInvalidChannelAccessPlans)
	}
	if !q.Migrator().HasTable(&model.AccessPlan{}) {
		// 没有方案表 = 一个方案都不存在：按「找不到」处理，不把裸 SQL 错误当 500 抛给运营商。
		return nil, fmt.Errorf("%w: plan %d not found", ErrInvalidChannelAccessPlans, want[0])
	}
	found := make([]int, 0, len(want))
	if err := q.Model(&model.AccessPlan{}).Where("id IN ?", want).Pluck("id", &found).Error; err != nil {
		return nil, fmt.Errorf("load access plans: %w", err)
	}
	have := make(map[int]bool, len(found))
	for _, planID := range found {
		have[planID] = true
	}
	for _, planID := range want {
		if !have[planID] {
			return nil, fmt.Errorf("%w: plan %d not found", ErrInvalidChannelAccessPlans, planID)
		}
	}
	return want, nil
}

// ChannelAccessPlanIDsByChannel 一次读出**全部渠道**的方案成员关系（channel_id → 升序方案 ID），
// 供 ChannelList 一次查询补齐整个列表，不必按渠道各查一遍。
//
// 没有成员关系的渠道不会出现在 map 里（调用方按空集合处理）；成员表不存在的库返回空 map（非 nil）。
func ChannelAccessPlanIDsByChannel(ctx context.Context) (map[int][]int, error) {
	out := make(map[int][]int)
	q, ok := channelAccessPlanMembershipsQ(ctx)
	if !ok {
		return out, nil
	}
	var rows []model.AccessPlanChannel
	if err := q.Model(&model.AccessPlanChannel{}).Select("plan_id", "channel_id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load channel access plan memberships: %w", err)
	}
	grouped := make(map[int][]int, len(rows))
	for _, row := range rows {
		if row.ChannelID <= 0 || row.PlanID <= 0 {
			continue
		}
		grouped[row.ChannelID] = append(grouped[row.ChannelID], row.PlanID)
	}
	for channelID, planIDs := range grouped {
		out[channelID] = sortedDistinctChannelPlanIDs(planIDs)
	}
	return out, nil
}

// ChannelAccessPlanIDs 读单个渠道的方案成员关系（升序、去重、永不为 nil）。
// 成员表不存在的库返回空切片——理由见 channelAccessPlanMembershipsQ。
func ChannelAccessPlanIDs(channelID int, ctx context.Context) ([]int, error) {
	if channelID <= 0 {
		return nil, fmt.Errorf("invalid channel id")
	}
	q, ok := channelAccessPlanMembershipsQ(ctx)
	if !ok {
		return []int{}, nil
	}
	return channelAccessPlanIDsTx(q, channelID)
}

// channelAccessPlanIDsFrom 从全量快照里取某个渠道的成员集合；没有时给空切片（非 nil），
// 让渠道 JSON 的 access_plan_ids 永远是数组而不是 null。
func channelAccessPlanIDsFrom(memberships map[int][]int, channelID int) []int {
	if planIDs, ok := memberships[channelID]; ok && planIDs != nil {
		return planIDs
	}
	return []int{}
}

// channelAccessPlanIDsTx 同上，但复用调用方给的句柄（可能是事务），不做表存在性判断。
func channelAccessPlanIDsTx(q *gorm.DB, channelID int) ([]int, error) {
	planIDs := make([]int, 0)
	if err := q.Model(&model.AccessPlanChannel{}).Where("channel_id = ?", channelID).Pluck("plan_id", &planIDs).Error; err != nil {
		return nil, fmt.Errorf("load channel %d access plans: %w", channelID, err)
	}
	return sortedDistinctChannelPlanIDs(planIDs), nil
}

// ChannelUpdateAccessPlans 把渠道的方案成员关系整体换成 planIDs，并同步相关的 route targets。
//
// 语义（与渠道 PATCH 里 access_plan_ids 的指针语义一一对应）：
//   - planIDs 是**全集**：传进来的就是最终状态，缺的删、多的加，不做增量猜测；
//   - 校验先于任何写：ID 非法或方案不存在时一行都不动（ChannelUpdate 在开渠道事务之前就校验，
//     ChannelCreate 在建行之前校验），拿不到「绑定了一半」的中间态；
//   - 渠道必须存在：成员表没外键，直接给已删 / 不存在的渠道写关系行只会留孤儿，
//     所以这里先做一次只取 id 的存在性查询，不存在就回 "channel not found"（不是 400）；
//   - 解绑连带清目标行：被摘掉的方案，若它所属的路由档案下**再没有别的方案**把这个渠道当成员，
//     就把该档案所有规则下这个渠道的 target 行一起删掉（档案级 target 行是多方案共享的，
//     别的档还勾着它时删掉就是替那个档改路由）；
//   - 提交后先重建方案缓存（accessPlanRefreshCache）再跑同步（AccessPlanSyncEnabledChannels）：
//     同步靠方案 / 档案缓存判断方案与档案还在不在（成员关系它自己从 DB 直接读），顺序反了
//     就会拿旧缓存决定加不加目标行。
//
// 返回归一后的集合（升序去重），调用方据此回填响应。
func ChannelUpdateAccessPlans(channelID int, planIDs []int, ctx context.Context) ([]int, error) {
	return channelUpdateAccessPlansWithRevision(channelID, planIDs, ctx, true)
}

func channelUpdateAccessPlansWithRevision(channelID int, planIDs []int, ctx context.Context, bumpRevision bool) ([]int, error) {
	lockPlanWrite()
	defer unlockPlanWrite()
	if channelID <= 0 {
		return nil, fmt.Errorf("%w: channel id %d", ErrInvalidChannelAccessPlans, channelID)
	}
	handle := db.GetDB()
	if handle == nil {
		return nil, fmt.Errorf("%w: database is not initialized", ErrInvalidChannelAccessPlans)
	}
	q := handle.WithContext(ctx)
	// 成员表不存在（渠道单表测试库）：显式清空（want 为空）是干净的空操作。
	// 保留原有的预检语义，但不写任何行。
	wantPre, err := channelValidateAccessPlanIDs(q, planIDs)
	if err != nil {
		return nil, err
	}
	if !q.Migrator().HasTable(&model.AccessPlanChannel{}) {
		if len(wantPre) == 0 {
			return wantPre, nil
		}
		return nil, fmt.Errorf("store channel %d access plans: %w", channelID, errChannelAccessPlanStorage)
	}
	var want []int
	var changed bool
	err = db.WriteTx(ctx, func(tx *gorm.DB) error {
		if err := lockAccessPlanGraphForChannelTx(tx, channelID, wantPre); err != nil {
			return err
		}
		current, err := lockChannelTx(tx, channelID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("channel not found: %w", gorm.ErrRecordNotFound)
			}
			return err
		}
		var added, removed []int
		want, added, removed, err = channelUpdateAccessPlansTx(tx, channelID, wantPre)
		if err != nil {
			return err
		}
		changed = len(added) > 0 || len(removed) > 0
		if bumpRevision {
			// Plan-side membership write is part of the channel CAS boundary: bump the
			// channel revision conditionally in the same transaction.
			res := tx.Model(&model.Channel{}).
				Where("id = ? AND config_revision = ?", channelID, current.ConfigRevision).
				UpdateColumn("config_revision", current.ConfigRevision+1)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrChannelRevisionConflict
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	_ = changed
	if err := channelRefreshCacheByID(channelID, ctx); err != nil {
		markChannelSyncPending(channelID, err)
	}
	_ = runChannelPostCommitSync(ctx, channelID, true)
	return want, nil
}

// channelUpdateAccessPlansTx replaces one channel's plan memberships inside the
// caller's transaction (no commit/refresh/sync here).
func channelUpdateAccessPlansTx(tx *gorm.DB, channelID int, planIDs []int) (want []int, added []int, removed []int, err error) {
	want, err = channelValidateAccessPlanIDs(tx, planIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	if !tx.Migrator().HasTable(&model.AccessPlanChannel{}) {
		if len(want) == 0 {
			return want, nil, nil, nil
		}
		return nil, nil, nil, fmt.Errorf("store channel %d access plans: %w", channelID, errChannelAccessPlanStorage)
	}
	prev, err := channelAccessPlanIDsTx(tx, channelID)
	if err != nil {
		return nil, nil, nil, err
	}
	wantSet := make(map[int]bool, len(want))
	for _, planID := range want {
		wantSet[planID] = true
	}
	prevSet := make(map[int]bool, len(prev))
	for _, planID := range prev {
		prevSet[planID] = true
	}
	added = make([]int, 0, len(want))
	for _, planID := range want {
		if !prevSet[planID] {
			added = append(added, planID)
		}
	}
	removed = make([]int, 0, len(prev))
	for _, planID := range prev {
		if !wantSet[planID] {
			removed = append(removed, planID)
		}
	}
	if len(added) > 0 {
		rows := make([]model.AccessPlanChannel, 0, len(added))
		for _, planID := range added {
			rows = append(rows, model.AccessPlanChannel{PlanID: planID, ChannelID: channelID})
		}
		if err := tx.Create(&rows).Error; err != nil {
			return nil, nil, nil, fmt.Errorf("bind channel %d access plans: %w", channelID, err)
		}
	}
	if len(removed) > 0 {
		if err := tx.Where("channel_id = ? AND plan_id IN ?", channelID, removed).
			Delete(&model.AccessPlanChannel{}).Error; err != nil {
			return nil, nil, nil, fmt.Errorf("unbind channel %d access plans: %w", channelID, err)
		}
		if err := channelUnlinkPlanTargetsTx(tx, channelID, removed); err != nil {
			return nil, nil, nil, err
		}
	}
	return want, added, removed, nil
}

// channelUnlinkPlanTargetsTx 清掉「刚从本渠道摘掉的方案」在这个渠道上留下的 route target 行。
//
// 范围判定，逐层都有存在理由：
//  1. 只看被摘掉的方案，取它们各自的路由档案（route_profile_id）；档案为 0 的没有规则，跳过；
//  2. 同一档案下**还有别的方案**把这个渠道当成员时，这个档案一行都不动：target 行挂在档案上，
//     别的档还要它，删掉等于替那个档改路由；
//  3. 整个档案再没有方案保留这个渠道时，删掉该档案**所有规则下**这个渠道的 target 行
//     （跨规则删：同一个渠道/模型可能散在多条规则里，只删一条会留下另一条仍然可路由）；
//  4. 本函数只删 target 行，不碰规则行：一条规则要不要因为「一个目标都不剩」而消失，
//     由顺后的同步（AccessPlanSyncEnabledChannels）按它自己的口径决定——那里能分清「从来没
//     配过的空壳」与「管理员亲手改过的空规则」，在这里猜一个只会一边漏清、一边误删配置。
func channelUnlinkPlanTargetsTx(tx *gorm.DB, channelID int, unboundPlanIDs []int) error {
	if channelID <= 0 || len(unboundPlanIDs) == 0 {
		return nil
	}
	if !tx.Migrator().HasTable(&model.AccessPlan{}) ||
		!tx.Migrator().HasTable(&model.AccessRouteRule{}) ||
		!tx.Migrator().HasTable(&model.AccessRouteTarget{}) {
		// 方案 / 规则 / 目标表缺一张（渠道单表测试库、或方案体系还没迁完）：没有目标行可清。
		return nil
	}
	var plans []model.AccessPlan
	if err := tx.Select("id", "route_profile_id").Where("id IN ?", unboundPlanIDs).Find(&plans).Error; err != nil {
		return fmt.Errorf("load unbound access plans: %w", err)
	}
	profileIDs := make([]int, 0, len(plans))
	for _, plan := range plans {
		if plan.RouteProfileID > 0 {
			profileIDs = append(profileIDs, plan.RouteProfileID)
		}
	}
	profileIDs = sortedDistinctChannelPlanIDs(profileIDs)
	if len(profileIDs) == 0 {
		return nil
	}

	siblingPlanIDs := make([]int, 0)
	if err := tx.Model(&model.AccessPlan{}).Where("route_profile_id IN ?", profileIDs).Pluck("id", &siblingPlanIDs).Error; err != nil {
		return fmt.Errorf("load sibling access plans: %w", err)
	}
	sharedProfiles := make([]int, 0)
	if len(siblingPlanIDs) > 0 {
		sharingPlanIDs := make([]int, 0)
		if err := tx.Model(&model.AccessPlanChannel{}).
			Where("plan_id IN ? AND channel_id = ?", siblingPlanIDs, channelID).
			Pluck("plan_id", &sharingPlanIDs).Error; err != nil {
			return fmt.Errorf("load sibling plan memberships: %w", err)
		}
		if len(sharingPlanIDs) > 0 {
			if err := tx.Model(&model.AccessPlan{}).Where("id IN ?", sharingPlanIDs).
				Pluck("route_profile_id", &sharedProfiles).Error; err != nil {
				return fmt.Errorf("load shared route profiles: %w", err)
			}
		}
	}
	sharedSet := make(map[int]bool, len(sharedProfiles))
	for _, profileID := range sharedProfiles {
		if profileID > 0 {
			sharedSet[profileID] = true
		}
	}
	orphanedProfiles := make([]int, 0, len(profileIDs))
	for _, profileID := range profileIDs {
		if !sharedSet[profileID] {
			orphanedProfiles = append(orphanedProfiles, profileID)
		}
	}
	if len(orphanedProfiles) == 0 {
		return nil
	}

	ruleIDs := make([]int, 0)
	if err := tx.Model(&model.AccessRouteRule{}).Where("route_profile_id IN ?", orphanedProfiles).Pluck("id", &ruleIDs).Error; err != nil {
		return fmt.Errorf("load route rules for unbound plans: %w", err)
	}
	if len(ruleIDs) == 0 {
		return nil
	}
	if err := tx.Where("route_rule_id IN ? AND channel_id = ?", ruleIDs, channelID).
		Delete(&model.AccessRouteTarget{}).Error; err != nil {
		return fmt.Errorf("delete channel %d unbound route targets: %w", channelID, err)
	}
	return nil
}
