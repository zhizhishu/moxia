package op

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// 本文件：方案成员写入口的即时同步语义与方案 JSON 里的 member_channel_ids 投影；以及
// model_mapping 在 ChannelCreate / ChannelUpdate / 纯函数里的规范化口径（不碰 relay）。

func accessPlanMemberTestChannels(t *testing.T, ctx context.Context) (model.Channel, model.Channel) {
	t.Helper()
	direct := model.Channel{Name: "member-direct-channel", Enabled: true, Model: "claude-opus-5.5,legacy-model"}
	mapping := model.Channel{
		Name: "member-mapping-channel", Enabled: true, Model: "upstream-opus-alias",
		ModelMapping: map[string]string{"claude-opus-5.5": "upstream-opus-alias"},
	}
	for _, ch := range []*model.Channel{&direct, &mapping} {
		if err := ChannelCreate(ch, ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
	}
	return direct, mapping
}

func accessPlanMemberTestRuleTargets(t *testing.T, ctx context.Context, ruleID int) []model.AccessRouteTarget {
	t.Helper()
	targets := make([]model.AccessRouteTarget, 0, 2)
	if err := db.GetDB().WithContext(ctx).Where("route_rule_id = ?", ruleID).Order("channel_id ASC").Find(&targets).Error; err != nil {
		t.Fatalf("load rule %d targets: %v", ruleID, err)
	}
	return targets
}

func accessPlanMemberTestMappingIs(t *testing.T, ctx context.Context, id int, want map[string]string, what string) {
	t.Helper()
	ch, err := ChannelGet(id, ctx)
	if err != nil {
		t.Fatalf("get channel %d: %v", id, err)
	}
	if !reflect.DeepEqual(ch.ModelMapping, want) {
		t.Fatalf("%s: mapping = %#v, want %#v", what, ch.ModelMapping, want)
	}
}

// 存量方案：成员表为空、档案里已有 1 条旧 target 和 1 条空的 claude-opus-5.5 规则。加上直连
// 渠道和映射渠道后，空规则立刻出现两个 target（同步在写入口内跑），规则自己的 mode / fallback /
// 计费 / 提示词都不许被改；成员渠道停用→目标清掉，重新启用→同步恢复。
func TestAccessPlanUpdateMemberChannelsSyncsTargetsImmediately(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	direct, mapping := accessPlanMemberTestChannels(t, ctx)
	rule := model.AccessRouteRule{
		RouteProfileID: svip.RouteProfileID, RequestModel: "claude-opus-5.5",
		Mode: model.GroupModeFillFirst, FallbackMode: model.AccessRouteFallbackNone,
		BillingModelSource: model.AccessBillingModelSourceOverride, BillingModelOverride: "billed-opus",
		SystemPromptOverride: "SYSTEM PROMPT KEEP", PromptOverrideEnabled: true,
		PromptOverrideMode: model.PromptOverrideModeAfter, PromptAudience: model.PromptAudienceAdminOnly,
	}
	legacyRule := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "legacy-model"}
	for _, r := range []*model.AccessRouteRule{&rule, &legacyRule} {
		if err := AccessRouteRuleCreate(r, ctx); err != nil {
			t.Fatalf("create route rule: %v", err)
		}
	}
	// 旧 target：直接落库、不写成员表 —— 升级前自动补出来的行就是这个形状。
	if err := db.GetDB().WithContext(ctx).Create(&model.AccessRouteTarget{RouteRuleID: legacyRule.ID, ChannelID: direct.ID, UpstreamModel: "legacy-model", Priority: 1, Weight: 1, Enabled: true}).Error; err != nil {
		t.Fatalf("create legacy target: %v", err)
	}
	updated, err := AccessPlanUpdateMemberChannels(svip.ID, []int{mapping.ID, direct.ID, direct.ID}, ctx)
	if err != nil {
		t.Fatalf("update member channels: %v", err)
	}
	if !reflect.DeepEqual(updated.MemberChannelIDs, []int{direct.ID, mapping.ID}) {
		t.Fatalf("member_channel_ids = %v, want sorted [%d %d]", updated.MemberChannelIDs, direct.ID, mapping.ID)
	}
	// 列表投影：升序、非 nil；没勾成员的档是空数组而不是 null。
	plans, err := AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list plans: %v", err)
	}
	for _, plan := range plans {
		if plan.MemberChannelIDs == nil || (plan.Slug == "svip" && !reflect.DeepEqual(plan.MemberChannelIDs, []int{direct.ID, mapping.ID})) {
			t.Fatalf("plan %s member_channel_ids = %v, want [%d %d] (never nil)", plan.Slug, plan.MemberChannelIDs, direct.ID, mapping.ID)
		}
	}
	targets := accessPlanMemberTestRuleTargets(t, ctx, rule.ID)
	if len(targets) != 2 || targets[0].ChannelID != direct.ID || targets[0].UpstreamModel != "claude-opus-5.5" ||
		targets[1].ChannelID != mapping.ID || targets[1].UpstreamModel != "upstream-opus-alias" {
		t.Fatalf("synced targets = %#v", targets)
	}
	if legacy := accessPlanMemberTestRuleTargets(t, ctx, legacyRule.ID); len(legacy) != 1 || legacy[0].ChannelID != direct.ID {
		t.Fatalf("the pre-existing target must survive, got %#v", legacy)
	}
	var kept model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).First(&kept, rule.ID).Error; err != nil {
		t.Fatalf("reload rule: %v", err)
	}
	if kept.Mode != rule.Mode || kept.FallbackMode != rule.FallbackMode || kept.BillingModelSource != rule.BillingModelSource ||
		kept.BillingModelOverride != rule.BillingModelOverride || kept.SystemPromptOverride != rule.SystemPromptOverride ||
		!kept.PromptOverrideEnabled || kept.PromptOverrideMode != rule.PromptOverrideMode || kept.PromptAudience != rule.PromptAudience {
		t.Fatalf("member sync rewrote the rule config: %#v", kept)
	}
	// 停用/启用映射渠道 + 同步：目标先清掉，再回来。
	for _, phase := range []struct {
		enabled bool
		want    int
	}{
		{false, 1},
		{true, 2},
	} {
		if err := ChannelEnabled(mapping.ID, phase.enabled, ctx); err != nil {
			t.Fatalf("set mapped channel enabled=%v: %v", phase.enabled, err)
		}
		if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
			t.Fatalf("sync after enabled=%v: %v", phase.enabled, err)
		}
		if got := len(accessPlanMemberTestRuleTargets(t, ctx, rule.ID)); got != phase.want {
			t.Fatalf("expected %d targets with mapped channel enabled=%v, got %d", phase.want, phase.enabled, got)
		}
	}
}

