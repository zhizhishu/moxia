package handlers

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

func seededPlanHTTP(t *testing.T, ctx context.Context, slug string) model.AccessPlan {
	t.Helper()
	var plan model.AccessPlan
	if err := db.GetDB().WithContext(ctx).Where("slug = ?", slug).Take(&plan).Error; err != nil {
		t.Fatalf("load seeded plan %q: %v", slug, err)
	}
	return plan
}

// 走真实路由表 + Auth/AdminOnly + handler，验证 409 的 HTTP 契约。
// 每次请求前都重造旧态：上一次请求写下的绑定不能污染下一次的期望值。
func TestUserUpdatePlanConflictHTTP(t *testing.T) {
	env := setupUserAdminEnv(t)
	vip := seededPlanHTTP(t, env.ctx, "vip")
	svip := seededPlanHTTP(t, env.ctx, "svip")
	target, err := op.UserCreate(model.UserCreateRequest{
		Username: "tier-conflict-http", Password: "p@ssw0rd",
		Role: model.UserRoleUser, Status: model.UserStatusActive,
	}, env.ctx)
	if err != nil {
		t.Fatalf("create target: %v", err)
	}

	seedEmpty := func(master int) {
		t.Helper()
		if err := db.GetDB().Where("user_id = ?", target.ID).Delete(&model.UserAccessPlan{}).Error; err != nil {
			t.Fatalf("clear bindings: %v", err)
		}
		if err := db.GetDB().Model(&model.User{}).Where("id = ?", target.ID).
			UpdateColumn("default_access_plan_id", master).Error; err != nil {
			t.Fatalf("seed master column: %v", err)
		}
		if err := op.InitCache(); err != nil {
			t.Fatalf("refresh op cache: %v", err)
		}
	}
	call := func(expectedIDs []int, expectedMaster, desiredMaster int) string {
		t.Helper()
		rec, _ := env.do(t, http.MethodPost, "/api/v1/user/update", env.token, map[string]any{
			"id":                              target.ID,
			"access_plan_ids":                 []int{vip.ID},
			"default_access_plan_id":          desiredMaster,
			"expected_access_plan_ids":        expectedIDs,
			"expected_default_access_plan_id": expectedMaster,
		})
		if rec.Code != http.StatusOK && rec.Code != http.StatusConflict {
			t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
		}
		if rec.Code == http.StatusOK {
			return "200"
		}
		if !strings.Contains(rec.Body.String(), "user_plans_conflict") {
			t.Fatalf("missing error_code: %s", rec.Body.String())
		}
		return "409"
	}

	// 1) 期望主档 = 落库列 → 200；2) 重造零绑定旧态，期望 0 → 409。
	seedEmpty(vip.ID)
	if got := call([]int{}, vip.ID, vip.ID); got != "200" {
		t.Fatalf("stored master must pass, got %s", got)
	}
	seedEmpty(vip.ID)
	if got := call([]int{}, 0, vip.ID); got != "409" {
		t.Fatalf("expected master 0 must conflict, got %s", got)
	}

	// 3) 多默认档：派生 max 通过，期望 min → 409（每次重造旧态）。
	low, high := vip, svip
	if low.ID > high.ID {
		low, high = high, low
	}
	seedDouble := func() {
		t.Helper()
		if err := db.GetDB().Where("user_id = ?", target.ID).Delete(&model.UserAccessPlan{}).Error; err != nil {
			t.Fatalf("clear bindings: %v", err)
		}
		rows := []model.UserAccessPlan{
			{UserID: target.ID, AccessPlanID: low.ID, IsDefault: true},
			{UserID: target.ID, AccessPlanID: high.ID, IsDefault: true},
		}
		if err := db.GetDB().Create(&rows).Error; err != nil {
			t.Fatalf("seed double default: %v", err)
		}
		if err := op.InitCache(); err != nil {
			t.Fatalf("refresh op cache: %v", err)
		}
	}
	callMulti := func(expectedMaster int) string {
		t.Helper()
		rec, _ := env.do(t, http.MethodPost, "/api/v1/user/update", env.token, map[string]any{
			"id":                              target.ID,
			"access_plan_ids":                 []int{low.ID, high.ID},
			"default_access_plan_id":          high.ID,
			"expected_access_plan_ids":        []int{low.ID, high.ID},
			"expected_default_access_plan_id": expectedMaster,
		})
		if rec.Code == http.StatusOK {
			return "200"
		}
		if rec.Code == http.StatusConflict {
			return "409"
		}
		t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
		return ""
	}
	seedDouble()
	if got := callMulti(high.ID); got != "200" {
		t.Fatalf("multi-default derived master must pass, got %s", got)
	}
	seedDouble()
	if got := callMulti(low.ID); got != "409" {
		t.Fatalf("multi-default non-derived master must conflict, got %s", got)
	}

	// 4) 旧客户端兼容：不带 expected_* → 200。
	rec, _ := env.do(t, http.MethodPost, "/api/v1/user/update", env.token, map[string]any{
		"id": target.ID, "access_plan_ids": []int{vip.ID}, "default_access_plan_id": vip.ID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy client must keep working, got %d %s", rec.Code, rec.Body.String())
	}
}
