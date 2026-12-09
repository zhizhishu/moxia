package middleware

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/snapshot"
)

// Track 2：用户独立限速（users.request_limit_*）与全站总开关（settings.user_request_limit.enabled）。
//
// 口径：用户开关打开 = 只按用户自己的 RPM / 成功数 / TPM 限速，与全站总开关、方案覆盖、
// 设置键缺失/空值/坏 JSON 都无关；没开用户开关的人维持原行为（全站开关 + 方案覆盖 >
// 全站默认，关着就一笔都不计、一次都不拒）。选档失败仍然优先沿端点自己的 403/400。
//
// 这些用例走真实 APIKeyAuth 出口；TPM 的「全站关仍记账并拒绝」由 request_limit_tpm_test.go
// 的 TestRequestLimitTPMIsOffUnlessTheLayerIsOn 钉住，这里不重复。

// dropRequestLimitSetting 模拟设置键缺失（老库没播种 / 行被删）：op.SettingGetString 返回
// error。测试库是临时库，只删进程内快照，用后恢复。
func dropRequestLimitSetting(t *testing.T) {
	t.Helper()
	original, err := op.SettingGetString(model.SettingKeyUserRequestLimit)
	if err != nil {
		t.Fatalf("read seeded setting: %v", err)
	}
	snapshot.Settings.Del(model.SettingKeyUserRequestLimit)
	t.Cleanup(func() { snapshot.Settings.Set(model.SettingKeyUserRequestLimit, original) })
}

// 全站总开关关着 / 设置键缺失 / 值为空串时，用户自己的三种额度都照旧生效：
// 第一发放行、第二发 429 + Retry-After；TPM 还要看到真实用量进了窗口。
func TestRequestLimitUserQuotasIgnoreTheSiteGate(t *testing.T) {
	offSite := func(t *testing.T) {
		setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: false, WindowMinutes: 1})
	}
	emptySite := func(t *testing.T) {
		if err := op.SettingSetString(model.SettingKeyUserRequestLimit, ""); err != nil {
			t.Fatalf("clear setting: %v", err)
		}
	}
	cases := []struct {
		name     string
		prepare  func(*testing.T)
		patch    model.UserPatchRequest
		tokens   bool
		wantBody string
	}{
		{"site off / user RPM", offSite, model.UserPatchRequest{RequestLimitRequests: intPtr(1)}, false, "requests 1/1"},
		{"site off / user success window", offSite, model.UserPatchRequest{RequestLimitWindowMinutes: intPtr(1), RequestLimitRequests: intPtr(0), RequestLimitSuccess: intPtr(1)}, false, "successful requests 1/1"},
		{"site key missing / user RPM", dropRequestLimitSetting, model.UserPatchRequest{RequestLimitRequests: intPtr(1)}, false, "requests 1/1"},
		{"site key missing / user TPM", dropRequestLimitSetting, model.UserPatchRequest{RequestLimitTPM: intPtr(500)}, true, "tokens 600/500"},
		{"site key empty / user RPM", emptySite, model.UserPatchRequest{RequestLimitRequests: intPtr(1)}, false, "requests 1/1"},
		{"site key empty / user TPM", emptySite, model.UserPatchRequest{RequestLimitTPM: intPtr(500)}, true, "tokens 600/500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			ctx := setupMiddlewareAuthDB(t)
			ResetRequestLimits()
			t.Cleanup(ResetRequestLimits)
			tc.prepare(t)
			user := createMiddlewareAuthUser(t, ctx)
			key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-site-gate", "sk-moxia-rl-site-gate", nil)
			enableRequestLimitTPM(t, ctx, user, tc.patch)

			calls := 0
			var admission RequestLimitAdmission
			router := gin.New()
			router.POST("/v1/chat/completions", APIKeyAuth(), func(c *gin.Context) {
				calls++
				admission, _ = RequestLimitAdmissionOf(c)
				if tc.tokens {
					RequestLimitRecordTokens(c.Request.Context(), requestLimitTPMTokens)
				}
				c.Status(http.StatusOK)
			})

			if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
				t.Fatalf("the first request must pass on the user's own quota, got %d: %s", rec.Code, rec.Body.String())
			}
			if admission.Layer != "user exception" || admission.WindowMinutes != model.RequestLimitMinWindowMinutes {
				t.Fatalf("admission = %+v, want the user exception layer at 1 minute", admission)
			}
			rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("the second request must be rejected by the user's own quota, got %d: %s", rec.Code, rec.Body.String())
			}
			seconds, err := strconv.Atoi(strings.TrimSpace(rec.Header().Get("Retry-After")))
			if err != nil || seconds < 1 {
				t.Fatalf("Retry-After must be a positive integer number of seconds, got %q", rec.Header().Get("Retry-After"))
			}
			if body := rec.Body.String(); !strings.Contains(body, "user exception") || !strings.Contains(body, tc.wantBody) {
				t.Fatalf("the 429 must name the user exception layer and %q, got %s", tc.wantBody, body)
			}
			if calls != 1 {
				t.Fatalf("handler calls = %d, want 1 (the rejected request never runs)", calls)
			}
			if tc.tokens {
				if marks, tokens := requestLimitTPMUserTotal(user.ID); marks != 1 || tokens != requestLimitTPMTokens {
					t.Fatalf("token accounting = (%d marks, %d tokens), want (1, %d)", marks, tokens, requestLimitTPMTokens)
				}
			}
		})
	}
}

