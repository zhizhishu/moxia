package handlers

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zhizhishu/moxia/internal/model"
)

// 倍率（default_multiplier / multiplier）五个写入口：非法值一律 400（不是 500），
// 且不许落库、不许部分写入。走真实路由（AdminOnly + RequireJSON + 真 handler）。

func billingTestPlanList(t *testing.T, env userAdminEnv) []model.AccessPlan {
	t.Helper()
	rec, data := env.do(t, http.MethodGet, "/api/v1/access-plan/list", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list plans: %d %s", rec.Code, rec.Body.String())
	}
	var plans []model.AccessPlan
	if err := json.Unmarshal(data, &plans); err != nil {
		t.Fatalf("decode plans: %v", err)
	}
	return plans
}

func billingTestPlanBySlug(t *testing.T, env userAdminEnv, slug string) model.AccessPlan {
	t.Helper()
	for _, plan := range billingTestPlanList(t, env) {
		if plan.Slug == slug {
			return plan
		}
	}
	t.Fatalf("access plan %q not found", slug)
	return model.AccessPlan{}
}

func billingTestProfiles(t *testing.T, env userAdminEnv) map[string]model.AccessBillingProfile {
	t.Helper()
	rec, data := env.do(t, http.MethodGet, "/api/v1/access-plan/billing-profile/list", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list billing profiles: %d %s", rec.Code, rec.Body.String())
	}
	var profiles []model.AccessBillingProfile
	if err := json.Unmarshal(data, &profiles); err != nil {
		t.Fatalf("decode billing profiles: %v", err)
	}
	byName := make(map[string]model.AccessBillingProfile, len(profiles))
	for _, profile := range profiles {
		byName[profile.Name] = profile
	}
	return byName
}

// 建档入口：JSON 省略 default_multiplier = 默认 1；显式值真的落库；显式 <= 0 / 超过
// 4 位小数 = 400，且不留下半个方案。
func TestAccessPlanCreateMultiplierBodyDistinguishesOmittedFromExplicit(t *testing.T) {
	env := setupUserAdminEnv(t)
	// /access-plan/create 会排一次后台渠道同步，等它跑完再关库。
	t.Cleanup(waitAccessPlanSync)

	post := func(body map[string]any) (int, model.AccessPlan) {
		t.Helper()
		rec, data := env.do(t, http.MethodPost, "/api/v1/access-plan/create", env.token, body)
		var plan model.AccessPlan
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(data, &plan); err != nil {
				t.Fatalf("decode created plan: %v", err)
			}
		}
		return rec.Code, plan
	}

	code, omitted := post(map[string]any{"slug": "mult-omit", "display_name": "mult omit", "enabled": true})
	if code != http.StatusOK {
		t.Fatalf("create without multiplier: %d", code)
	}
	if omitted.DefaultMultiplier != 1 {
		t.Fatalf("omitted multiplier echoed %v, want 1", omitted.DefaultMultiplier)
	}
	if got := billingTestProfiles(t, env)["mult omit billing profile"]; got.DefaultMultiplier != 1 {
		t.Fatalf("omitted multiplier stored %v, want 1", got.DefaultMultiplier)
	}

	code, explicit := post(map[string]any{"slug": "mult-two", "display_name": "mult two", "enabled": true, "default_multiplier": 2})
	if code != http.StatusOK {
		t.Fatalf("create with multiplier 2: %d", code)
	}
	if explicit.DefaultMultiplier != 2 {
		t.Fatalf("explicit multiplier echoed %v, want 2", explicit.DefaultMultiplier)
	}
	if got := billingTestProfiles(t, env)["mult two billing profile"]; got.DefaultMultiplier != 2 {
		t.Fatalf("explicit multiplier stored %v, want 2", got.DefaultMultiplier)
	}

	for _, value := range []any{0, -0.5, 0.12345} {
		if code, _ := post(map[string]any{"slug": "mult-bad", "display_name": "mult bad", "enabled": true, "default_multiplier": value}); code != http.StatusBadRequest {
			t.Fatalf("create with %v: got %d want 400", value, code)
		}
	}
	for _, plan := range billingTestPlanList(t, env) {
		if plan.Slug == "mult-bad" {
			t.Fatalf("rejected plan create left slug %q behind", plan.Slug)
		}
	}
}