// 同一路由档案可能被多个方案共用：一个档取消成员时，档案级 target 行只有「同档案下没有别的
// 方案还勾着它」时才删（共享档案里的旧 target 不误删）；两个档都清空（[]）后删掉 target 行。
//
// 目标行清空之后，同步的收尾遍只清理「纯空壳」规则（见 access_plan_sync_prune.go），所以这条
// 用例两个方向都要守：
//   - 全默认值的规则（同步自动长出来的壳）随最后一个目标行一起删掉；
//   - 带定制字段的规则（这里用提示词层）哪怕同样是 0 目标也必须留着 —— 删它就是替管理员改配置。
func TestAccessPlanUpdateMemberChannelsKeepsTargetsSharedBySameProfile(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	direct, mapping := accessPlanMemberTestChannels(t, ctx)
	sibling := model.AccessPlan{Slug: "member-sibling", DisplayName: "Member Sibling", Enabled: true, RouteProfileID: svip.RouteProfileID, BillingProfileID: svip.BillingProfileID}
	if err := AccessPlanCreate(&sibling, ctx); err != nil {
		t.Fatalf("create sibling plan on the same route profile: %v", err)
	}
	// 空壳规则：全默认值 —— 0 目标时就是同步该清掉的那种壳。
	bareRule := model.AccessRouteRule{RouteProfileID: svip.RouteProfileID, RequestModel: "claude-opus-5.5"}
	// 定制规则：同档案、同样会被清成 0 目标，但带提示词层 —— 必须原样留着。
	customRule := model.AccessRouteRule{
		RouteProfileID: svip.RouteProfileID, RequestModel: "legacy-model",
		SystemPromptOverride: "SYSTEM PROMPT KEEP", PromptOverrideEnabled: true,
	}
	for _, rule := range []*model.AccessRouteRule{&bareRule, &customRule} {
		if err := AccessRouteRuleCreate(rule, ctx); err != nil {
			t.Fatalf("create route rule %q: %v", rule.RequestModel, err)
		}
	}
	for _, planID := range []int{svip.ID, sibling.ID} {
		if _, err := AccessPlanUpdateMemberChannels(planID, []int{direct.ID, mapping.ID}, ctx); err != nil {
			t.Fatalf("set plan %d members: %v", planID, err)
		}
	}
	// 两个渠道都服务 claude-opus-5.5（mapping 走 model_mapping），legacy-model 只有直连渠道服务。
	if got := len(accessPlanMemberTestRuleTargets(t, ctx, bareRule.ID)); got != 2 {
		t.Fatalf("want 2 targets on the bare rule before anything is cancelled, got %d", got)
	}
	if _, err := AccessPlanUpdateMemberChannels(svip.ID, []int{direct.ID}, ctx); err != nil {
		t.Fatalf("cancel mapping membership on svip: %v", err)
	}
	if got := len(accessPlanMemberTestRuleTargets(t, ctx, bareRule.ID)); got != 2 {
		t.Fatalf("a target still shared with a sibling plan must survive, got %d", got)
	}
	for _, planID := range []int{svip.ID, sibling.ID} {
		if _, err := AccessPlanUpdateMemberChannels(planID, nil, ctx); err != nil {
			t.Fatalf("clear plan %d members: %v", planID, err)
		}
	}
	for _, rule := range []*model.AccessRouteRule{&bareRule, &customRule} {
		if targets := accessPlanMemberTestRuleTargets(t, ctx, rule.ID); len(targets) != 0 {
			t.Fatalf("rule %q: clearing every sibling membership must drop the targets, got %#v", rule.RequestModel, targets)
		}
	}
	// 两个档的成员都清空之后：空壳规则被收尾遍删掉，定制规则留着（0 目标也不许删）。
	if err := db.GetDB().WithContext(ctx).First(&model.AccessRouteRule{}, bareRule.ID).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("the bare empty rule must be pruned once every sibling membership is gone, got err=%v", err)
	}
	var kept model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).First(&kept, customRule.ID).Error; err != nil {
		t.Fatalf("the customized rule must survive target removal: %v", err)
	}
	if kept.SystemPromptOverride != "SYSTEM PROMPT KEEP" || !kept.PromptOverrideEnabled {
		t.Fatalf("the prune pass rewrote the customized rule: %#v", kept)
	}
}

