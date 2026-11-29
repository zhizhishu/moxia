package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// 「用户 × 方案 请求次数限制」统一闸门（next-1129b 第 2/3 件）的行为截图：
//
//	a. 超限 → 429 + Retry-After（头与 body 同秒数）+ code request_limited；
//	   被拒的请求根本没进 handler（上游零调用），且落了一条 request_limited 请求日志；
//	b. 三层优先级 用户例外 > 方案 > 全站默认：方案覆盖盖住全站默认，用户例外再盖住方案；
//	c. 没有方案语义的端点（模型清单/详情、控制台 Key 自助接口）仍然受管，但走固定的
//	   「无方案」桶（报告 R9），不占方案桶，也不改查询可见性；
//	d. 桶是 (用户, 有效方案 ID)：同用户两把 Key 同方案合计、换方案分桶、用户例外按方案分桶。
//
// 这些用例钉的是「闸门在 APIKeyAuth 里」这件事本身：任何一个挂 APIKeyAuth 的出口都
// 自动受管，不需要逐路径接线（图片 / raw 透传的端到端覆盖见
// internal/relay/request_limit_gate_relay_test.go）。

const requestLimitTestKey = "sk-octopus-request-limit-test"

func setRequestLimitSetting(t *testing.T, cfg model.RequestLimitConfig) {
	t.Helper()
	if cfg.WindowMinutes <= 0 {
		cfg.WindowMinutes = 1
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal request limit config: %v", err)
	}
	if err := op.SettingSetString(model.SettingKeyUserRequestLimit, string(raw)); err != nil {
		t.Fatalf("set %s: %v", model.SettingKeyUserRequestLimit, err)
	}
}

// requestLimitTestRouter 造一个「挂 APIKeyAuth + 一个记账 handler」的最小出口。
func requestLimitTestRouter(path string, downstream *int) *gin.Engine {
	router := gin.New()
	router.POST(path, APIKeyAuth(), func(c *gin.Context) {
		*downstream = *downstream + 1
		c.Status(http.StatusOK)
	})
	return router
}

func performRequestLimitRequest(t *testing.T, router *gin.Engine, path string, secret string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"m"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// bindRequestLimitPlan 把一个/几个方案先挂到用户名下，再绑到这些 Key 上。
//
// 为什么是两步：op.APIKeyAccessPlanSet 会校验「这把 Key 的 owner 到底能用哪些方案」
// （op.userAllowedAccessPlanIDSet）。用户建出来时一条档都没有（未指派，见
// op.normalizeUserPlanSelection：没点时不给档，也不拿站点默认冒充），用例里新建的方案
// 如果没先挂到用户名下，绑 Key 会被直接拒成
// `access plan "x" is not available for API key owner`。绑法照
// internal/modeltest/runner_test.go：先 UserAccessPlanSet，再 APIKeyAccessPlanSet。
func bindRequestLimitPlan(t *testing.T, ctx context.Context, user model.User, keys []model.APIKey, planIDs []int, defaultPlanID int) {
	t.Helper()
	if err := op.UserAccessPlanSet(user.ID, planIDs, defaultPlanID, ctx); err != nil {
		t.Fatalf("bind plans to user: %v", err)
	}
	for _, key := range keys {
		if err := op.APIKeyAccessPlanSet(key.ID, planIDs, defaultPlanID, ctx); err != nil {
			t.Fatalf("bind plans to key %d: %v", key.ID, err)
		}
	}
}

func TestRequestLimitGateRejectsAtTheUnifiedEntry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "request-limit", requestLimitTestKey, nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 2})

	downstream := 0
	router := requestLimitTestRouter("/v1/chat/completions", &downstream)

	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("request %d must pass, got %d: %s", i, rec.Code, rec.Body.String())
		}
		if downstream != i {
			t.Fatalf("request %d must reach the handler (downstream=%d)", i, downstream)
		}
	}

	// 日志是入队 + 异步落库 + 异步推送，先订阅再发请求（订阅通道带 10 个缓冲）。
	logs := op.RelayLogSubscribe()
	defer op.RelayLogUnsubscribe(logs)

	rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the third request must be 429, got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 2 {
		t.Fatalf("a rejected request must never reach the handler, downstream=%d", downstream)
	}
	retryAfter := strings.TrimSpace(rec.Header().Get("Retry-After"))
	if seconds, err := strconv.Atoi(retryAfter); err != nil || seconds < 1 {
		t.Fatalf("Retry-After must be a positive integer number of seconds, got %q", retryAfter)
	}
	body := rec.Body.String()
	if !strings.Contains(body, requestLimitCode) {
		t.Fatalf("body must carry code %q, got %s", requestLimitCode, body)
	}
	if !strings.Contains(body, "retry after "+retryAfter+"s") {
		t.Fatalf("body must carry the same retry-after seconds as the header (%q), got %s", retryAfter, body)
	}
	if strings.Contains(body, "channel_rate_limited") {
		t.Fatalf("a request-count rejection must not be labeled as the channel gate, got %s", body)
	}

	select {
	case entry := <-logs:
		if entry.ErrorCode != model.RelayLogErrorCodeRequestLimited {
			t.Fatalf("request log error_code = %q, want %q", entry.ErrorCode, model.RelayLogErrorCodeRequestLimited)
		}
		if !strings.Contains(entry.ErrorStrategy, "local_request_limit") ||
			!strings.Contains(entry.ErrorStrategy, "reason=request_limited") ||
			!strings.Contains(entry.ErrorStrategy, "stats_counted=false") {
			t.Fatalf("request log strategy = %q, want the local_request_limit markers", entry.ErrorStrategy)
		}
		if entry.ErrorStatus != http.StatusTooManyRequests {
			t.Fatalf("request log status = %d, want 429", entry.ErrorStatus)
		}
		if entry.APIKeyID != key.ID || entry.UserID != user.ID {
			t.Fatalf("request log identity = (key %d, user %d), want (%d, %d)", entry.APIKeyID, entry.UserID, key.ID, user.ID)
		}
		if !strings.Contains(entry.Error, "request limit exceeded") {
			t.Fatalf("request log error must say what happened, got %q", entry.Error)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("a rejected request must leave a request log row (request_limited)")
	}
}