// 全站总开关关着、用户也没开独立限速：方案覆盖同样不生效（整层一笔都不计、一次都不拒）。
func TestRequestLimitSiteSwitchOffIgnoresPlanOverridesWithoutTheUserLayer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-site-off-plan", "sk-moxia-rl-site-off-plan", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: false, WindowMinutes: 1})
	plan := model.AccessPlan{Slug: "site-off-plan", DisplayName: "Site off", Enabled: true, IsDefault: true, RequestLimitRequests: 1}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	downstream := 0
	router := requestLimitRouteTestRouter(http.MethodPost, "/v1/chat/completions", &downstream, func(c *gin.Context) {
		if _, ok := RequestLimitAdmissionOf(c); ok {
			t.Errorf("the gate is off and the user did not opt in: no admission may be recorded")
		}
	})
	for i := 1; i <= 3; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("request %d must pass while the whole gate is off, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if downstream != 3 {
		t.Fatalf("handler calls = %d, want 3 (the gate must not reject anything)", downstream)
	}
	requestLimiter.mu.Lock()
	_, hasRequests := requestLimiter.requests[requestLimitCounterKey{userID: user.ID, planID: plan.ID}]
	_, hasSuccess := requestLimiter.success[requestLimitCounterKey{userID: user.ID, planID: plan.ID}]
	requestLimiter.mu.Unlock()
	if hasRequests || hasSuccess {
		t.Fatalf("the gate is off and the user did not opt in: no bucket may be written (requests=%v success=%v)", hasRequests, hasSuccess)
	}
}

// resolver 的周期兜底（不起真实路由）：旧 success-only 形态继承合法的全站周期（启用与否都算），
// 配了 RPM 的形态按 1 分钟，设置坏 JSON / 键缺失同样兜底 1 分钟。
func TestResolveRequestLimitUserWindowFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	setSite := func(cfg model.RequestLimitConfig) func(*testing.T) {
		return func(t *testing.T) { setRequestLimitSetting(t, cfg) }
	}
	cases := []struct {
		name    string
		prepare func(*testing.T)
		owner   model.User
		want    int
	}{
		{"enabled site window is inherited", setSite(model.RequestLimitConfig{Enabled: true, WindowMinutes: 5}), model.User{RequestLimitEnabled: true, RequestLimitSuccess: 3}, 5},
		{"disabled site window is still inherited", setSite(model.RequestLimitConfig{Enabled: false, WindowMinutes: 7}), model.User{RequestLimitEnabled: true, RequestLimitSuccess: 3}, 7},
		{"RPM without a window defaults to 1 minute", setSite(model.RequestLimitConfig{Enabled: false, WindowMinutes: 7}), model.User{RequestLimitEnabled: true, RequestLimitRequests: 2}, 1},
		{"explicit user window wins", setSite(model.RequestLimitConfig{Enabled: true, WindowMinutes: 5}), model.User{RequestLimitEnabled: true, RequestLimitWindowMinutes: 3, RequestLimitSuccess: 1}, 3},
		{"invalid site JSON falls back to 1 minute", func(t *testing.T) {
			if err := op.SettingSetString(model.SettingKeyUserRequestLimit, "{"); err != nil {
				t.Fatalf("write invalid setting: %v", err)
			}
		}, model.User{RequestLimitEnabled: true, RequestLimitSuccess: 3}, 1},
		{"missing site key falls back to 1 minute", dropRequestLimitSetting, model.User{RequestLimitEnabled: true, RequestLimitSuccess: 3}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.prepare(t)
			layer, planID, countable := resolveRequestLimit(nil, tc.owner, nil, nil)
			if !countable || planID != 0 {
				t.Fatalf("resolve = (countable %v, planID %d), want (true, 0)", countable, planID)
			}
			if layer.windowMinutes != tc.want {
				t.Fatalf("window = %d minutes, want %d", layer.windowMinutes, tc.want)
			}
		})
	}
}

// 全站总开关关着 + 方案头解析失败 + 用户开了独立限速：沿用端点的 403，不许换成 429，
// 也不许吃掉用户窗口里的名额。
func TestRequestLimitBadPlanHeaderKeepsEndpointRejectionWhenTheUserLayerIsOn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-site-off-bad-plan", "sk-moxia-rl-site-off-bad-plan", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: false, WindowMinutes: 1})
	enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitRequests: intPtr(1)})
	plan := model.AccessPlan{Slug: "bad-plan-real", DisplayName: "Real", Enabled: true, IsDefault: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	downstream, endpointRejections, counted := 0, 0, 0
	router := gin.New()
	router.POST("/v1/chat/completions", APIKeyAuth(), func(c *gin.Context) {
		// 与 relay.selectRouteGroup 同口径：方案解析失败回端点自己的 403。
		resolution, ok := AccessPlanResolutionOf(c)
		if ok && resolution.Err != nil {
			endpointRejections++
			c.Status(http.StatusForbidden)
			return
		}
		if _, ok := RequestLimitAdmissionOf(c); ok {
			counted++
		}
		downstream++
		c.Status(http.StatusOK)
	})

	for i := 1; i <= 3; i++ {
		rec := performRequestLimitRequestWithPlan(t, router, "/v1/chat/completions", key.APIKey, "no-such-plan")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("bad plan header request %d must keep the endpoint's 403, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if endpointRejections != 3 || downstream != 0 || counted != 0 {
		t.Fatalf("bad plan headers: endpoint rejections=%d downstream=%d counted=%d, want 3/0/0", endpointRejections, downstream, counted)
	}

	// 用户窗口没被这些请求吃掉：合法请求第一发放行、第二发才 429。
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("the user's window must still be empty after the endpoint rejections, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the user's RPM (1) must still apply to valid requests, got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 1 {
		t.Fatalf("handler calls = %d, want 1 (one admitted request)", downstream)
	}
}
