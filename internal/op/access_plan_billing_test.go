package op

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 倍率统一口径：有限、> 0、至多 4 位小数。0 / 负数 / 非有限 / 超过 4 位小数一律拒绝，
// 不再像以前那样被静默改成 1（那会把「填错了」变成「按 1 倍计费」）。
//
// math.MaxFloat64 是溢出边界：value*10000 溢出成 +Inf，round(Inf)-Inf = NaN，
// 用 `NaN > eps` 当拒绝条件会让它直接绕过校验，所以必须照样拒绝。
func TestValidateBillingMultiplierTable(t *testing.T) {
	reject := []float64{0, -0.5, -1, math.NaN(), math.Inf(1), math.Inf(-1), 0.12345, 1.23456, math.MaxFloat64, -math.MaxFloat64}
	for _, value := range reject {
		if err := ValidateBillingMultiplier(value); !errors.Is(err, ErrInvalidAccessPlanMultiplier) {
			t.Fatalf("multiplier %v must be rejected with ErrInvalidAccessPlanMultiplier, got %v", value, err)
		}
	}
	accept := []float64{0.5, 1, 1.25, 0.1234, 0.0001, 2, 100, 1e6}
	for _, value := range accept {
		if err := ValidateBillingMultiplier(value); err != nil {
			t.Fatalf("multiplier %v must be accepted, got %v", value, err)
		}
	}
}

// billingTestProfileSnapshot 取某个 profile 的库内状态（含规则），用于证明拒绝时没写脏。
func billingTestProfileSnapshot(t *testing.T, ctx context.Context, id int) (model.AccessBillingProfile, []model.AccessBillingModelRule) {
	t.Helper()
	profiles, err := AccessBillingProfileList(ctx)
	if err != nil {
		t.Fatalf("list billing profiles: %v", err)
	}
	for _, profile := range profiles {
		if profile.ID == id {
			return profile, profile.ModelRules
		}
	}
	t.Fatalf("billing profile %d not found", id)
	return model.AccessBillingProfile{}, nil
}

// billingTestProfileByName 按名字取 profile：同名 display_name 的方案共用同一个 profile。
func billingTestProfileByName(t *testing.T, ctx context.Context, name string) model.AccessBillingProfile {
	t.Helper()
	profiles, err := AccessBillingProfileList(ctx)
	if err != nil {
		t.Fatalf("list billing profiles: %v", err)
	}
	for _, profile := range profiles {
		if profile.Name == name {
			return profile
		}
	}
	t.Fatalf("billing profile %q not found", name)
	return model.AccessBillingProfile{}
}

func billingTestProfileIDOfPlan(t *testing.T, ctx context.Context, planID int) int {
	t.Helper()
	plan, err := accessPlanGetCached(planID, ctx)
	if err != nil {
		t.Fatalf("load plan %d: %v", planID, err)
	}
	if plan.BillingProfileID <= 0 {
		t.Fatalf("plan %d has no billing profile", planID)
	}
	return plan.BillingProfileID
}

func billingTestPlanBySlug(ctx context.Context, slug string) (model.AccessPlan, error) {
	plans, err := AccessPlanList(ctx)
	if err != nil {
		return model.AccessPlan{}, err
	}
	for _, plan := range plans {
		if plan.Slug == slug {
			return plan, nil
		}
	}
	return model.AccessPlan{}, fmt.Errorf("access plan %q not found", slug)
}

