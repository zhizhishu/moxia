package op

import (
	"context"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 本文件：方案页「路由整表保存」（AccessPlanUpdateRouteTargets）对成员表 access_plan_channels 的
// 写入口径 —— **只加不删**。
//
// 现场：路由整表保存过去把成员表换成「这次提交里的渠道」，于是本次没出现在路由表里的成员（停用的、
// 已绑定但当前没有目标的、只服务别的请求模型的）被静默删掉，随后同步把它们的目标行一起清空。
// 取消成员只属于成员选择入口（AccessPlanUpdateMemberChannels，见 access_plan_member_sync_test.go）；
// 路由保存只负责把本次真正落成目标行的渠道补进成员集合。

func routeMemberTestChannel(t *testing.T, ctx context.Context, name, servedModel string, enabled bool) model.Channel {
	t.Helper()
	channel := model.Channel{Name: name, Enabled: enabled, Model: servedModel}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return channel
}

// routeMemberTestBindMembers 走成员选择入口写成员表（它只写成员表、不跑同步），再重建方案缓存，
// 这样「已绑定但没有目标」的存量状态才能被方案投影读回来。
func routeMemberTestBindMembers(t *testing.T, ctx context.Context, planID int, channelIDs ...int) {
	t.Helper()
	if err := AccessPlanMemberChannelsSet(planID, channelIDs, ctx); err != nil {
		t.Fatalf("bind plan %d members %v: %v", planID, channelIDs, err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatalf("refresh access plan cache after binding members: %v", err)
	}
}

func routeMemberTestRuleCount(t *testing.T, ctx context.Context, routeProfileID int) int64 {
	t.Helper()
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteRule{}).
		Where("route_profile_id = ?", routeProfileID).Count(&count).Error; err != nil {
		t.Fatalf("count rules of route profile %d: %v", routeProfileID, err)
	}
	return count
}

// 已绑定但本次路由表里没有目标的成员必须活下来：停用渠道 + 启用的零目标渠道都不许被整表保存
// 顺手删掉（删成员是成员选择 API 的事）。
func TestAccessPlanRouteSaveKeepsMembersWithoutTargets(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	saved := routeMemberTestChannel(t, ctx, "route-member-saved", "route-member-saved-up", true)
	idle := routeMemberTestChannel(t, ctx, "route-member-idle", "route-member-idle-up", true)
	disabled := routeMemberTestChannel(t, ctx, "route-member-disabled", "route-member-disabled-up", false)
	routeMemberTestBindMembers(t, ctx, vip.ID, saved.ID, idle.ID, disabled.ID)

	if _, err := AccessPlanUpdateRouteTargets(vip.ID, []model.AccessRouteTarget{{
		RequestModel:  "route-member-saved",
		ChannelID:     saved.ID,
		UpstreamModel: "route-member-saved-up",
		Priority:      1,
		Weight:        1,
		Enabled:       true,
	}}, ctx); err != nil {
		t.Fatalf("route full save: %v", err)
	}

	want := channelPlanSorted([]int{saved.ID, idle.ID, disabled.ID})
	if got := channelPlanMemberIDs(t, ctx, vip.ID); !slices.Equal(got, want) {
		t.Fatalf("route save dropped plan members: member_channel_ids = %v, want %v", got, want)
	}
	if got := channelPlanTargetChannelIDs(t, ctx, vip.ID, "route-member-saved"); !slices.Equal(got, []int{saved.ID}) {
		t.Fatalf("targets for route-member-saved = %v, want [%d]", got, saved.ID)
	}
	// 目标侧只为本次提交的渠道长行：停用 / 零目标的成员依旧没有目标行。
	for _, requestModel := range []string{"route-member-idle", "route-member-disabled"} {
		if got := channelPlanTargetChannelIDs(t, ctx, vip.ID, requestModel); len(got) != 0 {
			t.Fatalf("a member without a target must stay target-free, got %v for %s", got, requestModel)
		}
	}
}

// 本次新勾上的渠道要并进成员表；被丢弃的无效目标（上游模型为空）不算「合法新渠道」，不许借
// 整表保存混进成员集合。
func TestAccessPlanRouteSaveUnionsOnlyLegitTargetChannelsIntoMembers(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	kept := routeMemberTestChannel(t, ctx, "route-member-kept", "route-member-union-up", true)
	added := routeMemberTestChannel(t, ctx, "route-member-added", "route-member-union-up", true)
	invalid := routeMemberTestChannel(t, ctx, "route-member-invalid", "route-member-union-up", true)
	routeMemberTestBindMembers(t, ctx, vip.ID, kept.ID)

	if _, err := AccessPlanUpdateRouteTargets(vip.ID, []model.AccessRouteTarget{
		{RequestModel: "route-member-union", ChannelID: kept.ID, UpstreamModel: "route-member-union-up", Priority: 1, Weight: 1, Enabled: true},
		{RequestModel: "route-member-union", ChannelID: added.ID, UpstreamModel: "route-member-union-up", Priority: 2, Weight: 1, Enabled: true},
		// 上游模型为空：这条目标在写入口就被丢掉了，它也就不属于「本次真正落地的新渠道」。
		{RequestModel: "route-member-union", ChannelID: invalid.ID, UpstreamModel: "", Priority: 3, Weight: 1, Enabled: true},
	}, ctx); err != nil {
		t.Fatalf("route full save: %v", err)
	}

	want := channelPlanSorted([]int{kept.ID, added.ID})
	if got := channelPlanMemberIDs(t, ctx, vip.ID); !slices.Equal(got, want) {
		t.Fatalf("member_channel_ids = %v, want existing member + the new target channel %v", got, want)
	}
	if got := channelPlanTargetChannelIDs(t, ctx, vip.ID, "route-member-union"); !slices.Equal(got, []int{kept.ID, added.ID}) {
		t.Fatalf("targets for route-member-union = %v, want [%d %d]", got, kept.ID, added.ID)
	}
}

// 空路由表保存（前端把路由清空后又点保存）只清路由，不清成员：成员只能由成员选择入口取消。
func TestAccessPlanRouteSaveWithEmptyTargetsKeepsMembers(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	first := routeMemberTestChannel(t, ctx, "route-member-empty-a", "route-member-empty-up", true)
	second := routeMemberTestChannel(t, ctx, "route-member-empty-b", "route-member-empty-up", true)
	routeMemberTestBindMembers(t, ctx, vip.ID, first.ID, second.ID)
	if _, err := AccessPlanUpdateRouteTargets(vip.ID, []model.AccessRouteTarget{{
		RequestModel:  "route-member-empty",
		ChannelID:     first.ID,
		UpstreamModel: "route-member-empty-up",
		Priority:      1,
		Weight:        1,
		Enabled:       true,
	}}, ctx); err != nil {
		t.Fatalf("seed route target: %v", err)
	}

	if _, err := AccessPlanUpdateRouteTargets(vip.ID, nil, ctx); err != nil {
		t.Fatalf("empty route full save: %v", err)
	}

	if got := channelPlanMemberIDs(t, ctx, vip.ID); !slices.Equal(got, channelPlanSorted([]int{first.ID, second.ID})) {
		t.Fatalf("empty route save dropped plan members: %v", got)
	}
	// 路由侧照旧整表清空：规则（连同目标行）一条都不剩。
	if got := routeMemberTestRuleCount(t, ctx, vip.RouteProfileID); got != 0 {
		t.Fatalf("empty route save must clear the profile rules, %d left", got)
	}
}
