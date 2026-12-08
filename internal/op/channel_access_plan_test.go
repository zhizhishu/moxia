package op

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 本文件：渠道 → 方案绑定（access_plan_channels 是唯一真值，channels JSON 上的
// access_plan_ids 只是投影）在**建档侧**的验收，以及三个读写入口的口径：
//   - ChannelCreate 带 plan ids：去重升序落成员，启用渠道的 route target 在建档这一步就出现，
//     AccessPlanList.member_channel_ids 与 ChannelList.access_plan_ids 两个投影同时反映；
//   - 0 / -1 / 不存在的方案：ErrInvalidChannelAccessPlans（handler 据此回 400），一行都不留；
//   - 省略 IDs：极简「只有 channels 表」的库里也必须照常成功，投影是非 nil 空数组。
//
// 更新/删除侧见 channel_access_plan_update_test.go。方案页自己的成员入口
// （AccessPlanUpdateMemberChannels）与剪枝的更细口径归 access_plan_*_test.go，不在这里重复。

// channelPlanIDsPtr 造一个显式非 nil 的指针切片。空 slice 与 nil 在
// ChannelUpdateRequest.AccessPlanIDs 上是两种语义（nil = 本次没提、成员不动；
// [] = 显式清空、全部解绑），所以不能用 variadic 直传（无参时是 nil）。
func channelPlanIDsPtr(ids ...int) *[]int {
	out := make([]int, 0, len(ids))
	out = append(out, ids...)
	return &out
}

// channelPlanSorted 复制后升序排序：实现应当返回「去重升序」，比较前先把期望值归一。
func channelPlanSorted(ids []int) []int {
	out := append([]int(nil), ids...)
	slices.Sort(out)
	return out
}

// channelPlanStoredRows 读 access_plan_channels 里某个渠道的成员行（plan_id 升序）。
func channelPlanStoredRows(t *testing.T, ctx context.Context, channelID int) []model.AccessPlanChannel {
	t.Helper()
	rows := make([]model.AccessPlanChannel, 0, 2)
	if err := db.GetDB().WithContext(ctx).Where("channel_id = ?", channelID).
		Order("plan_id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("load access_plan_channels rows of channel %d: %v", channelID, err)
	}
	return rows
}

// channelPlanStoredIDs 把成员行摊成 plan ID 升序切片（空 = 没有成员）。
func channelPlanStoredIDs(t *testing.T, ctx context.Context, channelID int) []int {
	t.Helper()
	rows := channelPlanStoredRows(t, ctx, channelID)
	ids := make([]int, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.PlanID)
	}
	return ids
}

// channelPlanTotalRows 数全库的成员行：非法入参的用例靠它证明「一行都没写」。
func channelPlanTotalRows(t *testing.T, ctx context.Context) int64 {
	t.Helper()
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlanChannel{}).Count(&count).Error; err != nil {
		t.Fatalf("count access_plan_channels: %v", err)
	}
	return count
}

