package op

import (
	"context"
	"errors"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 本文件：同步（AccessPlanSyncEnabledChannels）的事务收尾遍 —— 0 目标「空壳」规则的清理，
// 见 access_plan_sync_prune.go。语义边界是「只删纯空壳」：
//   - 0 目标 + 全默认值（提示词/计费/回退/优先级都没被改过）→ 删；
//   - 任何一项被管理员改过，哪怕 0 目标也留（删它就是替他改配置）；
//   - 兄弟档还勾着的目标行/规则必须留到所有方案都处理完之后，才允许判空。
// 成员写入口侧的同档案共享语义在 access_plan_member_sync_test.go 里守，这里只守同步这条路径。

func syncPruneTestCreateChannel(t *testing.T, ctx context.Context, name, models string) model.Channel {
	t.Helper()
	channel := model.Channel{Name: name, Enabled: true, Model: models}
	if err := ChannelCreate(&channel, ctx); err != nil {
		t.Fatalf("create channel %s: %v", name, err)
	}
	return channel
}

// syncPruneTestCreateRule 建一条规则：默认值按写入口 normalizeAccessRouteRule 落库。
func syncPruneTestCreateRule(t *testing.T, ctx context.Context, rule *model.AccessRouteRule) {
	t.Helper()
	if err := AccessRouteRuleCreate(rule, ctx); err != nil {
		t.Fatalf("create route rule %q: %v", rule.RequestModel, err)
	}
}

func syncPruneTestTargetCount(t *testing.T, ctx context.Context, ruleID int) int64 {
	t.Helper()
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteTarget{}).
		Where("route_rule_id = ?", ruleID).Count(&count).Error; err != nil {
		t.Fatalf("count targets of rule %d: %v", ruleID, err)
	}
	return count
}

func syncPruneTestRequireRuleGone(t *testing.T, ctx context.Context, ruleID int, what string) {
	t.Helper()
	err := db.GetDB().WithContext(ctx).First(&model.AccessRouteRule{}, ruleID).Error
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("%s: rule %d must be pruned, got err=%v", what, ruleID, err)
	}
}

func syncPruneTestRequireRuleKept(t *testing.T, ctx context.Context, ruleID int, what string) model.AccessRouteRule {
	t.Helper()
	var rule model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).First(&rule, ruleID).Error; err != nil {
		t.Fatalf("%s: rule %d must survive the prune pass, got %v", what, ruleID, err)
	}
	return rule
}

func syncPruneTestRuleChannelCount(t *testing.T, ctx context.Context, ruleID, channelID int) int64 {
	t.Helper()
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteTarget{}).
		Where("route_rule_id = ? AND channel_id = ?", ruleID, channelID).Count(&count).Error; err != nil {
		t.Fatalf("count targets of rule %d channel %d: %v", ruleID, channelID, err)
	}
	return count
}

// syncPruneTestProfileRules 按 (route_profile_id, request_model) 读规则行：用来数「共用同一个路由
// 档案的几个方案会不会各自长出一条重复规则」。
func syncPruneTestProfileRules(t *testing.T, ctx context.Context, routeProfileID int, requestModel string) []model.AccessRouteRule {
	t.Helper()
	rules := make([]model.AccessRouteRule, 0, 1)
	if err := db.GetDB().WithContext(ctx).
		Where("route_profile_id = ? AND request_model = ?", routeProfileID, requestModel).
		Order("id ASC").Find(&rules).Error; err != nil {
		t.Fatalf("load rules for model %q: %v", requestModel, err)
	}
	return rules
}

// syncPruneTestBindPlansToChannel 直接往成员表写 (plan_id, channel_id)：渠道侧的绑定入口属于 Worker1
// 的范围，这里只需要「两个方案都已经是这条渠道的成员」这个存量状态，所以直接落库再刷新方案缓存。
func syncPruneTestBindPlansToChannel(t *testing.T, ctx context.Context, channelID int, planIDs ...int) {
	t.Helper()
	rows := make([]model.AccessPlanChannel, 0, len(planIDs))
	for _, planID := range planIDs {
		rows = append(rows, model.AccessPlanChannel{PlanID: planID, ChannelID: channelID})
	}
	if err := db.GetDB().WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatalf("insert access plan members directly: %v", err)
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		t.Fatalf("refresh access plan cache after binding members: %v", err)
	}
}