// 三层优先级：用户例外 > 方案 > 全站默认（用户 02:49 口径）。
func TestRequestLimitPriorityUserBeatsPlanBeatsSiteDefault(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "request-limit-priority", "sk-octopus-request-limit-priority", nil)
	// 全站默认 10 次：方案覆盖 2 次要能盖住它。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 10})

	plan := model.AccessPlan{Slug: "limited", DisplayName: "Limited", Enabled: true, IsDefault: true, RequestLimitRequests: 2}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	downstream := 0
	router := requestLimitTestRouter("/v1/chat/completions", &downstream)

	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("plan allows request %d, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the plan override (2) must beat the site default (10), got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 2 {
		t.Fatalf("downstream = %d, want 2 (the plan override is the effective limit)", downstream)
	}

	// 单用户例外 1 次：优先级上盖住方案（2）与全站默认（10）。
	//
	// 注意这里的窗口**不是**新的：桶是 (用户, 有效方案 ID)（报告 R10），换一层规则只改上限，
	// 不能顺手发一条新的满额窗口。所以桶里已经有 2 笔、例外只给 1 笔，下一发当场 429——
	// 而且 429 的层名写的是 user exception（证明生效的确实是最高优先级那一层）。
	enabled, window, requests := true, 1, 1
	if _, err := op.UserPatch(model.UserPatchRequest{
		ID:                        user.ID,
		RequestLimitEnabled:       &enabled,
		RequestLimitWindowMinutes: &window,
		RequestLimitRequests:      &requests,
	}, user.ID, ctx); err != nil {
		t.Fatalf("enable user exception: %v", err)
	}

	rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the user exception (1) must beat the plan (2) and the site default (10), got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "user exception") {
		t.Fatalf("the 429 must name the user exception layer, got %s", rec.Body.String())
	}
	if downstream != 2 {
		t.Fatalf("downstream = %d, want 2 (the rejected request must not reach the handler)", downstream)
	}
}