// channelPlanTargetChannelIDs 从方案缓存里读「指定请求模型」的 target 渠道（升序去重）。
// 走方案缓存而不是先找规则：方案页/画布看到的正是这份投影。
func channelPlanTargetChannelIDs(t *testing.T, ctx context.Context, planID int, requestModel string) []int {
	t.Helper()
	plan, err := accessPlanGetCached(planID, ctx)
	if err != nil {
		t.Fatalf("load plan %d: %v", planID, err)
	}
	ids := make([]int, 0, len(plan.RouteTargets))
	for _, target := range plan.RouteTargets {
		if target.RequestModel == requestModel {
			ids = append(ids, target.ChannelID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// channelPlanProfileTargetRows 直接读库：一个路由档案下、某个渠道的全部 target 行。
// 剪枝要删的正是这些行，缓存投影可能还没重建，所以这里读真值；order 固定便于比对前后。
func channelPlanProfileTargetRows(t *testing.T, ctx context.Context, routeProfileID, channelID int) []model.AccessRouteTarget {
	t.Helper()
	ruleIDs := make([]int, 0, 2)
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteRule{}).
		Where("route_profile_id = ?", routeProfileID).Pluck("id", &ruleIDs).Error; err != nil {
		t.Fatalf("load route rules of profile %d: %v", routeProfileID, err)
	}
	if len(ruleIDs) == 0 {
		return nil
	}
	targets := make([]model.AccessRouteTarget, 0, 2)
	if err := db.GetDB().WithContext(ctx).
		Where("route_rule_id IN ? AND channel_id = ?", ruleIDs, channelID).
		Order("id ASC").Find(&targets).Error; err != nil {
		t.Fatalf("load targets of profile %d channel %d: %v", routeProfileID, channelID, err)
	}
	return targets
}

// channelPlanMembershipCount 从真值侧数「某个方案 × 某个渠道」的成员行：删除/解绑之后
// 不该再有这一行（缓存投影是否已重建另说，真值必须干净）。
func channelPlanMembershipCount(t *testing.T, ctx context.Context, planID, channelID int) int64 {
	t.Helper()
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlanChannel{}).
		Where("plan_id = ? AND channel_id = ?", planID, channelID).Count(&count).Error; err != nil {
		t.Fatalf("count membership rows of plan %d channel %d: %v", planID, channelID, err)
	}
	return count
}

// channelPlanListedChannel 从 ChannelList 的投影里取一个渠道：管理页读的就是这条路径。
func channelPlanListedChannel(t *testing.T, ctx context.Context, id int) model.Channel {
	t.Helper()
	channels, err := ChannelList(ctx)
	if err != nil {
		t.Fatalf("list channels: %v", err)
	}
	for _, channel := range channels {
		if channel.ID == id {
			return channel
		}
	}
	t.Fatalf("channel %d missing from ChannelList", id)
	return model.Channel{}
}

// channelPlanHasChannelNamed 判断 ChannelList 里有没有这个名字（被拒的建档不许留下半条）。
func channelPlanHasChannelNamed(t *testing.T, ctx context.Context, name string) bool {
	t.Helper()
	channels, err := ChannelList(ctx)
	if err != nil {
		t.Fatalf("list channels: %v", err)
	}
	for _, channel := range channels {
		if channel.Name == name {
			return true
		}
	}
	return false
}

// channelPlanMemberIDs 从 AccessPlanList 的投影里读某个方案的 member_channel_ids。
// 顺带断言每个方案的这条投影都不是 nil：前端拿到的永远是数组。
func channelPlanMemberIDs(t *testing.T, ctx context.Context, planID int) []int {
	t.Helper()
	plans, err := AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list access plans: %v", err)
	}
	for _, plan := range plans {
		if plan.MemberChannelIDs == nil {
			t.Fatalf("plan %s member_channel_ids must never be nil", plan.Slug)
		}
		if plan.ID == planID {
			return plan.MemberChannelIDs
		}
	}
	t.Fatalf("plan %d missing from AccessPlanList", planID)
	return nil
}

// 建档时带上 plan ids：成员关系去重升序落库，四条读路径立刻都反映出来，而且因为渠道是
// 启用的、模型也对得上，同步必须在建档这一步就把 route target 建好（不是等后台任务）。
func TestChannelCreateBindsAccessPlansAndSyncsTargets(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	svip := planBySlug(t, ctx, "svip")
	want := channelPlanSorted([]int{vip.ID, svip.ID})

	channel := model.Channel{
		Name:          "channel-plan-create",
		Enabled:       true,
		Model:         "channel-plan-create-model",
		AccessPlanIDs: []int{svip.ID, vip.ID, svip.ID},
	}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel with access plans: %v", err)
	}
	if !slices.Equal(channel.AccessPlanIDs, want) {
		t.Fatalf("created channel access_plan_ids = %v, want sorted dedup %v", channel.AccessPlanIDs, want)
	}
	if got := channelPlanStoredIDs(t, ctx, channel.ID); !slices.Equal(got, want) {
		t.Fatalf("access_plan_channels rows = %v, want %v", got, want)
	}
	got, err := ChannelAccessPlanIDs(channel.ID, ctx)
	if err != nil {
		t.Fatalf("ChannelAccessPlanIDs: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ChannelAccessPlanIDs = %v, want %v", got, want)
	}
	byChannel, err := ChannelAccessPlanIDsByChannel(ctx)
	if err != nil {
		t.Fatalf("ChannelAccessPlanIDsByChannel: %v", err)
	}
	if got := byChannel[channel.ID]; !slices.Equal(got, want) {
		t.Fatalf("ChannelAccessPlanIDsByChannel[%d] = %v, want %v", channel.ID, got, want)
	}

	// 两条读路径（缓存直读 / 管理页列表投影）都必须给非 nil 的有序数组。
	direct, err := ChannelGet(channel.ID, ctx)
	if err != nil {
		t.Fatalf("ChannelGet: %v", err)
	}
	if direct.AccessPlanIDs == nil || !slices.Equal(direct.AccessPlanIDs, want) {
		t.Fatalf("ChannelGet access_plan_ids = %#v, want %v", direct.AccessPlanIDs, want)
	}
	if listed := channelPlanListedChannel(t, ctx, channel.ID); listed.AccessPlanIDs == nil || !slices.Equal(listed.AccessPlanIDs, want) {
		t.Fatalf("ChannelList access_plan_ids = %#v, want %v", listed.AccessPlanIDs, want)
	}

	// 方案侧投影：勾上的方案都能看到这个渠道；没有勾到它的方案是空数组而不是 nil。
	for _, planID := range want {
		if ids := channelPlanMemberIDs(t, ctx, planID); !slices.Contains(ids, channel.ID) {
			t.Fatalf("plan %d member_channel_ids = %v, want it to contain channel %d", planID, ids, channel.ID)
		}
	}
	ssvip := planBySlug(t, ctx, "ssvip")
	if ids := channelPlanMemberIDs(t, ctx, ssvip.ID); slices.Contains(ids, channel.ID) {
		t.Fatalf("plan ssvip must not gain a membership that was never requested, got %v", ids)
	}

	// route target：建档即生效（vip / svip 各自的档案各一行，不多不少）。
	for _, planID := range want {
		if got := channelPlanTargetChannelIDs(t, ctx, planID, "channel-plan-create-model"); !slices.Equal(got, []int{channel.ID}) {
			t.Fatalf("plan %d route targets for the new model = %v, want [%d]", planID, got, channel.ID)
		}
	}
	for _, profileID := range []int{vip.RouteProfileID, svip.RouteProfileID} {
		if rows := channelPlanProfileTargetRows(t, ctx, profileID, channel.ID); len(rows) != 1 {
			t.Fatalf("route profile %d must hold exactly one target row for the new channel, got %#v", profileID, rows)
		}
	}
}