// 存量空壳：升级/历史同步留下的 0 目标规则，全默认值 → 删；同一遍里，带定制字段的同形状规则和
// 仍然握着目标行的规则都必须原样留着。
func TestAccessPlanSyncPrunesPreexistingBareDeadShells(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	channel := syncPruneTestCreateChannel(t, ctx, "prune-shell-channel", "prune-live-rule")

	bare := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-bare-shell"}
	custom := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-custom-shell", FallbackMode: model.AccessRouteFallbackNone}
	live := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-live-rule"}
	for _, rule := range []*model.AccessRouteRule{&bare, &custom, &live} {
		syncPruneTestCreateRule(t, ctx, rule)
	}
	// 存量目标行直接落库（不写成员表）：升级前自动补出来的行就是这个形状。
	if err := db.GetDB().WithContext(ctx).Create(&model.AccessRouteTarget{
		RouteRuleID: live.ID, ChannelID: channel.ID, UpstreamModel: "prune-live-rule",
		Priority: 1, Weight: 1, Enabled: true,
	}).Error; err != nil {
		t.Fatalf("create live target: %v", err)
	}

	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}

	syncPruneTestRequireRuleGone(t, ctx, bare.ID, "preexisting bare dead shell")
	syncPruneTestRequireRuleKept(t, ctx, custom.ID, "empty shell customized with fallback none")
	syncPruneTestRequireRuleKept(t, ctx, live.ID, "rule that still owns a target")
	if got := syncPruneTestTargetCount(t, ctx, live.ID); got != 1 {
		t.Fatalf("the live rule's target must be untouched, got %d", got)
	}
}

// 最后一个目标行随渠道停用而消失：纯空壳跟着删，同形状但定制过的规则留着（0 目标）。
func TestAccessPlanSyncPrunesDeadShellAfterLastTargetChannelDisabled(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	channel := syncPruneTestCreateChannel(t, ctx, "prune-disable-channel", "prune-disable-a,prune-disable-b")

	bare := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-disable-a"}
	custom := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-disable-b", FallbackMode: model.AccessRouteFallbackNone}
	for _, rule := range []*model.AccessRouteRule{&bare, &custom} {
		syncPruneTestCreateRule(t, ctx, rule)
	}
	if err := AccessPlanMemberChannelsSet(svip.ID, []int{channel.ID}, ctx); err != nil {
		t.Fatalf("mark channel as svip member: %v", err)
	}
	// 第一遍：两条规则各拿一条目标行，都还不算空壳。
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("sync (seed targets): %v", err)
	}
	for _, rule := range []*model.AccessRouteRule{&bare, &custom} {
		if got := syncPruneTestTargetCount(t, ctx, rule.ID); got != 1 {
			t.Fatalf("rule %q: want 1 seeded target, got %d", rule.RequestModel, got)
		}
	}

	// 停用唯一的渠道 → 目标行全被清掉，只剩空壳规则；纯空壳删、定制的那条留。
	if err := ChannelEnabled(channel.ID, false, ctx); err != nil {
		t.Fatalf("disable channel: %v", err)
	}
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("sync (disable): %v", err)
	}
	syncPruneTestRequireRuleGone(t, ctx, bare.ID, "bare shell after its last target channel was disabled")
	kept := syncPruneTestRequireRuleKept(t, ctx, custom.ID, "customized shell (fallback none)")
	if kept.FallbackMode != model.AccessRouteFallbackNone {
		t.Fatalf("the prune pass rewrote the customization: %#v", kept)
	}
	for _, rule := range []*model.AccessRouteRule{&bare, &custom} {
		if got := syncPruneTestTargetCount(t, ctx, rule.ID); got != 0 {
			t.Fatalf("rule %q: targets must be gone after disable, got %d", rule.RequestModel, got)
		}
	}
}