// profile / 单条规则的写入口：非法倍率拒绝且不落库，合法值真的写进去。
func TestAccessBillingProfileAndRuleWritesRejectInvalidMultiplier(t *testing.T) {
	ctx := setupAccessPlanTest(t)

	for _, value := range []float64{0, -0.5, 0.12345, math.NaN(), math.Inf(1)} {
		profile := model.AccessBillingProfile{Name: "billing-reject", DefaultMultiplier: value}
		if err := AccessBillingProfileCreate(&profile, ctx); !errors.Is(err, ErrInvalidAccessPlanMultiplier) {
			t.Fatalf("profile create with %v must fail with ErrInvalidAccessPlanMultiplier, got %v", value, err)
		}
		if profile.ID != 0 {
			t.Fatalf("profile create with %v persisted id %d", value, profile.ID)
		}
	}

	profile := model.AccessBillingProfile{Name: "billing-accept", DefaultMultiplier: 1.25}
	if err := AccessBillingProfileCreate(&profile, ctx); err != nil {
		t.Fatalf("profile create 1.25: %v", err)
	}
	if stored, _ := billingTestProfileSnapshot(t, ctx, profile.ID); stored.DefaultMultiplier != 1.25 {
		t.Fatalf("stored default multiplier = %v, want 1.25", stored.DefaultMultiplier)
	}

	for _, value := range []float64{0, 0.12345, math.NaN()} {
		bad := model.AccessBillingProfile{ID: profile.ID, Name: "billing-accept", DefaultMultiplier: value}
		if err := AccessBillingProfileUpdate(&bad, ctx); !errors.Is(err, ErrInvalidAccessPlanMultiplier) {
			t.Fatalf("profile update with %v must fail with ErrInvalidAccessPlanMultiplier, got %v", value, err)
		}
		if stored, _ := billingTestProfileSnapshot(t, ctx, profile.ID); stored.DefaultMultiplier != 1.25 {
			t.Fatalf("profile update with %v changed the stored multiplier to %v", value, stored.DefaultMultiplier)
		}
	}

	rule := model.AccessBillingModelRule{BillingProfileID: profile.ID, ModelName: "billing-model", Multiplier: 1.5, Enabled: true}
	if err := AccessBillingModelRuleCreate(&rule, ctx); err != nil {
		t.Fatalf("rule create 1.5: %v", err)
	}
	for _, value := range []float64{0, -0.5, 0.12345, math.NaN(), math.Inf(-1)} {
		bad := model.AccessBillingModelRule{BillingProfileID: profile.ID, ModelName: "billing-model-bad", Multiplier: value, Enabled: true}
		if err := AccessBillingModelRuleCreate(&bad, ctx); !errors.Is(err, ErrInvalidAccessPlanMultiplier) {
			t.Fatalf("rule create with %v must fail with ErrInvalidAccessPlanMultiplier, got %v", value, err)
		}
	}

	badRule := model.AccessBillingModelRule{ID: rule.ID, BillingProfileID: profile.ID, ModelName: "billing-model", Multiplier: 0.12345, Enabled: true}
	if err := AccessBillingModelRuleUpdate(&badRule, ctx); !errors.Is(err, ErrInvalidAccessPlanMultiplier) {
		t.Fatalf("rule update with 0.12345 must fail with ErrInvalidAccessPlanMultiplier, got %v", err)
	}
	_, rules := billingTestProfileSnapshot(t, ctx, profile.ID)
	if len(rules) != 1 || rules[0].ModelName != "billing-model" || rules[0].Multiplier != 1.5 {
		t.Fatalf("rules after rejected writes = %+v, want only the 1.5 rule", rules)
	}

	goodRule := model.AccessBillingModelRule{ID: rule.ID, BillingProfileID: profile.ID, ModelName: "billing-model", Multiplier: 0.1234, Enabled: true}
	if err := AccessBillingModelRuleUpdate(&goodRule, ctx); err != nil {
		t.Fatalf("rule update 0.1234: %v", err)
	}
	if _, updated := billingTestProfileSnapshot(t, ctx, profile.ID); len(updated) != 1 || updated[0].Multiplier != 0.1234 {
		t.Fatalf("stored rules after 0.1234 update = %+v", updated)
	}
}