// 入参不合法一律哨兵错误（handler 回 400），方案不存在仍是 gorm.ErrRecordNotFound；旧入口
// AccessPlanMemberChannelsSet 的签名/语义不变：只写成员表，不碰 route targets。
func TestAccessPlanMemberWritesRejectInvalidInputAndKeepSetCompat(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	svip := planBySlug(t, ctx, "svip")
	direct, mapping := accessPlanMemberTestChannels(t, ctx)
	for _, tc := range []struct {
		planID     int
		channelIDs []int
	}{
		{0, []int{direct.ID}},
		{svip.ID, []int{direct.ID, 0, -7}},
		{svip.ID, []int{direct.ID, 987654}},
	} {
		if _, err := AccessPlanUpdateMemberChannels(tc.planID, tc.channelIDs, ctx); !errors.Is(err, ErrInvalidAccessPlanMemberChannels) {
			t.Fatalf("case %+v: expected the member-channel sentinel, got %v", tc, err)
		}
	}
	if _, err := AccessPlanUpdateMemberChannels(987654, []int{direct.ID}, ctx); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing plan: expected gorm.ErrRecordNotFound, got %v", err)
	}
	if err := AccessPlanMemberChannelsSet(svip.ID, []int{mapping.ID, direct.ID, mapping.ID}, ctx); err != nil {
		t.Fatalf("legacy set members: %v", err)
	}
	rows := make([]model.AccessPlanChannel, 0, 2)
	if err := db.GetDB().WithContext(ctx).Where("plan_id = ?", svip.ID).Order("channel_id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("load member rows: %v", err)
	}
	if len(rows) != 2 || rows[0].ChannelID != direct.ID || rows[1].ChannelID != mapping.ID {
		t.Fatalf("legacy set rows = %#v, want [%d %d]", rows, direct.ID, mapping.ID)
	}
	var targets int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteTarget{}).Where("channel_id IN ?", []int{direct.ID, mapping.ID}).Count(&targets).Error; err != nil || targets != 0 {
		t.Fatalf("AccessPlanMemberChannelsSet must not create route targets: %d, %v", targets, err)
	}
	if err := AccessPlanMemberChannelsSet(987654, []int{direct.ID}, ctx); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("legacy set on a missing plan: expected gorm.ErrRecordNotFound, got %v", err)
	}
}