// 删掉最后一个渠道：渠道缓存与 channels 表同时变空。空缓存不能一律当成「缓存还没加载」——
// 这一遍必须照常收尾（目标行清掉、空壳规则删掉），否则最后一次删渠道永远留下死壳。
func TestAccessPlanSyncPrunesDeadShellWhenLastChannelIsDeleted(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	channel := syncPruneTestCreateChannel(t, ctx, "prune-last-channel", "prune-last-model")
	rule := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-last-model"}
	syncPruneTestCreateRule(t, ctx, &rule)
	if err := AccessPlanMemberChannelsSet(svip.ID, []int{channel.ID}, ctx); err != nil {
		t.Fatalf("mark channel as svip member: %v", err)
	}
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("sync (seed target): %v", err)
	}
	if got := syncPruneTestTargetCount(t, ctx, rule.ID); got != 1 {
		t.Fatalf("want 1 seeded target, got %d", got)
	}

	if err := ChannelDel(channel.ID, ctx); err != nil {
		t.Fatalf("delete the last channel: %v", err)
	}
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("sync (last channel gone): %v", err)
	}
	syncPruneTestRequireRuleGone(t, ctx, rule.ID, "bare shell whose only channel was deleted")
	if got := syncPruneTestTargetCount(t, ctx, rule.ID); got != 0 {
		t.Fatalf("targets of the deleted channel must be evicted, got %d", got)
	}
}

// 空缓存的两种含义必须分开：库里有渠道 + 缓存空 = 缓存没加载好（整遍跳过，一个字节都不许删）；
// 库里也没渠道 = 空缓存是事实（照常清理）。
func TestAccessPlanSyncTreatsEmptyChannelCacheAsLoadedOnlyWhenDatabaseAgrees(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	rule := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-cache-miss-model"}
	syncPruneTestCreateRule(t, ctx, &rule)
	// 只写库、不进缓存 = 进程刚起来、渠道缓存还没加载的状态。
	persisted := model.Channel{Name: "prune-cache-miss-channel", Enabled: true, Model: "prune-cache-miss-model"}
	if err := db.GetDB().WithContext(ctx).Create(&persisted).Error; err != nil {
		t.Fatalf("insert a channel row without touching the cache: %v", err)
	}
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("sync (cache not loaded): %v", err)
	}
	syncPruneTestRequireRuleKept(t, ctx, rule.ID, "shell must survive a channel cache that is not loaded")

	if err := db.GetDB().WithContext(ctx).Delete(&model.Channel{}, persisted.ID).Error; err != nil {
		t.Fatalf("delete the persisted channel row: %v", err)
	}
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("sync (genuinely empty channel pool): %v", err)
	}
	syncPruneTestRequireRuleGone(t, ctx, rule.ID, "shell in a channel pool that really is empty")
}