// 「最大成功请求数」是单独一条窗口，且失败不计（防刷失败消耗）：
// 只有下游响应 < 400 的那几次才吃掉成功数名额。
func TestRequestLimitSuccessWindowCountsOnlySuccessfulRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "request-limit-success", "sk-octopus-request-limit-success", nil)
	// 请求数不限（0），只留 2 个「成功」名额。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 2})

	calls := 0
	router := gin.New()
	router.POST("/v1/chat/completions", APIKeyAuth(), func(c *gin.Context) { calls++; c.Status(http.StatusOK) })
	// 「下游失败」这一发必须走一条**已归类**的转发路径：/v1/broken 这种没登记的路径会被
	// apiKeyEndpointFamilyForPath 判成 Unclassified，而 model.APIKey.AllowsEndpointFamily
	// 对 Unclassified 恒为 false —— 于是中间件先回 403 endpoint_not_allowed，根本走不到
	// 这道次数闸。这里用同族（openai-compatible）的 /v1/embeddings 造失败响应。
	router.POST("/v1/embeddings", APIKeyAuth(), func(c *gin.Context) { calls++; c.Status(http.StatusInternalServerError) })

	// 两次失败：都放行，但一个成功名额都不占。
	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/embeddings", key.APIKey); rec.Code != http.StatusInternalServerError {
			t.Fatalf("failing request %d must still be admitted, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	// 两次成功：刚好用满 2 个成功名额。
	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("successful request %d must be admitted, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	// 第三次成功：成功数窗口满了 → 429，且没进 handler。
	rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the third success must be limited once the success window is full, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "successful requests 2/2") {
		t.Fatalf("the 429 must name the success window, got %s", rec.Body.String())
	}
	if calls != 4 {
		t.Fatalf("handler calls = %d, want 4 (2 failures + 2 successes; the limited one never runs)", calls)
	}
}

// 报告 R9：没有方案语义的端点（模型清单/详情、控制台 Key 自助接口）仍然受管（R5 要求
// login/stats、模型列表/详情都纳入口径），但走固定的「无方案」桶，不占方案桶、也不改查询可见性。
func TestRequestLimitModelMetadataAndConsoleUseTheNoPlanBucket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "request-limit-noplan", "sk-octopus-request-limit-noplan", nil)
	// 全站默认 1 = 「无方案」桶的名额；方案覆盖 5 = 方案桶的名额。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1})
	plan := model.AccessPlan{Slug: "metadata", DisplayName: "Metadata", Enabled: true, IsDefault: true, RequestLimitRequests: 5}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	calls := 0
	router := gin.New()
	router.GET("/api/v1/apikey/stats", APIKeyAuth(), func(c *gin.Context) { calls++; c.Status(http.StatusOK) })
	router.GET("/v1/models", APIKeyAuth(), func(c *gin.Context) { calls++; c.Status(http.StatusOK) })
	router.POST("/v1/chat/completions", APIKeyAuth(), func(c *gin.Context) { calls++; c.Status(http.StatusOK) })

	get := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}

	// 第一发模型清单吃掉「无方案」桶的唯一名额。
	if code := get("/v1/models"); code != http.StatusOK {
		t.Fatalf("the first model listing must pass, got %d", code)
	}
	// 控制台自助接口与模型清单共用一个「无方案」桶：这里是同一个名额，所以第二发就 429。
	if code := get("/api/v1/apikey/stats"); code != http.StatusTooManyRequests {
		t.Fatalf("console self-service shares the no-plan bucket and must be limited here, got %d", code)
	}

	// 方案桶另有 5 个名额：模型清单与控制台一发都没吃它们。
	for i := 1; i <= 5; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("relay request %d must pass under the plan bucket (5), got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth relay request must be limited, got %d: %s", rec.Code, rec.Body.String())
	}
	// 7 发到了 handler：1 发模型清单 + 5 发转发（控制台那发与第六发转发被拦下了）。
	if calls != 6 {
		t.Fatalf("handler calls = %d, want 6 (1 model list + 5 admitted relay requests)", calls)
	}
}

// performRequestLimitRequestWithPlan 与 performRequestLimitRequest 同形，只多一个
// X-Octopus-Plan 头（点名方案时用；空串 = 不带头）。
func performRequestLimitRequestWithPlan(t *testing.T, router *gin.Engine, path, secret, plan string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"m"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	if plan != "" {
		req.Header.Set("X-Octopus-Plan", plan)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// 报告 R8/R10：桶是 (用户, 有效方案 ID) —— 同一个人的两把 Key 绑同一个方案，
// 必须合计到同一条窗口，而不是各拿一份额度。
func TestRequestLimitSameUserTwoKeysShareOnePlanWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	keyA := createMiddlewareAuthAPIKey(t, ctx, user, "rl-two-keys-a", "sk-octopus-rl-two-keys-a", nil)
	keyB := createMiddlewareAuthAPIKey(t, ctx, user, "rl-two-keys-b", "sk-octopus-rl-two-keys-b", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 2})

	plan := model.AccessPlan{Slug: "shared-window", DisplayName: "Shared", Enabled: true, IsDefault: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{keyA, keyB}, []int{plan.ID}, plan.ID)

	downstream := 0
	router := requestLimitTestRouter("/v1/chat/completions", &downstream)

	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", keyA.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("key A first request must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", keyB.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("key B first request must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	// 第三发换了 Key、但同一个用户 + 同一个方案 → 同一条窗口 → 429。
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", keyB.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("two keys on one plan must share one window (2/2), got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 2 {
		t.Fatalf("handler calls = %d, want 2 (the shared window only admits 2)", downstream)
	}
}

