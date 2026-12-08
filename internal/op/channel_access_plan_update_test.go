package op

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 本文件：渠道 → 方案绑定的**更新/删除**侧验收。
//   - 更新没提 access_plan_ids（nil）= 成员原封不动，响应照样把现有绑定投影出来；
//   - 显式集合 = 整表替换：新加的档立刻同步 target，摘掉的档按档案剪掉这个渠道的 target
//     （同一路由档案下还有别的档勾着它时保留），显式 [] 全部解绑；
//   - 非法入参在**任何渠道列/成员行写入之前**就拒（哨兵错误，handler 据此回 400）；
//   - 删渠道连成员行一起清掉，不留指向已删渠道的授权。
//
// 方案页自己的成员入口（AccessPlanUpdateMemberChannels）的即时同步与剪枝细则归
// access_plan_*_test.go；这里只从「渠道侧勾选」这条路验证同样的共享档案口径。

func setupChannelAccessPlanUpdateTest(t *testing.T) (context.Context, model.AccessPlan, model.AccessPlan) {
	t.Helper()
	ctx := setupAccessPlanTest(t)
	return ctx, planBySlug(t, ctx, "vip"), planBySlug(t, ctx, "svip")
}

func createChannelAccessPlanTestChannel(t *testing.T, ctx context.Context, name, modelName string, planIDs []int) model.Channel {
	t.Helper()
	channel := model.Channel{Name: name, Enabled: true, Model: modelName, AccessPlanIDs: planIDs}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return channel
}

// 只改名字的更新（请求体里根本没有 access_plan_ids）= 成员关系一个字节都不动：
// 返回的渠道、库里的成员行、方案侧投影、以及已经建出来的 target 全都保持原样。
func TestChannelUpdateKeepsAccessPlansWhenUnmentioned(t *testing.T) {
	ctx, vip, svip := setupChannelAccessPlanUpdateTest(t)
	channel := createChannelAccessPlanTestChannel(t, ctx, "channel-plan-nil-update", "channel-plan-nil-model", []int{svip.ID, vip.ID})
	want := channelPlanSorted([]int{vip.ID, svip.ID})
	beforeRows := channelPlanStoredRows(t, ctx, channel.ID)
	if len(beforeRows) != len(want) {
		t.Fatalf("precondition: membership rows = %d, want %d", len(beforeRows), len(want))
	}

	renamed := "channel-plan-nil-update-renamed"
	updated, err := ChannelUpdate(&model.ChannelUpdateRequest{ID: channel.ID, Name: &renamed}, ctx)
	if err != nil {
		t.Fatalf("update without access_plan_ids: %v", err)
	}
	if updated.AccessPlanIDs == nil || !slices.Equal(updated.AccessPlanIDs, want) {
		t.Fatalf("update response access_plan_ids = %#v, want untouched %v", updated.AccessPlanIDs, want)
	}
	if afterRows := channelPlanStoredRows(t, ctx, channel.ID); !slices.Equal(beforeRows, afterRows) {
		t.Fatalf("a name-only update rewrote membership rows: before %#v after %#v", beforeRows, afterRows)
	}
	if got, err := ChannelAccessPlanIDs(channel.ID, ctx); err != nil || !slices.Equal(got, want) {
		t.Fatalf("ChannelAccessPlanIDs after name-only update = %v, %v; want %v", got, err, want)
	}
	for _, planID := range want {
		if ids := channelPlanMemberIDs(t, ctx, planID); !slices.Contains(ids, channel.ID) {
			t.Fatalf("plan %d lost the channel after a name-only update: %v", planID, ids)
		}
		if got := channelPlanTargetChannelIDs(t, ctx, planID, "channel-plan-nil-model"); !slices.Equal(got, []int{channel.ID}) {
			t.Fatalf("plan %d route targets = %v, want untouched [%d]", planID, got, channel.ID)
		}
	}
}