// 定制字段的保留矩阵：这些规则 0 目标，但每一项都是管理员在这条规则上表达过的意图，一律不许删。
// 对照组是同一遍里全默认值的空壳（必须删）。
func TestAccessPlanSyncKeepsCustomizedEmptyRules(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	syncPruneTestCreateChannel(t, ctx, "prune-matrix-channel", "prune-matrix-model")

	cases := []struct {
		name  string
		model string
		rule  model.AccessRouteRule
	}{
		{"prompt text with switch on", "prune-matrix-prompt-on", model.AccessRouteRule{SystemPromptOverride: "KEEP ME", PromptOverrideEnabled: true}},
		{"prompt text with switch off", "prune-matrix-prompt-off", model.AccessRouteRule{SystemPromptOverride: "KEEP ME TOO"}},
		{"prompt audience admin only", "prune-matrix-audience", model.AccessRouteRule{PromptAudience: model.PromptAudienceAdminOnly}},
		{"billing from upstream model", "prune-matrix-billing-source", model.AccessRouteRule{BillingModelSource: model.AccessBillingModelSourceUpstream}},
		{"billing override model", "prune-matrix-billing-override", model.AccessRouteRule{BillingModelOverride: "billed-model"}},
		{"fallback none", "prune-matrix-fallback-none", model.AccessRouteRule{FallbackMode: model.AccessRouteFallbackNone}},
		{"hand-tuned priorities", "prune-matrix-tuned", model.AccessRouteRule{Mode: model.GroupModeSpread, PriorityOverridden: true}},
	}
	created := make([]model.AccessRouteRule, 0, len(cases))
	for _, tc := range cases {
		rule := tc.rule
		rule.RouteProfileID = svip.RouteProfileID
		rule.RequestModel = tc.model
		syncPruneTestCreateRule(t, ctx, &rule)
		created = append(created, rule)
	}
	bare := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-matrix-bare"}
	syncPruneTestCreateRule(t, ctx, &bare)

	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("sync: %v", err)
	}

	for idx, tc := range cases {
		kept := syncPruneTestRequireRuleKept(t, ctx, created[idx].ID, tc.name)
		if kept.SystemPromptOverride != created[idx].SystemPromptOverride ||
			kept.BillingModelOverride != created[idx].BillingModelOverride ||
			kept.FallbackMode != created[idx].FallbackMode {
			t.Fatalf("%s: the prune pass rewrote the rule: %#v", tc.name, kept)
		}
	}
	syncPruneTestRequireRuleGone(t, ctx, bare.ID, "all-default shell in the same pass")
	// 手调优先级那一条还隐含一个前提：同步不许在「零目标」时顺手把 overridden 位清零，
	// 否则这条手工规则下一遍就会被自己人当成空壳删掉。
	tuned := syncPruneTestRequireRuleKept(t, ctx, created[len(created)-1].ID, "hand-tuned priorities")
	if !tuned.PriorityOverridden {
		t.Fatalf("a zero-target spread rule must keep priority_overridden=true: %#v", tuned)
	}
}

// 同一路由档案被两个方案共用：只有「所有兄弟档都不再需要它」之后，规则才允许被判成空壳。
func TestAccessPlanSyncKeepsRuleWhileSiblingPlanStillUsesIt(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	channel := syncPruneTestCreateChannel(t, ctx, "prune-sibling-channel", "prune-sibling-model")
	rule := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "prune-sibling-model"}
	syncPruneTestCreateRule(t, ctx, &rule)
	sibling := model.AccessPlan{
		Slug: "prune-sibling-plan", DisplayName: "Prune Sibling", Enabled: true,
		RouteProfileID: svip.RouteProfileID, BillingProfileID: svip.BillingProfileID,
	}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatalf("create a sibling plan on the same route profile: %v", err)
	}
	for _, planID := range []int{svip.ID, sibling.ID} {
		if _, err := AccessPlanUpdateMemberChannels(planID, []int{channel.ID}, ctx); err != nil {
			t.Fatalf("set plan %d members: %v", planID, err)
		}
	}

	// 只有 svip 退订：兄弟档还勾着这条渠道，目标行与规则都必须留着。
	if _, err := AccessPlanUpdateMemberChannels(svip.ID, nil, ctx); err != nil {
		t.Fatalf("clear svip members: %v", err)
	}
	syncPruneTestRequireRuleKept(t, ctx, rule.ID, "rule still shared with a sibling plan")
	if got := syncPruneTestTargetCount(t, ctx, rule.ID); got != 1 {
		t.Fatalf("the target shared with the sibling plan must survive, got %d", got)
	}

	// 兄弟档也退订：这时才是真正的空壳，收尾遍在「所有方案都处理完之后」删掉它。
	if _, err := AccessPlanUpdateMemberChannels(sibling.ID, nil, ctx); err != nil {
		t.Fatalf("clear sibling members: %v", err)
	}
	syncPruneTestRequireRuleGone(t, ctx, rule.ID, "shell after every sibling membership is gone")
}