// 报告 R18：用户例外配置对这个人的**每个方案桶**生效 —— 换到另一个合法方案是另一条窗口，
// 不是把所有方案的流量揉成一条，也不是把例外的名额合并成一份。
func TestRequestLimitUserExceptionAppliesToEveryPlanBucket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-plan-buckets", "sk-octopus-rl-plan-buckets", nil)
	// 全站默认给得很宽（10），让上限只可能来自用户例外。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 10})

	planA := model.AccessPlan{Slug: "bucket-a", DisplayName: "Bucket A", Enabled: true, IsDefault: true}
	if err := op.AccessPlanCreate(&planA, ctx); err != nil {
		t.Fatalf("create plan A: %v", err)
	}
	planB := model.AccessPlan{Slug: "bucket-b", DisplayName: "Bucket B", Enabled: true}
	if err := op.AccessPlanCreate(&planB, ctx); err != nil {
		t.Fatalf("create plan B: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{planA.ID, planB.ID}, planA.ID)

	enabled, window, requests := true, 1, 1
	if _, err := op.UserPatch(model.UserPatchRequest{
		ID:                        user.ID,
		RequestLimitEnabled:       &enabled,
		RequestLimitWindowMinutes: &window,
		RequestLimitRequests:      &requests,
	}, user.ID, ctx); err != nil {
		t.Fatalf("enable user exception: %v", err)
	}

	downstream := 0
	router := requestLimitTestRouter("/v1/chat/completions", &downstream)

	// 方案 A：1 个名额。
	if rec := performRequestLimitRequestWithPlan(t, router, "/v1/chat/completions", key.APIKey, planA.Slug); rec.Code != http.StatusOK {
		t.Fatalf("plan A first request must pass under the user exception (1), got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequestWithPlan(t, router, "/v1/chat/completions", key.APIKey, planA.Slug); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("plan A second request must be limited, got %d: %s", rec.Code, rec.Body.String())
	}
	// 方案 B：另一条桶，仍然有 1 个名额（例外配置对每个方案桶都生效）。
	if rec := performRequestLimitRequestWithPlan(t, router, "/v1/chat/completions", key.APIKey, planB.Slug); rec.Code != http.StatusOK {
		t.Fatalf("plan B is another bucket and must still admit its first request, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequestWithPlan(t, router, "/v1/chat/completions", key.APIKey, planB.Slug); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("plan B second request must be limited, got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 2 {
		t.Fatalf("handler calls = %d, want 2 (one per plan bucket)", downstream)
	}
}

// 报告 R8 + H3：裸 header / 非法方案不生成桶 —— 选档端点的方案解析失败时，限速层
// **不计数、不发 429**，沿端点自己的拒绝语义（relay.selectRouteGroup 回它自己的 403/400）。
//
// 改动前这里的行为是「解析失败落无方案桶」：无方案桶满时，一个写错方案头的请求先收到
// 429，而它本来会被下游回成 403（报告 H3 第二条不一致）。现在两件事一起钉：
//   - 错的方案头既不生成新桶、也不吃无方案桶的一个名额；
//   - 方案桶一点没被影响。
func TestRequestLimitInvalidPlanHeaderDefersToTheEndpointSemantics(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-bad-header", "sk-octopus-rl-bad-header", nil)
	// 无方案桶（全站默认）只有 1 个名额；方案桶有 5 个。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1})
	plan := model.AccessPlan{Slug: "real-plan", DisplayName: "Real", Enabled: true, IsDefault: true, RequestLimitRequests: 5}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	chatCalls, listingCalls := 0, 0
	router := gin.New()
	router.POST("/v1/chat/completions", APIKeyAuth(), func(c *gin.Context) { chatCalls++; c.Status(http.StatusOK) })
	router.GET("/v1/models", APIKeyAuth(), func(c *gin.Context) { listingCalls++; c.Status(http.StatusOK) })

	// 两发都带非法方案头：两发都必须走到 handler（限速层不抢 403），且谁都没动无方案桶。
	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequestWithPlan(t, router, "/v1/chat/completions", key.APIKey, "no-such-plan"); rec.Code != http.StatusOK {
			t.Fatalf("invalid plan header request %d must not be answered by the limiter, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if chatCalls != 2 {
		t.Fatalf("handler calls = %d, want 2 (an unresolvable plan must defer to the endpoint, not eat a bucket)", chatCalls)
	}

	// 无方案桶的那 1 个名额还在：第一发模型清单能过，第二发才 429。
	get := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := get("/v1/models"); code != http.StatusOK {
		t.Fatalf("the no-plan bucket must be untouched by the invalid header, got %d", code)
	}
	if code := get("/v1/models"); code != http.StatusTooManyRequests {
		t.Fatalf("the no-plan bucket is 1 and must be exhausted by the second listing, got %d", code)
	}
	if listingCalls != 1 {
		t.Fatalf("model listing calls = %d, want 1 (the limited one never runs)", listingCalls)
	}

	// 方案桶同样一个名额都没被吃掉：5 个都在。
	for i := 1; i <= 5; i++ {
		if rec := performRequestLimitRequestWithPlan(t, router, "/v1/chat/completions", key.APIKey, plan.Slug); rec.Code != http.StatusOK {
			t.Fatalf("plan bucket request %d must pass, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := performRequestLimitRequestWithPlan(t, router, "/v1/chat/completions", key.APIKey, plan.Slug); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth plan request must be limited, got %d: %s", rec.Code, rec.Body.String())
	}
}

// 报告 R10：运维给方案加/减覆盖值只是改上限，**不能**顺手发一条新的满额窗口。
func TestRequestLimitRuleChangeKeepsTheSameWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-rule-change", "sk-octopus-rl-rule-change", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 2})

	plan := model.AccessPlan{Slug: "rule-change", DisplayName: "Rule", Enabled: true, IsDefault: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	downstream := 0
	router := requestLimitTestRouter("/v1/chat/completions", &downstream)

	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("request %d must pass under the site default (2), got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the third request must be limited, got %d: %s", rec.Code, rec.Body.String())
	}

	// 给方案加一条覆盖（2 → 3）：生效层从「全站默认」换成「方案覆盖」，但桶没变，
	// 窗口里还是那 2 笔，所以下一发放行、再下一发 429。
	three := 3
	if _, err := op.AccessPlanUpdateRequestLimits(plan.ID, &three, nil, ctx); err != nil {
		t.Fatalf("set plan override: %v", err)
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("the window must continue at 2/3 after the rule change, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a rule change must not hand out a fresh window, got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 3 {
		t.Fatalf("handler calls = %d, want 3 (2 + 1 after the override was raised to 3)", downstream)
	}
}

// 报告 R7：准入结果落上下文、每请求只扣一次。同一条路由上多挂一层 APIKeyAuth（将来真有人
// 这么接线时）必须只读不扣 —— 否则第一发就会被扣两次、直接 429。
func TestRequestLimitIsChargedOncePerRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-once", "sk-octopus-rl-once", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1})

	calls := 0
	router := gin.New()
	router.POST("/v1/chat/completions", APIKeyAuth(), APIKeyAuth(), func(c *gin.Context) {
		calls++
		if _, ok := RequestLimitAdmissionOf(c); !ok {
			t.Errorf("the handler must be able to read the request-level admission record")
		}
		c.Status(http.StatusOK)
	})

	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("one request must consume exactly one slot even with the middleware mounted twice, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the second request must be limited (limit 1), got %d: %s", rec.Code, rec.Body.String())
	}
	if calls != 1 {
		t.Fatalf("handler calls = %d, want 1", calls)
	}
}

// 报告 R23：并发恰好 M 次 —— 「清窗 → 数数 → 判定 → 记账」在同一把锁里，
// 并发请求不会一起挤过上限。
func TestRequestLimitConcurrentRequestsStopExactlyAtTheLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-concurrent", "sk-octopus-rl-concurrent", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 3})

	router := gin.New()
	router.POST("/v1/chat/completions", APIKeyAuth(), func(c *gin.Context) { c.Status(http.StatusOK) })

	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, limited := 0, 0
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key.APIKey)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			mu.Lock()
			defer mu.Unlock()
			switch rec.Code {
			case http.StatusOK:
				ok++
			case http.StatusTooManyRequests:
				limited++
			}
		}()
	}
	wg.Wait()

	if ok != 3 || limited != 9 {
		t.Fatalf("concurrent admits = %d ok / %d limited, want exactly 3 / 9", ok, limited)
	}
}