// 非法绑定（0 / 负数 / 不存在的方案）在建档上必须是同一个哨兵错误，而且整个建档回滚：
// 没有渠道行、没有成员行、缓存里也查不到这个名字。
func TestChannelCreateRejectsInvalidAccessPlans(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	before := channelPlanTotalRows(t, ctx)

	for _, tc := range []struct {
		name string
		ids  []int
	}{
		{"zero", []int{0}},
		{"negative", []int{-1}},
		{"missing plan", []int{999999}},
		{"valid then zero", []int{vip.ID, 0}},
	} {
		channel := model.Channel{
			Name:          "channel-plan-invalid-" + tc.name,
			Enabled:       true,
			Model:         "channel-plan-invalid-model",
			AccessPlanIDs: tc.ids,
		}
		if err := ChannelCreate(&channel, ctx); !errors.Is(err, ErrInvalidChannelAccessPlans) {
			t.Fatalf("%s: want ErrInvalidChannelAccessPlans, got %v", tc.name, err)
		}
		var rows int64
		if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).
			Where("name = ?", channel.Name).Count(&rows).Error; err != nil {
			t.Fatalf("%s: count channels: %v", tc.name, err)
		}
		if rows != 0 {
			t.Fatalf("%s: a rejected create must not leave a channel row", tc.name)
		}
		if channelPlanHasChannelNamed(t, ctx, channel.Name) {
			t.Fatalf("%s: a rejected create must not enter the channel cache", tc.name)
		}
		if after := channelPlanTotalRows(t, ctx); after != before {
			t.Fatalf("%s: a rejected create wrote %d membership rows", tc.name, after-before)
		}
	}
}

