package op

import (
	"context"
	"testing"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

// 管理员显式绑定的 Key 是**档位硬边界**（生产现场：管理员 role=admin 的 user_access_plans
// 为空、名下 Key 在 api_key_access_plans 里显式绑了 VIP/SVIP）。
//
// 为什么单列一组用例：`AccessPlanExplicitlyHeldByKey` 的「主人没有可读授权集」分支以前一律
// 返回 false，于是管理员这些 Key 全部 PlanMembersOnly=false —— 档内模型没有可用渠道、或
// 转发失败时直接跨档漏到全站池。管理员根本不走用户档位授权，所以这一态必须按 Key 自己的
// 绑定行算显式持有；普通用户的同一态仍然是「未指派」，不许拿「查不到」当授权。

func routeScopeFixture(t *testing.T) (context.Context, model.AccessPlan, model.AccessPlan) {
	t.Helper()
	ctx := setupAccessPlanTest(t)
	if err := UserInit(); err != nil {
		t.Fatalf("initialize users: %v", err)
	}
	plans, err := AccessPlanList(ctx)
	if err != nil {
		t.Fatalf("list access plans: %v", err)
	}
	bySlug := make(map[string]model.AccessPlan, len(plans))
	for _, plan := range plans {
		bySlug[plan.Slug] = plan
	}
	vip, svip := bySlug["vip"], bySlug["svip"]
	if vip.ID == 0 || svip.ID == 0 || !vip.Enabled || !svip.Enabled {
		t.Fatalf("fixture requires the enabled seed plans VIP and SVIP")
	}
	return ctx, vip, svip
}

func routeScopeUser(t *testing.T, ctx context.Context, name string, role model.UserRole) model.User {
	t.Helper()
	user, err := UserCreate(model.UserCreateRequest{
		Username: name, Password: "test-password-123", Role: role, Status: model.UserStatusActive,
	}, ctx)
	if err != nil {
		t.Fatalf("create user %s: %v", name, err)
	}
	var bindings int64
	if err := db.GetDB().WithContext(ctx).Model(&model.UserAccessPlan{}).
		Where("user_id = ?", user.ID).Count(&bindings).Error; err != nil {
		t.Fatalf("count plan bindings of %s: %v", name, err)
	}
	if bindings != 0 {
		t.Fatalf("fixture: %s must own no user_access_plans, has %d", name, bindings)
	}
	return user
}

func routeScopeKey(t *testing.T, ctx context.Context, userID int, secret string, planIDs []int, masterID int) model.APIKey {
	t.Helper()
	key := model.APIKey{UserID: userID, Name: "route-scope-" + secret, APIKey: secret, Enabled: true}
	if err := APIKeyCreate(&key, ctx); err != nil {
		t.Fatalf("create api key %s: %v", secret, err)
	}
	if len(planIDs) > 0 {
		if err := APIKeyAccessPlanSet(key.ID, planIDs, masterID, ctx); err != nil {
			t.Fatalf("bind plans of %s: %v", secret, err)
		}
	}
	return key
}

func assertAccessPlanHeld(t *testing.T, apiKeyID, planID int, ctx context.Context, want bool, what string) {
	t.Helper()
	held, err := AccessPlanExplicitlyHeldByKey(apiKeyID, planID, ctx)
	if err != nil {
		t.Fatalf("%s: unexpected error: %v", what, err)
	}
	if held != want {
		t.Fatalf("%s: held = %v, want %v", what, held, want)
	}
}

// 管理员 + 空 user_access_plans + 显式绑定启用中的档 → 显式持有。
func TestAccessPlanExplicitlyHeldByKeyAdminOwner(t *testing.T) {
	ctx, vip, _ := routeScopeFixture(t)
	admin := routeScopeUser(t, ctx, "route-scope-admin", model.UserRoleAdmin)
	key := routeScopeKey(t, ctx, admin.ID, "sk-moxia-route-scope-admin-vip", []int{vip.ID}, vip.ID)
	assertAccessPlanHeld(t, key.ID, vip.ID, ctx, true, "admin key explicitly bound to an enabled plan")
}

// 普通用户同一形态（空 user_access_plans）仍然是「未指派」：不拿「查不到」当授权。
func TestAccessPlanExplicitlyHeldByKeyPlainOwnerStaysUnassigned(t *testing.T) {
	ctx, vip, _ := routeScopeFixture(t)
	user := routeScopeUser(t, ctx, "route-scope-plain", model.UserRoleUser)
	key := routeScopeKey(t, ctx, user.ID, "sk-moxia-route-scope-plain-vip", []int{vip.ID}, vip.ID)
	assertAccessPlanHeld(t, key.ID, vip.ID, ctx, false, "plain user key with no granted plan")
}

// 管理员 + 绑定行指向已停用的档 → 不算持有（停用就是停用，绑定行留着不放行）。
func TestAccessPlanExplicitlyHeldByKeyDisabledPlan(t *testing.T) {
	ctx, _, svip := routeScopeFixture(t)
	admin := routeScopeUser(t, ctx, "route-scope-admin-disabled", model.UserRoleAdmin)
	key := routeScopeKey(t, ctx, admin.ID, "sk-moxia-route-scope-admin-svip", []int{svip.ID}, svip.ID)
	assertAccessPlanHeld(t, key.ID, svip.ID, ctx, true, "before disabling the plan")

	disabled := svip
	disabled.Enabled = false
	if err := AccessPlanUpdate(&disabled, ctx); err != nil {
		t.Fatalf("disable plan %s: %v", svip.Slug, err)
	}
	assertAccessPlanHeld(t, key.ID, svip.ID, ctx, false, "admin key bound to a disabled plan")
}

// 管理员 + 没有绑定行 → 不算持有（没有显式绑定就没有候选池收窄）。
func TestAccessPlanExplicitlyHeldByKeyAdminWithoutBinding(t *testing.T) {
	ctx, vip, _ := routeScopeFixture(t)
	admin := routeScopeUser(t, ctx, "route-scope-admin-unbound", model.UserRoleAdmin)
	key := routeScopeKey(t, ctx, admin.ID, "sk-moxia-route-scope-admin-unbound", nil, 0)
	assertAccessPlanHeld(t, key.ID, vip.ID, ctx, false, "admin key without any binding row")
}
