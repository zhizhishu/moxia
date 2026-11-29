package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
//	c. 不限路径不吃名额：/api/* 与 GET /v1/models 不算转发请求（控制台轮询不该被限流）。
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
	if err := op.APIKeyAccessPlanSet(key.ID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("bind plan: %v", err)
	}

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

	// 单用户例外 1 次：盖住方案（2）与全站默认（10）。开了开关就有自己的窗口。
	enabled, window, requests := true, 1, 1
	if _, err := op.UserPatch(model.UserPatchRequest{
		ID:                        user.ID,
		RequestLimitEnabled:       &enabled,
		RequestLimitWindowMinutes: &window,
		RequestLimitRequests:      &requests,
	}, user.ID, ctx); err != nil {
		t.Fatalf("enable user exception: %v", err)
	}

	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("the user exception allows the first request, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the user exception (1) must beat the plan (2), got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 3 {
		t.Fatalf("downstream = %d, want 3 (2 under the plan + 1 under the user exception)", downstream)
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
	router.POST("/v1/broken", APIKeyAuth(), func(c *gin.Context) { calls++; c.Status(http.StatusInternalServerError) })

	// 两次失败：都放行，但一个成功名额都不占。
	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/broken", key.APIKey); rec.Code != http.StatusInternalServerError {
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

// /api/* 自助接口与 GET /v1/models 不算转发请求：客户端轮询它们不该吃掉用户的请求名额。
func TestRequestLimitSkipsConsoleAndModelListPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "request-limit-paths", "sk-octopus-request-limit-paths", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1})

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
	for i := 0; i < 3; i++ {
		if code := get("/api/v1/apikey/stats"); code != http.StatusOK {
			t.Fatalf("console self-service must not be limited, got %d", code)
		}
		if code := get("/v1/models"); code != http.StatusOK {
			t.Fatalf("model listing must not be limited, got %d", code)
		}
	}

	// 名额是满的 1 次：转发请求第一发进、第二发拒。
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("first relay request must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second relay request must be limited, got %d: %s", rec.Code, rec.Body.String())
	}
	if calls != 7 {
		t.Fatalf("handler calls = %d, want 7 (3 console + 3 model list + 1 admitted relay)", calls)
	}
}