// model_mapping 的口径：两侧 trim、任一侧空就丢；nil 进 nil 出，非 nil 但空了（含全被丢光）
// 回非 nil 空 map —— 显式清空仍是「零条映射」，不擅自变成 null；其余原样保留。
func TestNormalizeModelMappingTrimAndDropSemantics(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]string
		want map[string]string
	}{
		{"nil in nil out", nil, nil},
		{"empty map stays empty map", map[string]string{}, map[string]string{}},
		{"all entries dropped", map[string]string{"": "up", "ghost": "   "}, map[string]string{}},
		{"trim both sides", map[string]string{" alias ": " up-stream "}, map[string]string{"alias": "up-stream"}},
	}
	for _, tc := range cases {
		if got := model.NormalizeModelMapping(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: NormalizeModelMapping = %#v, want %#v", tc.name, got, tc.want)
		}
	}
}

// 写入口同一套口径：ChannelCreate 收敛脏 mapping；ChannelUpdate 给新 map 就只留新键，nil =
// 本次没提到（保持原值），显式 {} = 清空成空的非 nil map。
func TestChannelWritesNormalizeModelMapping(t *testing.T) {
	ctx := setupAccessPlanTest(t)
	ch := model.Channel{Name: "mapping-normalize-channel", Enabled: true, Model: "up-model", ModelMapping: map[string]string{" alias ": " up-model ", "": "x", "ghost": "   "}}
	if err := ChannelCreate(&ch, ctx); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	trimmed := map[string]string{"alias": "up-model"}
	accessPlanMemberTestMappingIs(t, ctx, ch.ID, trimmed, "ChannelCreate")
	renamed := "mapping-normalize-channel-renamed"
	if _, err := ChannelUpdate(&model.ChannelUpdateRequest{ID: ch.ID, Name: &renamed}, ctx); err != nil {
		t.Fatalf("update without model_mapping: %v", err)
	}
	accessPlanMemberTestMappingIs(t, ctx, ch.ID, trimmed, "update that does not mention model_mapping")
	for _, tc := range []struct {
		name  string
		patch map[string]string
		want  map[string]string
	}{
		{"dirty patch", map[string]string{" pool ": " up-model ", "": "ignored", "ghost": "   "}, map[string]string{"pool": "up-model"}},
		{"explicit empty", map[string]string{}, map[string]string{}},
	} {
		if _, err := ChannelUpdate(&model.ChannelUpdateRequest{ID: ch.ID, ModelMapping: &tc.patch}, ctx); err != nil {
			t.Fatalf("%s: update model_mapping: %v", tc.name, err)
		}
		accessPlanMemberTestMappingIs(t, ctx, ch.ID, tc.want, tc.name)
	}
}
