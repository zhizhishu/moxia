package op

import (
	"context"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 本文件：**同一次建档同时勾上两个共用同一路由档案的方案**的回归。
//
// 现场：同步过去按「方案的缓存快照」循环 —— 两个兄弟档各自的快照里都还没有规则/目标，于是
// 都去插同一条 (route_profile_id, request_model) 规则（唯一键 idx_access_route_rule）和同一条
// (route_rule_id, channel_id, upstream_model) 目标（唯一键 idx_access_route_target）。第二次
// 插入直接撞唯一约束：建档报错、绑定半截，运营看到的是「勾两个档就存不了渠道」。
//
// 口径：同一档案下的规则/目标是**档案级**的，一次建档每个模型只能长出一行规则、每个渠道每个
// 规则只能长出一行目标；档案里已经存在的空规则要直接挂上目标，不许再插一条重复规则。
// 实现上要求同步在循环里读事务内的当前规则/目标，而不是复用循环开始前的方案快照 —— 这一步
// 已经落在 op/access_plan_sync.go 的事务内 Preload（source-reviewed）；本文件是它的回归守门：
// 只要那段退回旧快照，这两个用例就会在唯一索引上失败。
//
// 用例刻意让渠道服务两个模型（不是靠减少模型绕开问题），两条路径都覆盖：
// 档案里没有任何规则；档案里已有一条同名的空规则。

func channelPlanSiblingProfile(t *testing.T, ctx context.Context, base model.AccessPlan, slug string) model.AccessPlan {
	t.Helper()
	sibling := model.AccessPlan{
		Slug:             slug,
		DisplayName:      slug,
		Enabled:          true,
		RouteProfileID:   base.RouteProfileID,
		BillingProfileID: base.BillingProfileID,
	}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatalf("create sibling plan %s on route profile %d: %v", slug, base.RouteProfileID, err)
	}
	if sibling.RouteProfileID != base.RouteProfileID {
		t.Fatalf("sibling plan must keep the shared route profile: got %d want %d", sibling.RouteProfileID, base.RouteProfileID)
	}
	return sibling
}

// channelPlanRuleCount 数一个档案下某个请求模型的规则行：唯一键保证它最多一行。
func channelPlanRuleCount(t *testing.T, ctx context.Context, routeProfileID int, requestModel string) int64 {
	t.Helper()
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteRule{}).
		Where("route_profile_id = ? AND request_model = ?", routeProfileID, requestModel).Count(&count).Error; err != nil {
		t.Fatalf("count rules of profile %d model %s: %v", routeProfileID, requestModel, err)
	}
	return count
}

// channelPlanRuleTargetRows 读一条规则下的目标行（id 升序）。
func channelPlanRuleTargetRows(t *testing.T, ctx context.Context, ruleID int) []model.AccessRouteTarget {
	t.Helper()
	targets := make([]model.AccessRouteTarget, 0, 2)
	if err := db.GetDB().WithContext(ctx).Where("route_rule_id = ?", ruleID).
		Order("id ASC").Find(&targets).Error; err != nil {
		t.Fatalf("load targets of rule %d: %v", ruleID, err)
	}
	return targets
}