// 显式集合是整表替换：新加的档同步出 target，摘掉的档剪掉这个渠道的 target；共享同一路由
// 档案的兄弟档还勾着它时 target 必须留下（档案级 target 是几个档共用的）。
func TestChannelUpdateAccessPlanSetsSyncAndPrune(t *testing.T) {
	ctx, vip, svip := setupChannelAccessPlanUpdateTest(t)
	sibling := model.AccessPlan{
		Slug:             "channel-plan-sibling",
		DisplayName:      "Channel Plan Sibling",
		Enabled:          true,
		RouteProfileID:   svip.RouteProfileID,
		BillingProfileID: svip.BillingProfileID,
	}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatalf("create sibling plan on the same route profile: %v", err)
	}
	channel := createChannelAccessPlanTestChannel(t, ctx, "channel-plan-sets", "channel-plan-sets-model", nil)

	// 1) 一次调用同时勾上三个档，其中 svip 与 sibling **共用同一个路由档案**（乱序 + 重复）：
	// 成员去重升序，档案级规则/目标只能长一行（旧快照循环会两个档各插一遍、撞唯一键；
	// 事务内重读已落在 access_plan_sync.go，见 channel_access_plan_sibling_profile_test.go）。
	want := channelPlanSorted([]int{vip.ID, svip.ID, sibling.ID})
	updated, err := ChannelUpdate(&model.ChannelUpdateRequest{
		ID: channel.ID, AccessPlanIDs: channelPlanIDsPtr(sibling.ID, svip.ID, vip.ID, svip.ID),
	}, ctx)
	if err != nil {
		t.Fatalf("bind three access plans, two of them sharing one route profile: %v", err)
	}
	if !slices.Equal(updated.AccessPlanIDs, want) {
		t.Fatalf("access_plan_ids = %v, want sorted dedup %v", updated.AccessPlanIDs, want)
	}
	if got := channelPlanStoredIDs(t, ctx, channel.ID); !slices.Equal(got, want) {
		t.Fatalf("membership rows = %v, want %v", got, want)
	}
	for _, planID := range want {
		if got := channelPlanTargetChannelIDs(t, ctx, planID, "channel-plan-sets-model"); !slices.Equal(got, []int{channel.ID}) {
			t.Fatalf("plan %d must gain a target for the newly bound channel, got %v", planID, got)
		}
	}
	if count := channelPlanRuleCount(t, ctx, svip.RouteProfileID, "channel-plan-sets-model"); count != 1 {
		t.Fatalf("two plans sharing one profile must produce exactly one rule, got %d", count)
	}
	if rows := channelPlanProfileTargetRows(t, ctx, svip.RouteProfileID, channel.ID); len(rows) != 1 {
		t.Fatalf("a sibling plan on the same profile must reuse the single target row, got %#v", rows)
	}

	// 2) 直接写入口重设同一组：幂等，不许多长出规则/目标行。
	ids, err := ChannelUpdateAccessPlans(channel.ID, []int{sibling.ID, svip.ID, vip.ID}, ctx)
	if err != nil {
		t.Fatalf("ChannelUpdateAccessPlans: %v", err)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("ChannelUpdateAccessPlans returned %v, want %v", ids, want)
	}
	if got := channelPlanStoredIDs(t, ctx, channel.ID); !slices.Equal(got, want) {
		t.Fatalf("membership rows = %v, want %v", got, want)
	}
	if rows := channelPlanProfileTargetRows(t, ctx, svip.RouteProfileID, channel.ID); len(rows) != 1 {
		t.Fatalf("re-setting the same memberships must not duplicate target rows, got %#v", rows)
	}

	// 3) 只摘掉 svip，兄弟档还勾着同一个档案 → 那个档案下的 target 必须保留。
	wantKeep := channelPlanSorted([]int{vip.ID, sibling.ID})
	updated, err = ChannelUpdate(&model.ChannelUpdateRequest{
		ID: channel.ID, AccessPlanIDs: channelPlanIDsPtr(vip.ID, sibling.ID),
	}, ctx)
	if err != nil {
		t.Fatalf("drop svip only: %v", err)
	}
	if !slices.Equal(updated.AccessPlanIDs, wantKeep) {
		t.Fatalf("access_plan_ids = %v, want %v", updated.AccessPlanIDs, wantKeep)
	}
	if rows := channelPlanProfileTargetRows(t, ctx, svip.RouteProfileID, channel.ID); len(rows) != 1 {
		t.Fatalf("a target still shared with a sibling plan must survive, got %#v", rows)
	}
	if got := channelPlanTargetChannelIDs(t, ctx, vip.ID, "channel-plan-sets-model"); !slices.Equal(got, []int{channel.ID}) {
		t.Fatalf("vip target must stay while vip is still bound, got %v", got)
	}

	// 4) 兄弟档也摘掉 → 那个档案下没有别的档还勾着它，target 剪掉；vip 的还在。
	updated, err = ChannelUpdate(&model.ChannelUpdateRequest{ID: channel.ID, AccessPlanIDs: channelPlanIDsPtr(vip.ID)}, ctx)
	if err != nil {
		t.Fatalf("drop the sibling plan: %v", err)
	}
	if !slices.Equal(updated.AccessPlanIDs, []int{vip.ID}) {
		t.Fatalf("access_plan_ids = %v, want [%d]", updated.AccessPlanIDs, vip.ID)
	}
	if rows := channelPlanProfileTargetRows(t, ctx, svip.RouteProfileID, channel.ID); len(rows) != 0 {
		t.Fatalf("dropping the last plan of that route profile must prune the target, left %#v", rows)
	}
	if got := channelPlanTargetChannelIDs(t, ctx, vip.ID, "channel-plan-sets-model"); !slices.Equal(got, []int{channel.ID}) {
		t.Fatalf("vip target must survive, got %v", got)
	}

	// 5) 显式 []：全部解绑，成员行清零，最后一个档的 target 也剪掉。
	updated, err = ChannelUpdate(&model.ChannelUpdateRequest{ID: channel.ID, AccessPlanIDs: channelPlanIDsPtr()}, ctx)
	if err != nil {
		t.Fatalf("explicit empty access_plan_ids: %v", err)
	}
	if updated.AccessPlanIDs == nil || len(updated.AccessPlanIDs) != 0 {
		t.Fatalf("explicit [] must project as a non-nil empty slice, got %#v", updated.AccessPlanIDs)
	}
	if rows := channelPlanStoredRows(t, ctx, channel.ID); len(rows) != 0 {
		t.Fatalf("explicit [] must unbind every plan, left %#v", rows)
	}
	if rows := channelPlanProfileTargetRows(t, ctx, vip.RouteProfileID, channel.ID); len(rows) != 0 {
		t.Fatalf("unbinding every plan must prune the remaining target, left %#v", rows)
	}
	for _, plan := range []model.AccessPlan{vip, svip, sibling} {
		if rows := channelPlanMembershipCount(t, ctx, plan.ID, channel.ID); rows != 0 {
			t.Fatalf("plan %s still holds a membership row for the unbound channel", plan.Slug)
		}
	}
}