// 整表保存入口：默认倍率和每一条规则倍率都要先过校验；任何一条非法都整体拒绝，
// 不能出现「旧规则已删、新规则没写」。
func TestAccessPlanBillingRulesUpdateRejectsInvalidMultiplierWithoutPartialWrite(t *testing.T) {
	env := setupUserAdminEnv(t)
	vip := billingTestPlanBySlug(t, env, "vip")

	post := func(body map[string]any) int {
		t.Helper()
		rec, _ := env.do(t, http.MethodPost, "/api/v1/access-plan/billing-rule/update", env.token, body)
		return rec.Code
	}

	if code := post(map[string]any{
		"access_plan_id":     vip.ID,
		"default_multiplier": 1.25,
		"rules":              []map[string]any{{"model_name": "mult-keep", "multiplier": 1.5, "enabled": true}},
	}); code != http.StatusOK {
		t.Fatalf("seed billing rules: %d", code)
	}
	baseline := billingTestPlanBySlug(t, env, "vip")
	if baseline.DefaultMultiplier != 1.25 || len(baseline.BillingRules) != 1 || baseline.BillingRules[0].ModelName != "mult-keep" || baseline.BillingRules[0].Multiplier != 1.5 {
		t.Fatalf("baseline = %+v rules %+v", baseline, baseline.BillingRules)
	}

	cases := []struct {
		name string
		body map[string]any
	}{
		{"zero default", map[string]any{"access_plan_id": vip.ID, "default_multiplier": 0, "rules": []map[string]any{}}},
		{"negative default", map[string]any{"access_plan_id": vip.ID, "default_multiplier": -0.5}},
		{"default with too many decimals", map[string]any{"access_plan_id": vip.ID, "default_multiplier": 0.12345}},
		{"omitted default", map[string]any{"access_plan_id": vip.ID, "rules": []map[string]any{}}},
		{"zero rule", map[string]any{"access_plan_id": vip.ID, "default_multiplier": 2, "rules": []map[string]any{{"model_name": "mult-keep", "multiplier": 0}}}},
		{"rule with too many decimals", map[string]any{"access_plan_id": vip.ID, "default_multiplier": 2, "rules": []map[string]any{{"model_name": "mult-keep", "multiplier": 0.12345}}}},
		{"one good one bad rule", map[string]any{"access_plan_id": vip.ID, "default_multiplier": 2, "rules": []map[string]any{{"model_name": "mult-extra", "multiplier": 1.5}, {"model_name": "mult-keep", "multiplier": -1}}}},
	}
	for _, c := range cases {
		if code := post(c.body); code != http.StatusBadRequest {
			t.Fatalf("%s: got %d want 400", c.name, code)
		}
		after := billingTestPlanBySlug(t, env, "vip")
		if after.DefaultMultiplier != 1.25 || len(after.BillingRules) != 1 || after.BillingRules[0].ModelName != "mult-keep" || after.BillingRules[0].Multiplier != 1.5 {
			t.Fatalf("%s: rejected write changed stored billing: default=%v rules=%+v", c.name, after.DefaultMultiplier, after.BillingRules)
		}
	}
}