// 报告 R13：运维把上限调低时，Retry-After 不能还按「最早那笔滑出」算 —— 那时窗口里仍然
// 超限，客户端按提示重试还是 429。必须等到「窗口里剩下 < limit」的那一笔滑出。
func TestRequestLimitRetryAfterWaitsForALoweredLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	base := time.Now()
	current := base
	previousNow := requestLimitNow
	requestLimitNow = func() time.Time { return current }
	t.Cleanup(func() { requestLimitNow = previousNow })

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-retry-after", "sk-octopus-rl-retry-after", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 10})

	downstream := 0
	router := requestLimitTestRouter("/v1/chat/completions", &downstream)

	// 10 笔记账，间隔 5 秒：最早 base+0s，最晚 base+45s。
	for i := 0; i < 10; i++ {
		current = base.Add(time.Duration(i) * 5 * time.Second)
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("request %d must pass under the limit 10, got %d: %s", i+1, rec.Code, rec.Body.String())
		}
	}

	// 上限 10 → 2：窗口里 10 笔、只允许 2 笔，得等 8 笔滑出 —— 也就是第 9 早的那笔
	// （base+40s）。在 base+50s 这一发，正确的 Retry-After 是 50 秒（40+60-50），
	// 按「最早那笔」算只会给 10 秒。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 2})
	current = base.Add(50 * time.Second)
	rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the request after the limit was lowered must be 429, got %d: %s", rec.Code, rec.Body.String())
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(rec.Header().Get("Retry-After")))
	if err != nil {
		t.Fatalf("Retry-After must be an integer number of seconds, got %q", rec.Header().Get("Retry-After"))
	}
	if seconds < 45 {
		t.Fatalf("Retry-After = %ds after lowering the limit to 2, want >= 45s (the window must drop below the new limit)", seconds)
	}
}