// 整表保存入口：默认倍率和每一条规则倍率都要先过校验；任何一条非法都整体拒绝，
// 不允许出现「旧规则已删、新规则没写」的部分写入。
func TestAccessPlanUpdateBillingRulesRejectsBeforeAnyWrite(t *testing.T) {
	ctx := setupAccessPlanTest(t)

	vip, err := billingTestPlanBySlug(ctx, "vip")
	if err != nil {
		t.Fatalf("load vip: %v", err)
	}
	if _, err := AccessPlanUpdateBillingRules(vip.ID, 1.5, []model.AccessBillingModelRule{
		{ModelName: "bulk-keep", Multiplier: 1.25, Enabled: true},
	}, ctx); err != nil {
		t.Fatalf("seed billing rules: %v", err)
	}
	profileID := billingTestProfileIDOfPlan(t, ctx, vip.ID)
	baseline, baselineRules := billingTestProfileSnapshot(t, ctx, profileID)
	if baseline.DefaultMultiplier != 1.5 || len(baselineRules) != 1 || baselineRules[0].Multiplier != 1.25 {
		t.Fatalf("baseline = %+v rules %+v", baseline, baselineRules)
	}

	cases := []struct {
		name              string
		defaultMultiplier float64
		rules             []model.AccessBillingModelRule
	}{
		{"zero default", 0, []model.AccessBillingModelRule{{ModelName: "bulk-new", Multiplier: 2, Enabled: true}}},
		{"negative default", -0.5, nil},
		{"default with too many decimals", 0.12345, nil},
		{"nan default", math.NaN(), nil},
		{"inf default", math.Inf(1), nil},
		{"zero rule", 2, []model.AccessBillingModelRule{{ModelName: "bulk-keep", Multiplier: 0, Enabled: true}}},
		{"rule with too many decimals", 2, []model.AccessBillingModelRule{{ModelName: "bulk-keep", Multiplier: 0.12345, Enabled: true}}},
		{"negative rule", 2, []model.AccessBillingModelRule{{ModelName: "bulk-keep", Multiplier: -1, Enabled: false}}},
		{"overflow rule", 2, []model.AccessBillingModelRule{{ModelName: "bulk-keep", Multiplier: math.MaxFloat64, Enabled: true}}},
		{"one good one bad rule", 2, []model.AccessBillingModelRule{
			{ModelName: "bulk-extra", Multiplier: 1.5, Enabled: true},
			{ModelName: "bulk-keep", Multiplier: math.NaN(), Enabled: true},
		}},
	}
	for _, c := range cases {
		if _, err := AccessPlanUpdateBillingRules(vip.ID, c.defaultMultiplier, c.rules, ctx); !errors.Is(err, ErrInvalidAccessPlanMultiplier) {
			t.Fatalf("%s: want ErrInvalidAccessPlanMultiplier, got %v", c.name, err)
		}
		after, afterRules := billingTestProfileSnapshot(t, ctx, profileID)
		if after.DefaultMultiplier != 1.5 || len(afterRules) != 1 || afterRules[0].ModelName != "bulk-keep" || afterRules[0].Multiplier != 1.25 {
			t.Fatalf("%s: rejected write changed stored billing: %+v rules %+v", c.name, after, afterRules)
		}
	}

	accepted, err := AccessPlanUpdateBillingRules(vip.ID, 2, []model.AccessBillingModelRule{
		{ModelName: "bulk-one", Multiplier: 0.1234, Enabled: true},
		{ModelName: "bulk-two", Multiplier: 0.5, Enabled: false},
	}, ctx)
	if err != nil {
		t.Fatalf("accepted write: %v", err)
	}
	if accepted.DefaultMultiplier != 2 {
		t.Fatalf("accepted plan default multiplier = %v, want 2", accepted.DefaultMultiplier)
	}
	final, finalRules := billingTestProfileSnapshot(t, ctx, profileID)
	if final.DefaultMultiplier != 2 || len(finalRules) != 2 {
		t.Fatalf("accepted write stored %+v rules %+v", final, finalRules)
	}
	byModel := map[string]model.AccessBillingModelRule{}
	for _, rule := range finalRules {
		byModel[rule.ModelName] = rule
	}
	if got := byModel["bulk-one"]; got.Multiplier != 0.1234 || !got.Enabled {
		t.Fatalf("bulk-one = %+v", got)
	}
	if got := byModel["bulk-two"]; got.Multiplier != 0.5 || got.Enabled {
		t.Fatalf("bulk-two = %+v", got)
	}
}

