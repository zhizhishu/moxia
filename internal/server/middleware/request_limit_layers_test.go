package middleware

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
)

// 三层配置 × 四档口径（请求数 / 成功数 / TPM / 最大并发）的解析截图：
//
//	a. 优先级 用户例外 > 方案 > 全站默认：用户层开着就无视方案与全站默认；方案里 > 0 的那一项
//	   盖住全站默认，<= 0 的那一项（独立地）跟随全站默认；四项都 0 的方案落到全站默认；
//	b. 全站默认那一层的 max_tpm / max_concurrent 必须真的进到生效层里（不是只存在 JSON 里）；
//	c. 只配 TPM 或只配最大并发也算「有限制」—— requestLimitLayer.unlimited() 不许把它当不限跳过；
//	d. 全站总开关关着且用户层没开 = 不计数（方案层与全站默认都不生效），用户层开着照旧生效。
func TestResolveRequestLimitLayerPrecedence(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	site := model.RequestLimitConfig{Enabled: true, WindowMinutes: 2, MaxRequests: 10, MaxSuccess: 5, MaxTPM: 1000, MaxConcurrent: 8}
	cases := []struct {
		name  string
		owner model.User
		plan  *model.AccessPlan
		want  requestLimitLayer
	}{
		{
			name: "plan overrides only the dimensions it sets",
			plan: &model.AccessPlan{ID: 7, DisplayName: "Gold", RequestLimitTPM: 2000},
			want: requestLimitLayer{
				label: "plan Gold", windowMinutes: 2,
				maxRequests: 10, maxSuccess: 5, maxTPM: 2000, maxConcurrent: 8,
			},
		},
		{
			name: "plan overrides max_concurrent alone",
			plan: &model.AccessPlan{ID: 8, DisplayName: "Platinum", RequestLimitMaxConcurrent: 3},
			want: requestLimitLayer{
				label: "plan Platinum", windowMinutes: 2,
				maxRequests: 10, maxSuccess: 5, maxTPM: 1000, maxConcurrent: 3,
			},
		},
		{
			name: "a plan with all four dimensions zero falls back to the site default",
			plan: &model.AccessPlan{ID: 9, DisplayName: "Free"},
			want: requestLimitLayer{
				label: "site default", windowMinutes: 2,
				maxRequests: 10, maxSuccess: 5, maxTPM: 1000, maxConcurrent: 8,
			},
		},
		{
			name:  "no plan",
			want: requestLimitLayer{
				label: "site default", windowMinutes: 2,
				maxRequests: 10, maxSuccess: 5, maxTPM: 1000, maxConcurrent: 8,
			},
		},
		{
			name: "user exception wins over the plan and the site default",
			owner: model.User{
				RequestLimitEnabled: true, RequestLimitWindowMinutes: 1,
				RequestLimitTPM: 50, RequestLimitMaxConcurrent: 2,
			},
			plan: &model.AccessPlan{ID: 7, DisplayName: "Gold", RequestLimitTPM: 2000, RequestLimitMaxConcurrent: 3},
			want: requestLimitLayer{
				label: "user exception", windowMinutes: 1,
				maxRequests: 0, maxSuccess: 0, maxTPM: 50, maxConcurrent: 2,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setRequestLimitSetting(t, site)
			layer, planID, countable := resolveRequestLimit(nil, tc.owner, tc.plan, nil)
			if !countable {
				t.Fatalf("resolveRequestLimit = not countable, want a counting layer")
			}
			wantPlanID := 0
			if tc.plan != nil {
				wantPlanID = tc.plan.ID
			}
			if planID != wantPlanID {
				t.Fatalf("bucket planID = %d, want %d", planID, wantPlanID)
			}
			if layer != tc.want {
				t.Fatalf("layer = %+v, want %+v", layer, tc.want)
			}
		})
	}
}