// 报告 R12/R23：窗口在进程内，重启即清零（ResetRequestLimits 就是这条语义的开关）。
func TestRequestLimitWindowsClearedOnRestart(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-restart", "sk-octopus-rl-restart", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1})

	downstream := 0
	router := requestLimitTestRouter("/v1/chat/completions", &downstream)

	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("first request must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request must be limited, got %d: %s", rec.Code, rec.Body.String())
	}

	ResetRequestLimits() // 进程重启：窗口清空
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("after a restart the window starts empty, got %d: %s", rec.Code, rec.Body.String())
	}
}

// 报告 R11：访客 Key 的 owner 是管理员 —— 它和这个管理员的普通 Key 落在同一条
// (用户, 方案) 窗口上，也就是「访客流量与管理员自己的额度合并计算」。这是报告要求纳入
// 验收的已知口径（不是 bug）；这条用例把它钉住，将来要做「访客独立额度」必须先改这里。
func TestRequestLimitGuestKeySharesTheOwnerWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	admin := createMiddlewareAuthUser(t, ctx)
	// 访客 Key 只能限定「当前可用模型」：先让 m1 可用（一条渠道 + 每个方案一条路由；这里不转发）。
	ch := model.Channel{Name: "guest-limit-seed", Enabled: true, Model: "m1", BaseUrls: []model.BaseUrl{{URL: "http://127.0.0.1:9"}}}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if _, err := op.AccessPlanUpdateRouteTargets(p.ID, []model.AccessRouteTarget{{AccessPlanID: p.ID, RequestModel: "m1", ChannelID: ch.ID,
			UpstreamModel: "m1", Priority: 1, Weight: 1, Enabled: true, BillingModelSource: "request_model", Mode: 3, FallbackMode: "none"}}, ctx); err != nil {
			t.Fatal(err)
		}
	}
	guest, err := op.GuestKeyCreate(model.GuestKeyRequest{Name: "g", Models: []string{"m1"}, ExpireAt: time.Now().Add(time.Hour).Unix(), MaxCost: 1}, "sk-octopus-guest-rl-test", admin, ctx)
	if err != nil {
		t.Fatal(err)
	}
	plain := createMiddlewareAuthAPIKey(t, ctx, admin, "plain-rl", "sk-octopus-plain-rl-test", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 2})

	downstream := 0
	router := requestLimitTestRouter("/v1/chat/completions", &downstream)

	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", guest.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("the guest key's first request must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", plain.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("the admin key's first request must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	// 第三发是访客 Key：和管理员的普通 Key 共用 (用户=管理员, 方案) 这一条窗口 → 429。
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", guest.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the guest key shares the owner's window and must be limited here, got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 2 {
		t.Fatalf("handler calls = %d, want 2 (guest + admin share one window of 2)", downstream)
	}
}