// 非法绑定在更新上同样是哨兵错误，而且必须发生在任何写入之前：同一个请求里的改名不能落库，
// 成员行、target 行都不能变。直接调 ChannelUpdateAccessPlans 也一样先校验后写。
func TestChannelUpdateRejectsInvalidAccessPlansBeforeAnyWrite(t *testing.T) {
	ctx, vip, svip := setupChannelAccessPlanUpdateTest(t)
	channel := createChannelAccessPlanTestChannel(t, ctx, "channel-plan-invalid-update", "channel-plan-invalid-update-model", []int{vip.ID})
	beforeRows := channelPlanStoredRows(t, ctx, channel.ID)
	beforeTargets := channelPlanProfileTargetRows(t, ctx, vip.RouteProfileID, channel.ID)
	if len(beforeTargets) != 1 {
		t.Fatalf("precondition: vip profile targets = %#v, want exactly one row", beforeTargets)
	}

	renamed := "channel-plan-invalid-update-renamed"
	for _, tc := range []struct {
		name string
		ids  []int
	}{
		{"zero", []int{0}},
		{"negative", []int{-9}},
		{"missing plan", []int{999999}},
		{"valid then zero", []int{svip.ID, 0}},
	} {
		if _, err := ChannelUpdate(&model.ChannelUpdateRequest{
			ID: channel.ID, Name: &renamed, AccessPlanIDs: channelPlanIDsPtr(tc.ids...),
		}, ctx); !errors.Is(err, ErrInvalidChannelAccessPlans) {
			t.Fatalf("%s: want ErrInvalidChannelAccessPlans, got %v", tc.name, err)
		}
		stored, err := ChannelGet(channel.ID, ctx)
		if err != nil {
			t.Fatalf("%s: get channel: %v", tc.name, err)
		}
		if stored.Name != channel.Name {
			t.Fatalf("%s: a rejected update renamed the channel to %q", tc.name, stored.Name)
		}
		var row model.Channel
		if err := db.GetDB().WithContext(ctx).First(&row, channel.ID).Error; err != nil {
			t.Fatalf("%s: reload channel: %v", tc.name, err)
		}
		if row.Name != channel.Name {
			t.Fatalf("%s: a rejected update persisted the new name %q", tc.name, row.Name)
		}
		if afterRows := channelPlanStoredRows(t, ctx, channel.ID); !slices.Equal(beforeRows, afterRows) {
			t.Fatalf("%s: a rejected update rewrote membership rows: before %#v after %#v", tc.name, beforeRows, afterRows)
		}
		if afterTargets := channelPlanProfileTargetRows(t, ctx, vip.RouteProfileID, channel.ID); !slices.Equal(beforeTargets, afterTargets) {
			t.Fatalf("%s: a rejected update rewrote route targets: before %#v after %#v", tc.name, beforeTargets, afterTargets)
		}
	}

	// 直接调用写入口：同样先校验后写，现有绑定一个都不许动。
	if _, err := ChannelUpdateAccessPlans(channel.ID, []int{vip.ID, 0}, ctx); !errors.Is(err, ErrInvalidChannelAccessPlans) {
		t.Fatalf("ChannelUpdateAccessPlans with a zero plan: want the sentinel, got %v", err)
	}
	if got := channelPlanStoredIDs(t, ctx, channel.ID); !slices.Equal(got, []int{vip.ID}) {
		t.Fatalf("membership after a rejected direct write = %v, want [%d]", got, vip.ID)
	}
	if got, err := ChannelAccessPlanIDs(channel.ID, ctx); err != nil || !slices.Equal(got, []int{vip.ID}) {
		t.Fatalf("ChannelAccessPlanIDs after a rejected direct write = %v, %v", got, err)
	}
}