// 用户例外不受全站总开关影响；总开关关着又没有用户例外 = 整层不计数（方案覆盖与全站默认
// 都不生效；方案头解析失败那条分支见 request_limit_site_switch_test.go）。
func TestResolveRequestLimitUserExceptionIgnoresTheSiteSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	plan := &model.AccessPlan{ID: 11, DisplayName: "Paid", RequestLimitRequests: 3}
	for _, enabled := range []bool{true, false} {
		setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: enabled, WindowMinutes: 3, MaxRequests: 10, MaxConcurrent: 9})
		owner := model.User{RequestLimitEnabled: true, RequestLimitMaxConcurrent: 2}
		layer, planID, countable := resolveRequestLimit(nil, owner, plan, nil)
		if !countable || planID != plan.ID {
			t.Fatalf("site enabled=%v: countable=%v planID=%d, want true / %d", enabled, countable, planID, plan.ID)
		}
		if layer.label != "user exception" || layer.maxConcurrent != 2 || layer.maxTPM != 0 || layer.maxRequests != 0 {
			t.Fatalf("site enabled=%v: layer = %+v, want the user exception layer with max_concurrent 2 only", enabled, layer)
		}

		if _, _, countable := resolveRequestLimit(nil, model.User{}, plan, nil); countable != enabled {
			t.Fatalf("site enabled=%v without a user exception: countable=%v, want %v", enabled, countable, enabled)
		}
	}
}

// 只配 TPM / 只配最大并发的生效层不能被 unlimited 快路径跳过；四档全 0 才是「不限」。
func TestRequestLimitLayerUnlimitedCoversTPMAndMaxConcurrent(t *testing.T) {
	if (requestLimitLayer{windowMinutes: 1, maxTPM: 1}).unlimited() {
		t.Fatal("a TPM-only layer is not unlimited")
	}
	if (requestLimitLayer{windowMinutes: 1, maxConcurrent: 1}).unlimited() {
		t.Fatal("a max-concurrency-only layer is not unlimited")
	}
	if !(requestLimitLayer{windowMinutes: 1}).unlimited() {
		t.Fatal("a layer with all four dimensions zero is unlimited")
	}
	if !(requestLimitLayer{}).unlimited() {
		t.Fatal("a layer without a window is unlimited")
	}

	// 全站默认那一层的构造必须把 max_tpm / max_concurrent 带出来（JSON 里配了就要生效）。
	site := siteRequestLimitLayer(model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxTPM: 700, MaxConcurrent: 4}, 1)
	if site.maxTPM != 700 || site.maxConcurrent != 4 || site.unlimited() {
		t.Fatalf("site layer = %+v, want max_tpm 700 / max_concurrent 4 and not unlimited", site)
	}
	// 方案层只覆盖 TPM 时，并发那一项必须独立地跟随全站默认。
	layer, ok := planRequestLimitLayer(
		&model.AccessPlan{ID: 3, DisplayName: "P", RequestLimitTPM: 900},
		model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 10, MaxTPM: 700, MaxConcurrent: 4}, 1)
	if !ok || layer.maxTPM != 900 || layer.maxConcurrent != 4 || layer.maxRequests != 10 || layer.maxSuccess != 0 {
		t.Fatalf("plan layer = %+v (ok=%v), want tpm 900 / max_concurrent 4 / requests 10 inherited", layer, ok)
	}
	if _, ok := planRequestLimitLayer(nil, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1}, 1); ok {
		t.Fatal("without a plan there is no plan layer")
	}
}

// 用户层的统计周期：只配最大并发也按 1 分钟（与只配 RPM / TPM 同口径），旧形态照旧继承全站周期。
func TestUserRequestLimitLayerConcurrencyOnlyUsesOneMinute(t *testing.T) {
	concurrencyOnly := userRequestLimitLayer(model.User{RequestLimitEnabled: true, RequestLimitMaxConcurrent: 3}, 5)
	if concurrencyOnly.windowMinutes != model.RequestLimitMinWindowMinutes || concurrencyOnly.maxConcurrent != 3 {
		t.Fatalf("concurrency-only user layer = %+v, want a 1-minute window with max_concurrent 3", concurrencyOnly)
	}
	legacy := userRequestLimitLayer(model.User{RequestLimitEnabled: true, RequestLimitSuccess: 3}, 5)
	if legacy.windowMinutes != 5 {
		t.Fatalf("success-only legacy layer window = %d, want the site window 5", legacy.windowMinutes)
	}
}
