package batchimage

import (
	"context"
	"math"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// 批量出图的计价：设置页单价 × 请求绑定档位（访问计划计费档）的倍率，提交时冻结，
// 结算只认冻结值。这些用例钉住四件事：
//  1. VIP/SVIP 档的 DefaultMultiplier × ModelMultiplier 真的乘进单价；
//  2. 请求点名的档优先于 Key 主档（handler 传入的 AccessPlan 说了算）；
//  3. 提交后改档位倍率/改设置页价，完成时仍按冻结的正值退款；
//  4. 冻结值是 0（不计费 / 存量行）时，两支结算都不得回读现价补一个金额出来。

const batchPricingTestModel = "batch-image-test-model"

// batchPricingFixture 是一张带计费档的访问计划 + 一把绑定它的 Key + Key 主人。
type batchPricingFixture struct {
	plan    *model.AccessPlan
	key     model.APIKey
	ownerID int
}

// seedBatchImagePricingFixture 建计划、按需写计费档与模型规则，再建一把绑定它的 Key。
//
// 走的是生产同一批写入口（op.AccessPlanCreate → AccessBillingProfileUpdate →
// AccessBillingModelRuleCreate → APIKeyAccessPlanSet），所以正好覆盖
// op.AccessPlanSelectStrict 真正读的那份缓存。
func seedBatchImagePricingFixture(t *testing.T, ctx context.Context, slug string, defaultMultiplier float64, rules ...model.AccessBillingModelRule) batchPricingFixture {
	t.Helper()
	owner, err := op.UserCreate(model.UserCreateRequest{Username: "batch-pricing-user-" + slug, Password: "test-password-123", Role: model.UserRoleUser, Status: model.UserStatusActive, Balance: 100}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ownerID := owner.ID

	plan := model.AccessPlan{Slug: slug, DisplayName: slug, Enabled: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan %s: %v", slug, err)
	}
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list plans: %v", err)
	}
	var stored *model.AccessPlan
	for index := range plans {
		if plans[index].ID == plan.ID {
			stored = &plans[index]
			break
		}
	}
	if stored == nil || stored.BillingProfile == nil {
		t.Fatalf("plan %s has no billing profile", slug)
	}
	profile := *stored.BillingProfile
	profile.DefaultMultiplier = defaultMultiplier
	if err := op.AccessBillingProfileUpdate(&profile, ctx); err != nil {
		t.Fatalf("update billing profile: %v", err)
	}
	for _, rule := range rules {
		rule.BillingProfileID = profile.ID
		if err := op.AccessBillingModelRuleCreate(&rule, ctx); err != nil {
			t.Fatalf("create billing model rule: %v", err)
		}
	}

	key := model.APIKey{UserID: ownerID, Name: "batch pricing " + slug, APIKey: "sk-moxia-batch-pricing-" + slug, Enabled: true}
	if err := op.APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create API key: %v", err)
	}
	if err := op.APIKeyAccessPlanSet(key.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("bind plan to key: %v", err)
	}
	fresh, err := op.AccessPlanSelect(key.ID, "", ctx)
	if err != nil || fresh == nil {
		t.Fatalf("reload plan via key: %v", err)
	}
	return batchPricingFixture{plan: fresh, key: key, ownerID: ownerID}
}