// 方案建档入口：JSON 没发倍率（零值）保持旧行为落 1，显式值真的落库（以前被静默忽略），
// 显式非法值整体拒绝且不留下半个方案。
func TestAccessPlanCreatePersistsExplicitMultiplierAndKeepsZeroCompat(t *testing.T) {
	ctx := setupAccessPlanTest(t)

	legacy := model.AccessPlan{Slug: "billing-legacy", DisplayName: "billing legacy", Enabled: true}
	if err := AccessPlanCreate(&legacy, ctx); err != nil {
		t.Fatalf("create plan without multiplier: %v", err)
	}
	if stored, _ := billingTestProfileSnapshot(t, ctx, billingTestProfileIDOfPlan(t, ctx, legacy.ID)); stored.DefaultMultiplier != 1 {
		t.Fatalf("plan created without multiplier stored default = %v, want 1", stored.DefaultMultiplier)
	}
	if legacy.DefaultMultiplier != 1 {
		t.Fatalf("plan created without multiplier echoes %v, want 1 (read back from profile)", legacy.DefaultMultiplier)
	}

	explicit := model.AccessPlan{Slug: "billing-explicit", DisplayName: "billing explicit", Enabled: true, DefaultMultiplier: 2}
	if err := AccessPlanCreate(&explicit, ctx); err != nil {
		t.Fatalf("create plan with multiplier 2: %v", err)
	}
	if stored, _ := billingTestProfileSnapshot(t, ctx, billingTestProfileIDOfPlan(t, ctx, explicit.ID)); stored.DefaultMultiplier != 2 {
		t.Fatalf("plan created with multiplier 2 stored %v", stored.DefaultMultiplier)
	}
	if explicit.DefaultMultiplier != 2 {
		t.Fatalf("created plan echoes %v, want 2", explicit.DefaultMultiplier)
	}

	for _, value := range []float64{-0.5, 0.12345, math.NaN(), math.Inf(1), math.MaxFloat64} {
		bad := model.AccessPlan{Slug: "billing-bad", DisplayName: "billing bad", Enabled: true, DefaultMultiplier: value}
		if err := AccessPlanCreate(&bad, ctx); !errors.Is(err, ErrInvalidAccessPlanMultiplier) {
			t.Fatalf("create plan with %v must fail with ErrInvalidAccessPlanMultiplier, got %v", value, err)
		}
		if _, err := billingTestPlanBySlug(ctx, "billing-bad"); err == nil {
			t.Fatalf("rejected plan create with %v left a row behind", value)
		}
	}

	// 同名方案共用同一个 billing profile：没发倍率的建档不许把对方的值改回 1。
	shared := model.AccessPlan{Slug: "billing-share-a", DisplayName: "billing share", Enabled: true, DefaultMultiplier: 2}
	if err := AccessPlanCreate(&shared, ctx); err != nil {
		t.Fatalf("create shared owner: %v", err)
	}
	inherited := model.AccessPlan{Slug: "billing-share-b", DisplayName: "billing share", Enabled: true}
	if err := AccessPlanCreate(&inherited, ctx); err != nil {
		t.Fatalf("create shared follower: %v", err)
	}
	if got := billingTestProfileByName(t, ctx, "billing share billing profile"); got.DefaultMultiplier != 2 {
		t.Fatalf("omitted multiplier overwrote the shared billing profile: %v", got.DefaultMultiplier)
	}
	if inherited.DefaultMultiplier != 2 {
		t.Fatalf("shared follower echoes %v, want 2 (read back from profile)", inherited.DefaultMultiplier)
	}
}

// 方案保存入口：显式非零非法倍率拒绝，且不改库；不带倍率（0）的方案保存照旧只管方案本身。
func TestAccessPlanUpdateRejectsInvalidNonZeroMultiplierWithoutBillingWrite(t *testing.T) {
	ctx := setupAccessPlanTest(t)

	vip, err := billingTestPlanBySlug(ctx, "vip")
	if err != nil {
		t.Fatalf("load vip: %v", err)
	}
	profileID := billingTestProfileIDOfPlan(t, ctx, vip.ID)
	before, _ := billingTestProfileSnapshot(t, ctx, profileID)
	original := vip.DisplayName

	bad := model.AccessPlan{ID: vip.ID, Slug: "vip", DisplayName: "VIP renamed", Enabled: true, IsDefault: vip.IsDefault, DefaultMultiplier: 0.12345}
	if err := AccessPlanUpdate(&bad, ctx); !errors.Is(err, ErrInvalidAccessPlanMultiplier) {
		t.Fatalf("plan update with 0.12345 must fail with ErrInvalidAccessPlanMultiplier, got %v", err)
	}
	if after, _ := billingTestProfileSnapshot(t, ctx, profileID); after.DefaultMultiplier != before.DefaultMultiplier {
		t.Fatalf("rejected plan update changed billing: %v -> %v", before.DefaultMultiplier, after.DefaultMultiplier)
	}
	if got, err := accessPlanGetCached(vip.ID, ctx); err != nil || got.DisplayName != original {
		t.Fatalf("rejected plan update wrote the plan row: display=%q err=%v", got.DisplayName, err)
	}

	okPlan := model.AccessPlan{ID: vip.ID, Slug: "vip", DisplayName: "VIP renamed", Enabled: true, IsDefault: vip.IsDefault}
	if err := AccessPlanUpdate(&okPlan, ctx); err != nil {
		t.Fatalf("plan update without multiplier: %v", err)
	}
	if got, err := accessPlanGetCached(vip.ID, ctx); err != nil || got.DisplayName != "VIP renamed" {
		t.Fatalf("plan update without multiplier did not apply: display=%q err=%v", got.DisplayName, err)
	}
	if after, _ := billingTestProfileSnapshot(t, ctx, profileID); after.DefaultMultiplier != before.DefaultMultiplier {
		t.Fatalf("non-billing plan update changed billing: %v -> %v", before.DefaultMultiplier, after.DefaultMultiplier)
	}
}