// 「只有 channels/channel_keys 表」的库（迁移还没跑到 / 老库只装了渠道）：省略 access_plan_ids
// 的建档必须照常成功，投影是非 nil 空数组，只读入口也不许因为没有 access_plan_channels 表就报错。
// 否则上线顺序一变（新二进制先起、迁移后跑），整个渠道页都存不了。
func TestChannelAccessPlansOnChannelOnlyDatabase(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	for _, table := range []string{"access_plan_channels", "access_plans"} {
		if err := db.GetDB().Migrator().DropTable(table); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
		if db.GetDB().Migrator().HasTable(table) {
			t.Fatalf("precondition: %s must be gone", table)
		}
	}
	// 冷启动现场：方案缓存也是空的（进程刚起、还没人读过方案）。
	accessPlanCache.Clear()

	channel := model.Channel{Name: "channel-plan-minimal", Enabled: true, Model: "channel-plan-minimal-model"}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel on a channel-only database: %v", err)
	}
	if channel.AccessPlanIDs == nil || len(channel.AccessPlanIDs) != 0 {
		t.Fatalf("omitted access_plan_ids must project as a non-nil empty slice, got %#v", channel.AccessPlanIDs)
	}
	stored, err := ChannelGet(channel.ID, ctx)
	if err != nil {
		t.Fatalf("ChannelGet on a channel-only database: %v", err)
	}
	if stored.AccessPlanIDs == nil || len(stored.AccessPlanIDs) != 0 {
		t.Fatalf("ChannelGet access_plan_ids = %#v, want non-nil empty", stored.AccessPlanIDs)
	}
	ids, err := ChannelAccessPlanIDs(channel.ID, ctx)
	if err != nil {
		t.Fatalf("ChannelAccessPlanIDs without a membership table: %v", err)
	}
	if len(ids) != 0 {
		t.Fatalf("ChannelAccessPlanIDs without a membership table = %v, want empty", ids)
	}
	byChannel, err := ChannelAccessPlanIDsByChannel(ctx)
	if err != nil {
		t.Fatalf("ChannelAccessPlanIDsByChannel without a membership table: %v", err)
	}
	if len(byChannel) != 0 {
		t.Fatalf("ChannelAccessPlanIDsByChannel without a membership table = %v, want empty", byChannel)
	}

	// 纯渠道改动同样不能因为「方案体系整套不存在」而失败：
	//   - 不提交 access_plan_ids（nil）走「读回现有绑定」分支 → 非 nil 空切片，改名照常落库；
	//   - 显式 [] 走 ChannelUpdateAccessPlans 的「缺表 + 空集合 = 干净空操作」分支。
	// 两种情况都不许凭空建表 / 播种方案。
	renamed := "channel-plan-minimal-renamed"
	renamedChannel, err := ChannelUpdate(&model.ChannelUpdateRequest{ID: channel.ID, Name: &renamed}, ctx)
	if err != nil {
		t.Fatalf("rename on a channel-only database (access_plan_ids nil): %v", err)
	}
	if renamedChannel.AccessPlanIDs == nil || len(renamedChannel.AccessPlanIDs) != 0 {
		t.Fatalf("nil access_plan_ids must project as a non-nil empty slice, got %#v", renamedChannel.AccessPlanIDs)
	}
	if renamedChannel.Name != renamed {
		t.Fatalf("rename response name = %q, want %q", renamedChannel.Name, renamed)
	}
	cleared, err := ChannelUpdate(&model.ChannelUpdateRequest{ID: channel.ID, AccessPlanIDs: channelPlanIDsPtr()}, ctx)
	if err != nil {
		t.Fatalf("explicit empty access_plan_ids on a channel-only database: %v", err)
	}
	if cleared.AccessPlanIDs == nil || len(cleared.AccessPlanIDs) != 0 {
		t.Fatalf("explicit [] must project as a non-nil empty slice, got %#v", cleared.AccessPlanIDs)
	}
	var storedRow model.Channel
	if err := db.GetDB().WithContext(ctx).First(&storedRow, channel.ID).Error; err != nil {
		t.Fatalf("reload channel after update: %v", err)
	}
	if storedRow.Name != renamed {
		t.Fatalf("the rename must persist, got %q want %q", storedRow.Name, renamed)
	}
	for _, table := range []string{"access_plan_channels", "access_plans"} {
		if db.GetDB().Migrator().HasTable(table) {
			t.Fatalf("a channel-only database must stay plan-free, but %s exists now", table)
		}
	}
}