// VIP / SVIP 的缩放：DefaultMultiplier × 命中模型的那条 ModelMultiplier。
func TestBatchImageUnitPriceScalesWithAccessPlanMultiplier(t *testing.T) {
	cases := []struct {
		name              string
		defaultMultiplier float64
		rules             []model.AccessBillingModelRule
		wantMultiplier    float64
	}{
		{"vip default times model rule", 1.5, []model.AccessBillingModelRule{{ModelName: batchPricingTestModel, Multiplier: 2, Enabled: true}}, 3},
		{"svip default only", 2.5, nil, 2.5},
		{"disabled model rule is ignored", 1.2, []model.AccessBillingModelRule{{ModelName: batchPricingTestModel, Multiplier: 9, Enabled: false}}, 1.2},
		{"rule for another model is ignored", 1.2, []model.AccessBillingModelRule{{ModelName: "some-other-model", Multiplier: 9, Enabled: true}}, 1.2},
	}
	for index, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := setupBatchImageServiceTest(t)
			if err := op.InitCache(); err != nil {
				t.Fatalf("init cache: %v", err)
			}
			slug := "batch-pricing-scale-" + string(rune('a'+index))
			fixture := seedBatchImagePricingFixture(t, ctx, slug, c.defaultMultiplier, c.rules...)

			got := batchImageUnitPrice(ctx, fixture.plan, fixture.key.ID, batchPricingTestModel, 0.5)
			want := 0.5 * c.wantMultiplier
			if math.Abs(got-want) > 1e-12 {
				t.Fatalf("unit price = %v, want %v (0.5 × %v)", got, want, c.wantMultiplier)
			}
			// 没配价（0）时乘任何倍率都还是 0。
			if zero := batchImageUnitPrice(ctx, fixture.plan, fixture.key.ID, batchPricingTestModel, 0); zero != 0 {
				t.Fatalf("unit price of an unpriced batch = %v, want 0", zero)
			}
		})
	}
}

// 解析不出档（Key 不存在）时按 1.0：倍率只加价，解析失败不许凭空加价。
func TestBatchImageUnitPriceFallsBackToOneWithoutPlan(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	if got := batchImageUnitPrice(ctx, nil, 999999, batchPricingTestModel, 0.5); got != 0.5 {
		t.Fatalf("unit price = %v, want 0.5 (a missing plan must price at 1.0)", got)
	}
}

// 请求点名的档优先于 Key 主档：handler 把这次请求解析出的那一档传进来，就用它。
func TestBatchImageUnitPricePrefersRequestPlanOverKeyMaster(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	// Key 主档（VIP 口径）：×2。请求点名的那一档（SVIP 口径）：×3。
	vip := seedBatchImagePricingFixture(t, ctx, "batch-pricing-vip", 2)
	svip := seedBatchImagePricingFixture(t, ctx, "batch-pricing-svip", 3)

	if got := batchImageUnitPrice(ctx, nil, vip.key.ID, batchPricingTestModel, 0.5); math.Abs(got-1.0) > 1e-12 {
		t.Fatalf("unit price without a request plan = %v, want 1.0 (key master ×2)", got)
	}
	if got := batchImageUnitPrice(ctx, svip.plan, vip.key.ID, batchPricingTestModel, 0.5); math.Abs(got-1.5) > 1e-12 {
		t.Fatalf("unit price with the request plan = %v, want 1.5 (requested plan ×3, not key master ×2)", got)
	}
}