// 回归（共享路由档案的绑定安全）：同一条渠道在**一次**同步之前就已经是两个共用路由档案的方案的
// 成员，而且这个模型还没有规则。同步按方案逐个跑，后一个档必须看见前一个档刚建出来的规则 ——
// 否则会重复插一条同 (route_profile_id, request_model) 的规则（撞 idx_access_route_rule）
// 或同 (route_rule_id, channel_id) 的目标行（撞 idx_access_route_target），整遍同步报错。
func TestAccessPlanSyncCreatesOneRuleAcrossSiblingPlansSharingProfile(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	sibling := model.AccessPlan{
		Slug: "shared-profile-sibling", DisplayName: "Shared Profile Sibling", Enabled: true,
		RouteProfileID: svip.RouteProfileID, BillingProfileID: svip.BillingProfileID,
	}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatalf("create a sibling plan on the same route profile: %v", err)
	}
	channel := syncPruneTestCreateChannel(t, ctx, "shared-profile-channel", "shared-profile-model")
	// 两个档都已经勾了同一条渠道，然后只跑**一次**同步；规则此前不存在。
	syncPruneTestBindPlansToChannel(t, ctx, channel.ID, svip.ID, sibling.ID)

	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("one sync with both sibling plans already bound must not duplicate inserts: %v", err)
	}

	rules := syncPruneTestProfileRules(t, ctx, svip.RouteProfileID, "shared-profile-model")
	if len(rules) != 1 {
		t.Fatalf("want exactly 1 rule for the shared route profile, got %d: %#v", len(rules), rules)
	}
	if got := syncPruneTestTargetCount(t, ctx, rules[0].ID); got != 1 {
		t.Fatalf("want exactly 1 target on the shared rule, got %d", got)
	}
	if got := syncPruneTestRuleChannelCount(t, ctx, rules[0].ID, channel.ID); got != 1 {
		t.Fatalf("want exactly 1 target for the shared member channel, got %d", got)
	}
}

// 同上，但规则已经存在、且还没有目标行：一次同步只能给这条规则补一条成员渠道的目标行，
// 不许因为兄弟档拿着同步开始前的快照重算而插出第二条（唯一索引冲突）。
func TestAccessPlanSyncFillsOneTargetForRuleSharedBySiblingPlans(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	sibling := model.AccessPlan{
		Slug: "shared-empty-rule-sibling", DisplayName: "Shared Empty Rule Sibling", Enabled: true,
		RouteProfileID: svip.RouteProfileID, BillingProfileID: svip.BillingProfileID,
	}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatalf("create a sibling plan on the same route profile: %v", err)
	}
	channel := syncPruneTestCreateChannel(t, ctx, "shared-empty-rule-channel", "shared-empty-rule-model")
	// 存量空规则：档案里已经有这条规则，但一条目标行都没有。
	rule := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "shared-empty-rule-model"}
	syncPruneTestCreateRule(t, ctx, &rule)
	syncPruneTestBindPlansToChannel(t, ctx, channel.ID, svip.ID, sibling.ID)

	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		t.Fatalf("one sync over an existing empty rule shared by siblings must not duplicate targets: %v", err)
	}

	rules := syncPruneTestProfileRules(t, ctx, svip.RouteProfileID, "shared-empty-rule-model")
	if len(rules) != 1 || rules[0].ID != rule.ID {
		t.Fatalf("want the one pre-existing rule %d to be filled, got %#v", rule.ID, rules)
	}
	if got := syncPruneTestTargetCount(t, ctx, rule.ID); got != 1 {
		t.Fatalf("want exactly 1 target on the shared rule, got %d", got)
	}
	if got := syncPruneTestRuleChannelCount(t, ctx, rule.ID, channel.ID); got != 1 {
		t.Fatalf("want exactly 1 target for the shared member channel, got %d", got)
	}
}