// 读写入口的口径：读回来的永远是非 nil 有序切片（成员表不存在时是空切片，不是 nil）。
// 非法 channelID 两个入口都拒，但错的种类不同（以源码为准）：
//   - ChannelAccessPlanIDs 只做读，回历史的普通错误 "invalid channel id"（不是绑定哨兵，
//     它不会走到 handler，没必要占用 400 的语义，见 op/channel_access_plan.go:142）；
//   - ChannelUpdateAccessPlans 是写入口，回包 ErrInvalidChannelAccessPlans 的哨兵（:184）。
func TestChannelAccessPlanReadersSortAndRejectInvalidChannelID(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	vip := planBySlug(t, ctx, "vip")
	svip := planBySlug(t, ctx, "svip")
	want := channelPlanSorted([]int{vip.ID, svip.ID})

	bound := model.Channel{
		Name:          "channel-plan-readers-bound",
		Enabled:       true,
		Model:         "channel-plan-readers-model",
		AccessPlanIDs: []int{svip.ID, vip.ID},
	}
	unbound := model.Channel{Name: "channel-plan-readers-unbound", Enabled: true, Model: "channel-plan-readers-model"}
	for _, channel := range []*model.Channel{&bound, &unbound} {
		if err := ChannelCreate(channel, ctx); err != nil {
			t.Fatalf("create channel %s: %v", channel.Name, err)
		}
	}

	if got, err := ChannelAccessPlanIDs(bound.ID, ctx); err != nil || !slices.Equal(got, want) {
		t.Fatalf("ChannelAccessPlanIDs(bound) = %v, %v; want %v", got, err, want)
	}
	if got, err := ChannelAccessPlanIDs(unbound.ID, ctx); err != nil || len(got) != 0 {
		t.Fatalf("ChannelAccessPlanIDs(unbound) = %v, %v; want empty and no error", got, err)
	}
	byChannel, err := ChannelAccessPlanIDsByChannel(ctx)
	if err != nil {
		t.Fatalf("ChannelAccessPlanIDsByChannel: %v", err)
	}
	if got := byChannel[bound.ID]; !slices.Equal(got, want) {
		t.Fatalf("ChannelAccessPlanIDsByChannel[bound] = %v, want %v", got, want)
	}
	if got := byChannel[unbound.ID]; len(got) != 0 {
		t.Fatalf("ChannelAccessPlanIDsByChannel[unbound] = %v, want no membership", got)
	}
	for _, channel := range []model.Channel{bound, unbound} {
		stored, err := ChannelGet(channel.ID, ctx)
		if err != nil {
			t.Fatalf("ChannelGet(%d): %v", channel.ID, err)
		}
		if stored.AccessPlanIDs == nil {
			t.Fatalf("ChannelGet(%d) access_plan_ids is nil, want a non-nil slice", channel.ID)
		}
	}
	if stored, err := ChannelGet(unbound.ID, ctx); err != nil || len(stored.AccessPlanIDs) != 0 {
		t.Fatalf("an unbound channel must project as an empty array, got %#v (%v)", stored, err)
	}

	for _, id := range []int{0, -3} {
		if _, err := ChannelAccessPlanIDs(id, ctx); err == nil {
			t.Fatalf("ChannelAccessPlanIDs(%d) must reject an invalid channel id", id)
		}
		if _, err := ChannelUpdateAccessPlans(id, []int{vip.ID}, ctx); !errors.Is(err, ErrInvalidChannelAccessPlans) {
			t.Fatalf("ChannelUpdateAccessPlans(%d) = %v, want the sentinel", id, err)
		}
	}
	// 被拒的写入一行都没留。
	if got := channelPlanStoredRows(t, ctx, bound.ID); len(got) != len(want) {
		t.Fatalf("rejected writes changed the existing bindings: %#v", got)
	}

	// 正数但不存在的渠道 + 合法方案：写入口的存在性守卫（op/channel_access_plan.go:54-70）
	// 回的是 "channel not found"（包 gorm.ErrRecordNotFound），**不是**
	// ErrInvalidChannelAccessPlans —— 那个 ID 本身合法，只是目标已经不在了，回 400 会把运维
	// 引到错误方向；而成员表没有外键，所以一行关系行也不许留下。
	beforeMissing := channelPlanTotalRows(t, ctx)
	if _, err := ChannelUpdateAccessPlans(999999, []int{vip.ID}, ctx); err == nil {
		t.Fatalf("writing memberships for a missing channel must fail")
	} else if errors.Is(err, ErrInvalidChannelAccessPlans) {
		t.Fatalf("a missing channel is not an invalid-parameter error, got %v", err)
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("a missing channel must surface gorm.ErrRecordNotFound, got %v", err)
	}
	if after := channelPlanTotalRows(t, ctx); after != beforeMissing {
		t.Fatalf("a rejected write for a missing channel wrote %d rows", after-beforeMissing)
	}
	if rows := channelPlanStoredRows(t, ctx, 999999); len(rows) != 0 {
		t.Fatalf("a missing channel must not gain membership rows, got %#v", rows)
	}
	// 读入口不承担存在性校验（ChannelGet / ChannelList 靠它兜底，不能因为 id 不存在就报错）：
	// 同一个 999999 读出来是空集合、无错误，与「存在但没绑定」同口径。
	if ids, err := ChannelAccessPlanIDs(999999, ctx); err != nil || len(ids) != 0 {
		t.Fatalf("ChannelAccessPlanIDs(999999) = %v, %v; want empty and no error", ids, err)
	}
}