// 提交：冻结的单价与预扣都按缩放后的钱，用户实扣同一笔。
func TestSubmitFreezesScaledUnitPriceAndHold(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	fixture := seedBatchImagePricingFixture(t, ctx, "batch-pricing-submit", 2)
	resolver := staticTestResolver(t, ctx)
	service := &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: true, UnitPrice: 0.5, MaxItems: 10, MaxConcurrentJobsPerOwner: 4}
		},
		Resolver: resolver,
	}
	job, err := service.Submit(ctx, SubmitInput{
		OwnerUserID:  fixture.ownerID,
		OwnerTokenID: fixture.key.ID,
		Model:        batchPricingTestModel,
		AccessPlan:   fixture.plan,
		// 单位契约：一条子项一张图（多图在受理时就被拒），所以这里用**两条**凑出两单位。
		Items: []SubmitItem{
			{CustomID: "a", Prompt: "pricing fixture prompt", OutputCount: 1},
			{CustomID: "b", Prompt: "pricing fixture prompt two", OutputCount: 1},
		},
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if math.Abs(job.UnitPriceSnapshot-1.0) > 1e-12 {
		t.Fatalf("frozen unit price = %v, want 1.0 (0.5 × 2)", job.UnitPriceSnapshot)
	}
	if math.Abs(job.HoldAmount-2.0) > 1e-12 {
		t.Fatalf("hold = %v, want 2.0 (1.0 × 2 items)", job.HoldAmount)
	}
	if balance := userBalance(t, ctx, fixture.ownerID); math.Abs(balance-98) > 1e-12 {
		t.Fatalf("balance = %v, want 98 (100 - 2.0 hold)", balance)
	}
}

// 退款用冻结的正值：提交后改档位倍率、改设置页价，完成时仍按冻结价结算。
func TestSettleUsesFrozenPriceAfterPlanAndSettingsChange(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	fixture := seedBatchImagePricingFixture(t, ctx, "batch-pricing-frozen", 2)

	// 提交那一刻：设置页 0.5 × 档位 2 = 冻结价 1.0，2 张预扣 2.0。
	job := seedBatchImageJob(t, ctx, 1.0, 2.0, fixture.ownerID)
	seedBatchImageItems(t, ctx, job.BatchID, 1 /* 成功 */, 1 /* 失败 */)

	// 提交之后管理员改价：档位倍率 2 → 9，设置页单价 0.5 → 99。
	profile := *fixture.plan.BillingProfile
	profile.DefaultMultiplier = 9
	if err := op.AccessBillingProfileUpdate(&profile, ctx); err != nil {
		t.Fatalf("update billing profile: %v", err)
	}
	service := &Service{
		Settings: func(context.Context) Settings { return Settings{Enabled: true, UnitPrice: 99} },
	}
	settled, err := service.Settle(ctx, job)
	if err != nil {
		t.Fatalf("settle: %v", err)
	}
	if !settled {
		t.Fatal("settle did not claim the job")
	}
	reloaded := reloadBatchImageJob(t, ctx, job.BatchID)
	if math.Abs(reloaded.ChargedAmount-1.0) > 1e-12 {
		t.Fatalf("charged = %v, want 1.0 (frozen 1.0 × 1 success, not 99 or ×9)", reloaded.ChargedAmount)
	}
	// 100（种子余额）+ 退回的 1.0（预扣 2.0 - 实收 1.0）。
	if balance := userBalance(t, ctx, fixture.ownerID); math.Abs(balance-101) > 1e-12 {
		t.Fatalf("balance = %v, want 101 (hold 2.0 - charged 1.0 refunded)", balance)
	}
}

// 冻结值 0（不计费 / 存量行）：按 0 收、预扣全退，绝不回读现价补一个金额。
func TestSettleWithFrozenZeroNeverReadsCurrentPrice(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	fixture := seedBatchImagePricingFixture(t, ctx, "batch-pricing-zero", 2)

	job := seedBatchImageJob(t, ctx, 0 /* 冻结价 0 */, 2.0 /* 预扣 */, fixture.ownerID)
	seedBatchImageItems(t, ctx, job.BatchID, 1 /* 成功 */, 1 /* 失败 */)

	service := &Service{
		Settings: func(context.Context) Settings { return Settings{Enabled: true, UnitPrice: 99} },
	}
	settled, err := service.Settle(ctx, job)
	if err != nil {
		t.Fatalf("settle: %v", err)
	}
	if !settled {
		t.Fatal("settle did not claim the job")
	}
	reloaded := reloadBatchImageJob(t, ctx, job.BatchID)
	if reloaded.ChargedAmount != 0 {
		t.Fatalf("charged = %v, want 0 (a frozen 0 must never be replaced by the current price)", reloaded.ChargedAmount)
	}
	if balance := userBalance(t, ctx, fixture.ownerID); math.Abs(balance-102) > 1e-12 {
		t.Fatalf("balance = %v, want 102 (the whole 2.0 hold refunded)", balance)
	}
}

// 配额支：提交与结算共用同一份冻结价；冻结 0 时同样按 0 收、全额退回。
func TestUserQuotaBatchKeepsFrozenScaledPriceAndZeroOnSettle(t *testing.T) {
	ctx := setupBatchImageServiceTest(t)
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	fixture := seedBatchImagePricingFixture(t, ctx, "batch-pricing-quota", 2)
	if _, err := op.UserQuotaPolicySave(ctx, model.UserQuotaPolicy{
		UserID: fixture.ownerID, Enabled: true, Timezone: "UTC", FiveHourRequests: 10,
	}); err != nil {
		t.Fatalf("save quota policy: %v", err)
	}
	resolver := staticTestResolver(t, ctx)
	service := &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: true, UnitPrice: 0.5, MaxItems: 10, MaxConcurrentJobsPerOwner: 4}
		},
		Resolver: resolver,
	}
	job, err := service.Submit(ctx, SubmitInput{
		OwnerUserID:  fixture.ownerID,
		OwnerTokenID: fixture.key.ID,
		Model:        batchPricingTestModel,
		AccessPlan:   fixture.plan,
		Items:        []SubmitItem{{CustomID: "a", Prompt: "quota pricing fixture prompt", OutputCount: 1}},
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	// 配额支吃的是同一份缩放后的单价：0.5 × 2 = 1.0。
	if math.Abs(job.UnitPriceSnapshot-1.0) > 1e-12 {
		t.Fatalf("quota frozen unit price = %v, want 1.0 (0.5 × 2)", job.UnitPriceSnapshot)
	}
	if math.Abs(job.HoldAmount-1.0) > 1e-12 {
		t.Fatalf("quota hold = %v, want 1.0", job.HoldAmount)
	}
	if balance := userBalance(t, ctx, fixture.ownerID); math.Abs(balance-99) > 1e-12 {
		t.Fatalf("balance = %v, want 99 (100 - 1.0 hold)", balance)
	}

	// 模拟「不计费 / 加列前」的存量行：冻结价 0，预扣仍是 1.0；条目与任务置终态。
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageJob{}).
		Where("id = ?", job.ID).
		Updates(map[string]any{"unit_price_snapshot": 0, "status": model.BatchImageJobStatusCompleted}).Error; err != nil {
		t.Fatalf("seed legacy snapshot: %v", err)
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.BatchImageItem{}).
		Where("batch_id = ?", job.BatchID).Updates(map[string]any{"status": model.BatchImageItemStatusSuccess, "billable_units": 1}).Error; err != nil {
		t.Fatalf("mark item success: %v", err)
	}

	// 结算时的现价与档位故意改成完全不同的值：若回读现价，charged 会变成 99（封顶到 1.0）。
	service = &Service{
		Settings: func(context.Context) Settings { return Settings{Enabled: true, UnitPrice: 99} },
		Resolver: resolver,
	}
	if _, err := service.Settle(ctx, reloadBatchImageJob(t, ctx, job.BatchID)); err != nil {
		t.Fatalf("settle: %v", err)
	}
	settled := reloadBatchImageJob(t, ctx, job.BatchID)
	if settled.ChargedAmount != 0 {
		t.Fatalf("charged = %v, want 0 (a frozen 0 must never be replaced by the current price)", settled.ChargedAmount)
	}
	if balance := userBalance(t, ctx, fixture.ownerID); math.Abs(balance-100) > 1e-12 {
		t.Fatalf("balance = %v, want 100 (the whole 1.0 hold refunded)", balance)
	}
	state, err := op.UserQuotaStatusGet(ctx, fixture.ownerID)
	if err != nil {
		t.Fatalf("quota status: %v", err)
	}
	for _, window := range state.Windows {
		if window.CostUsed != 0 {
			t.Fatalf("quota cost used = %v, want 0 (nothing charged for a frozen 0)", window.CostUsed)
		}
	}
}