// 计费档案 / 单条模型规则的建与改：省略倍率在创建时落 1、在更新时 400；
// 显式非法值一律 400 且不改库。
func TestAccessBillingProfileAndModelRuleEndpointsReturnBadRequest(t *testing.T) {
	env := setupUserAdminEnv(t)

	createProfile := func(body map[string]any) (int, model.AccessBillingProfile) {
		t.Helper()
		rec, data := env.do(t, http.MethodPost, "/api/v1/access-plan/billing-profile/create", env.token, body)
		var profile model.AccessBillingProfile
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(data, &profile); err != nil {
				t.Fatalf("decode created profile: %v", err)
			}
		}
		return rec.Code, profile
	}

	code, accepted := createProfile(map[string]any{"name": "mult profile ok", "default_multiplier": 0.1234})
	if code != http.StatusOK || accepted.DefaultMultiplier != 0.1234 {
		t.Fatalf("profile create 0.1234: code=%d stored=%v", code, accepted.DefaultMultiplier)
	}
	code, omitted := createProfile(map[string]any{"name": "mult profile omit"})
	if code != http.StatusOK || omitted.DefaultMultiplier != 1 {
		t.Fatalf("profile create without multiplier: code=%d stored=%v", code, omitted.DefaultMultiplier)
	}
	for _, value := range []any{0, -0.5, 0.12345} {
		if code, _ := createProfile(map[string]any{"name": "mult profile bad", "default_multiplier": value}); code != http.StatusBadRequest {
			t.Fatalf("profile create with %v: got %d want 400", value, code)
		}
	}
	if _, exists := billingTestProfiles(t, env)["mult profile bad"]; exists {
		t.Fatalf("rejected profile create was persisted")
	}

	updateProfile := func(body map[string]any) int {
		t.Helper()
		rec, _ := env.do(t, http.MethodPost, "/api/v1/access-plan/billing-profile/update", env.token, body)
		return rec.Code
	}
	if code := updateProfile(map[string]any{"id": accepted.ID, "name": "mult profile ok"}); code != http.StatusBadRequest {
		t.Fatalf("profile update without multiplier: got %d want 400", code)
	}
	if code := updateProfile(map[string]any{"id": accepted.ID, "name": "mult profile ok", "default_multiplier": 0}); code != http.StatusBadRequest {
		t.Fatalf("profile update with 0: got %d want 400", code)
	}
	if got := billingTestProfiles(t, env)["mult profile ok"]; got.DefaultMultiplier != 0.1234 {
		t.Fatalf("rejected profile update changed stored multiplier to %v", got.DefaultMultiplier)
	}
	if code := updateProfile(map[string]any{"id": accepted.ID, "name": "mult profile ok", "default_multiplier": 1.25}); code != http.StatusOK {
		t.Fatalf("profile update 1.25: got %d want 200", code)
	}

	createRule := func(body map[string]any) (int, model.AccessBillingModelRule) {
		t.Helper()
		rec, data := env.do(t, http.MethodPost, "/api/v1/access-plan/billing-model-rule/create", env.token, body)
		var rule model.AccessBillingModelRule
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(data, &rule); err != nil {
				t.Fatalf("decode created rule: %v", err)
			}
		}
		return rec.Code, rule
	}

	ruleCode, rule := createRule(map[string]any{"billing_profile_id": accepted.ID, "model_name": "mult-rule", "enabled": true})
	if ruleCode != http.StatusOK || rule.Multiplier != 1 {
		t.Fatalf("rule create without multiplier: code=%d stored=%v", ruleCode, rule.Multiplier)
	}
	for _, value := range []any{0, -0.5, 0.12345} {
		if code, _ := createRule(map[string]any{"billing_profile_id": accepted.ID, "model_name": "mult-rule-bad", "multiplier": value}); code != http.StatusBadRequest {
			t.Fatalf("rule create with %v: got %d want 400", value, code)
		}
	}

	updateRule := func(body map[string]any) int {
		t.Helper()
		rec, _ := env.do(t, http.MethodPost, "/api/v1/access-plan/billing-model-rule/update", env.token, body)
		return rec.Code
	}
	if code := updateRule(map[string]any{"id": rule.ID, "billing_profile_id": accepted.ID, "model_name": "mult-rule", "enabled": true}); code != http.StatusBadRequest {
		t.Fatalf("rule update without multiplier: got %d want 400", code)
	}
	if code := updateRule(map[string]any{"id": rule.ID, "billing_profile_id": accepted.ID, "model_name": "mult-rule", "enabled": true, "multiplier": 0}); code != http.StatusBadRequest {
		t.Fatalf("rule update with 0: got %d want 400", code)
	}
	if code := updateRule(map[string]any{"id": rule.ID, "billing_profile_id": accepted.ID, "model_name": "mult-rule", "enabled": true, "multiplier": 0.5}); code != http.StatusOK {
		t.Fatalf("rule update 0.5: got %d want 200", code)
	}
	stored := billingTestProfiles(t, env)["mult profile ok"]
	if stored.DefaultMultiplier != 1.25 || len(stored.ModelRules) != 1 || stored.ModelRules[0].Multiplier != 0.5 {
		t.Fatalf("stored profile after rule writes = %+v rules %+v", stored, stored.ModelRules)
	}
}

// 方案保存入口：显式倍率（含 0）在写库前就拒绝 —— SavePlan 会先写 limits 再写方案，
// 不能等它失败留下半截。
func TestAccessPlanUpdateRejectsExplicitMultiplierBeforeAnyWrite(t *testing.T) {
	env := setupUserAdminEnv(t)
	t.Cleanup(waitAccessPlanSync)
	baseline := billingTestPlanBySlug(t, env, "vip")

	post := func(multiplier any) int {
		t.Helper()
		rec, _ := env.do(t, http.MethodPost, "/api/v1/access-plan/update", env.token, map[string]any{
			"id": baseline.ID, "slug": baseline.Slug, "display_name": "mult renamed",
			"enabled": true, "is_default": baseline.IsDefault,
			"request_limit_requests": 9, "default_multiplier": multiplier,
		})
		return rec.Code
	}

	for _, value := range []any{0, -0.5, 0.12345} {
		if code := post(value); code != http.StatusBadRequest {
			t.Fatalf("plan update with %v: got %d want 400", value, code)
		}
		after := billingTestPlanBySlug(t, env, "vip")
		if after.DisplayName != baseline.DisplayName || after.RequestLimitRequests != baseline.RequestLimitRequests {
			t.Fatalf("plan update with %v wrote partially: display=%q limits=%d", value, after.DisplayName, after.RequestLimitRequests)
		}
	}

	if code := post(1.25); code != http.StatusOK {
		t.Fatalf("plan update with 1.25: got %d want 200", code)
	}
	after := billingTestPlanBySlug(t, env, "vip")
	if after.DisplayName != "mult renamed" || after.RequestLimitRequests != 9 {
		t.Fatalf("plan update did not apply: display=%q limits=%d", after.DisplayName, after.RequestLimitRequests)
	}
	// 显式合法倍率不报错，但方案保存本身不写计费列（不改变原有职责）。
	if after.DefaultMultiplier != baseline.DefaultMultiplier {
		t.Fatalf("plan update wrote billing: %v -> %v", baseline.DefaultMultiplier, after.DefaultMultiplier)
	}
}