// 删渠道连成员行一起清掉：不留下指向已删渠道的授权，也不牵连别的渠道的绑定。
func TestChannelDelRemovesAccessPlanMembership(t *testing.T) {
	ctx, vip, svip := setupChannelAccessPlanUpdateTest(t)
	keeper := createChannelAccessPlanTestChannel(t, ctx, "channel-plan-keep", "channel-plan-keep-model", []int{vip.ID})
	doomed := createChannelAccessPlanTestChannel(t, ctx, "channel-plan-doomed", "channel-plan-doomed-model", []int{svip.ID, vip.ID})
	keeperRows := channelPlanStoredRows(t, ctx, keeper.ID)
	if len(keeperRows) != 1 {
		t.Fatalf("precondition: keeper membership rows = %#v", keeperRows)
	}
	if rows := channelPlanStoredRows(t, ctx, doomed.ID); len(rows) != 2 {
		t.Fatalf("precondition: doomed membership rows = %#v, want two", rows)
	}

	if err := ChannelDel(doomed.ID, ctx); err != nil {
		t.Fatalf("delete channel: %v", err)
	}
	if rows := channelPlanStoredRows(t, ctx, doomed.ID); len(rows) != 0 {
		t.Fatalf("deleting a channel must clear its membership rows, left %#v", rows)
	}
	var channels int64
	if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).
		Where("id = ?", doomed.ID).Count(&channels).Error; err != nil {
		t.Fatalf("count channels: %v", err)
	}
	if channels != 0 {
		t.Fatalf("the deleted channel row must be gone")
	}
	if _, err := ChannelGet(doomed.ID, ctx); err == nil {
		t.Fatalf("the deleted channel must leave the channel cache too")
	}
	if afterRows := channelPlanStoredRows(t, ctx, keeper.ID); !slices.Equal(keeperRows, afterRows) {
		t.Fatalf("deleting one channel must not touch another's bindings: before %#v after %#v", keeperRows, afterRows)
	}
	if ids := channelPlanMemberIDs(t, ctx, vip.ID); !slices.Contains(ids, keeper.ID) {
		t.Fatalf("plan vip member_channel_ids = %v, want it to keep channel %d", ids, keeper.ID)
	}
}