// 档案里一条规则都没有：两个兄弟档在同一次建档里同时成为成员，同步只能给每个模型长出
// 一行规则 + 一行目标。老实现（按缓存快照循环）会在这里撞唯一约束，建档直接失败。
func TestChannelCreateBindsSiblingPlansSharingOneProfile(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	sibling := channelPlanSiblingProfile(t, ctx, svip, "channel-plan-sibling-create")
	want := channelPlanSorted([]int{svip.ID, sibling.ID})
	models := []string{"channel-plan-sibling-a", "channel-plan-sibling-b"}

	channel := model.Channel{
		Name:          "channel-plan-sibling-create",
		Enabled:       true,
		Model:         models[0] + "," + models[1],
		AccessPlanIDs: []int{sibling.ID, svip.ID},
	}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create a channel bound to two plans sharing one route profile: %v", err)
	}
	if got := channelPlanStoredIDs(t, ctx, channel.ID); !slices.Equal(got, want) {
		t.Fatalf("membership rows = %v, want %v", got, want)
	}
	for _, requestModel := range models {
		if count := channelPlanRuleCount(t, ctx, svip.RouteProfileID, requestModel); count != 1 {
			t.Fatalf("sibling plans must share exactly one rule for model %s, got %d", requestModel, count)
		}
	}
	// 档案级：两个模型 → 两条规则、两条目标行，不能因为两个档各跑一遍而变成四条。
	if targets := channelPlanProfileTargetRows(t, ctx, svip.RouteProfileID, channel.ID); len(targets) != len(models) {
		t.Fatalf("shared profile must hold exactly %d target rows for the channel, got %#v", len(models), targets)
	}
	for _, planID := range want {
		if ids := channelPlanMemberIDs(t, ctx, planID); !slices.Contains(ids, channel.ID) {
			t.Fatalf("plan %d member_channel_ids = %v, want it to contain channel %d", planID, ids, channel.ID)
		}
		for _, requestModel := range models {
			if got := channelPlanTargetChannelIDs(t, ctx, planID, requestModel); !slices.Equal(got, []int{channel.ID}) {
				t.Fatalf("plan %d route targets for %s = %v, want [%d]", planID, requestModel, got, channel.ID)
			}
		}
	}
}

// 档案里已有一条同名的**空**规则（管理员先在画布上建好、还没挂渠道）：两个兄弟档在同一次
// 建档里成为成员时，那条规则只能被复用并各挂一条目标，绝不能再插一条重复规则。
func TestChannelCreateReusesExistingEmptyRuleOnSharedProfile(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	sibling := channelPlanSiblingProfile(t, ctx, svip, "channel-plan-sibling-empty-rule")
	want := channelPlanSorted([]int{svip.ID, sibling.ID})
	reusedModel := "channel-plan-sibling-reused"
	freshModel := "channel-plan-sibling-fresh"

	rule := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: reusedModel}
	if err := AccessRouteRuleCreate(&rule, ctx); err != nil {
		t.Fatalf("create the pre-existing empty rule: %v", err)
	}
	if targets := channelPlanRuleTargetRows(t, ctx, rule.ID); len(targets) != 0 {
		t.Fatalf("precondition: the reused rule must start empty, got %#v", targets)
	}

	channel := model.Channel{
		Name:          "channel-plan-sibling-empty",
		Enabled:       true,
		Model:         reusedModel + "," + freshModel,
		AccessPlanIDs: []int{svip.ID, sibling.ID},
	}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create a channel bound to two plans sharing one route profile with an empty rule: %v", err)
	}
	if got := channelPlanStoredIDs(t, ctx, channel.ID); !slices.Equal(got, want) {
		t.Fatalf("membership rows = %v, want %v", got, want)
	}
	for _, requestModel := range []string{reusedModel, freshModel} {
		if count := channelPlanRuleCount(t, ctx, svip.RouteProfileID, requestModel); count != 1 {
			t.Fatalf("model %s must have exactly one rule in the shared profile, got %d", requestModel, count)
		}
	}
	// 原有的空规则被复用：同一条规则上只多出一条属于这个渠道的目标。
	if targets := channelPlanRuleTargetRows(t, ctx, rule.ID); len(targets) != 1 || targets[0].ChannelID != channel.ID {
		t.Fatalf("the pre-existing rule must gain exactly one target for the channel, got %#v", targets)
	}
	if targets := channelPlanProfileTargetRows(t, ctx, svip.RouteProfileID, channel.ID); len(targets) != 2 {
		t.Fatalf("shared profile must hold exactly two target rows for the channel (one per model), got %#v", targets)
	}
	for _, planID := range want {
		if ids := channelPlanMemberIDs(t, ctx, planID); !slices.Contains(ids, channel.ID) {
			t.Fatalf("plan %d member_channel_ids = %v, want it to contain channel %d", planID, ids, channel.ID)
		}
		if got := channelPlanTargetChannelIDs(t, ctx, planID, reusedModel); !slices.Equal(got, []int{channel.ID}) {
			t.Fatalf("plan %d route targets for %s = %v, want [%d]", planID, reusedModel, got, channel.ID)
		}
	}
}
