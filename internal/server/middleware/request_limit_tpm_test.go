package middleware

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// Track 22 用户独立限速 TPM（每分钟 Token 数）中间件与 60s 滑窗回归测试。
const requestLimitTPMTokens = 600

func enableRequestLimitTPM(t *testing.T, ctx context.Context, user model.User, patch model.UserPatchRequest) {
	t.Helper()
	enabled := true
	patch.ID = user.ID
	patch.RequestLimitEnabled = &enabled
	if _, err := op.UserPatch(patch, user.ID, ctx); err != nil {
		t.Fatalf("enable user rate limit: %v", err)
	}
}

func intPtr(value int) *int { return &value }

func requestLimitTPMBucket(userID, planID int) (marks int, tokens int64) {
	requestLimitTokens.mu.Lock()
	defer requestLimitTokens.mu.Unlock()
	entry := requestLimitTokens.buckets[requestLimitCounterKey{userID: userID, planID: planID}]
	if entry == nil {
		return 0, 0
	}
	return len(entry.marks), entry.usedTokens()
}

func requestLimitTPMUserTotal(userID int) (marks int, tokens int64) {
	requestLimitTokens.mu.Lock()
	defer requestLimitTokens.mu.Unlock()
	for key, entry := range requestLimitTokens.buckets {
		if key.userID == userID && entry != nil {
			marks += len(entry.marks)
			tokens += entry.usedTokens()
		}
	}
	return marks, tokens
}

// newRequestLimitTPMRouter 造一个挂 APIKeyAuth 的出口，handler 用请求上下文上报真实用量。
func newRequestLimitTPMRouter(tokens int64, calls *atomic.Int64, seen func(RequestLimitAdmission)) *gin.Engine {
	router := gin.New()
	router.POST("/v1/chat/completions", APIKeyAuth(), func(c *gin.Context) {
		if calls != nil {
			calls.Add(1)
		}
		if seen != nil {
			if admission, ok := RequestLimitAdmissionOf(c); ok {
				seen(admission)
			}
		}
		RequestLimitRecordTokens(c.Request.Context(), tokens)
		c.Status(http.StatusOK)
	})
	return router
}

// TestRequestLimitTPMAdmissionRejectAndSlideOut：两发超 1000 → 第三发 429 不记账，60 秒后滑出重新放行。
func TestRequestLimitTPMAdmissionRejectAndSlideOut(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	base := time.Now()
	now := base
	setRequestLimitClock(t, func() time.Time { return now })

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-tpm", "sk-moxia-rl-tpm", nil)
	// 全站总开关打开（与用户层无关，Track 2）：TPM 只来自用户层，这里不配全站请求数/成功数。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1})
	enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitTPM: intPtr(1000)})

	var calls atomic.Int64
	var planID int
	router := newRequestLimitTPMRouter(requestLimitTPMTokens, &calls, func(a RequestLimitAdmission) { planID = a.PlanID })

	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("request %d must pass while the window holds %d tokens, got %d: %s", i, (i-1)*requestLimitTPMTokens, rec.Code, rec.Body.String())
		}
	}
	if marks, tokens := requestLimitTPMBucket(user.ID, planID); marks != 2 || tokens != 2*requestLimitTPMTokens {
		t.Fatalf("token bucket after two requests = (%d marks, %d tokens), want (2, %d)", marks, tokens, 2*requestLimitTPMTokens)
	}

	rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the third request must be rejected by the 1000-TPM window, got %d: %s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("a TPM-rejected request must never reach the handler, calls=%d", calls.Load())
	}
	body := rec.Body.String()
	if !strings.Contains(body, requestLimitCode) || !strings.Contains(body, "tokens ") {
		t.Fatalf("the 429 must be labeled request_limited and say tokens, got %s", body)
	}
	if !strings.Contains(body, "tokens 1200/1000") {
		t.Fatalf("the 429 must report the real usage against the cap, got %s", body)
	}
	retryAfter := strings.TrimSpace(rec.Header().Get("Retry-After"))
	if retryAfter != "60" {
		t.Fatalf("Retry-After = %q, want 60 (the earliest mark slides out after one window)", retryAfter)
	}
	if !strings.Contains(body, "retry after "+retryAfter+"s") {
		t.Fatalf("body must carry the same retry-after seconds as the header (%q), got %s", retryAfter, body)
	}
	if marks, tokens := requestLimitTPMBucket(user.ID, planID); marks != 2 || tokens != 2*requestLimitTPMTokens {
		t.Fatalf("a rejected request must not record tokens: (%d marks, %d tokens)", marks, tokens)
	}

	now = base.Add(61 * time.Second)
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("after the 60-second window slides out the request must pass again, got %d: %s", rec.Code, rec.Body.String())
	}
	if marks, tokens := requestLimitTPMBucket(user.ID, planID); marks != 1 || tokens != requestLimitTPMTokens {
		t.Fatalf("token bucket after the slide-out = (%d marks, %d tokens), want (1, %d)", marks, tokens, requestLimitTPMTokens)
	}
}

// Retry-After 至少 1 秒：窗口里那一笔差 1 纳秒就滑出时，不能回 0 秒让客户端空转。
func TestRequestLimitTPMRetryAfterIsAtLeastOneSecond(t *testing.T) {
	entry := &requestLimitTokenWindow{marks: []requestLimitTokenMark{{at: 1000, tokens: 10}}}
	if got := entry.retryAfter(1000 + int64(requestLimitTPMWindow) - 1); got != time.Second {
		t.Fatalf("retry after with 1ns left = %v, want 1s", got)
	}
	if got := entry.retryAfter(1000); got != requestLimitTPMWindow {
		t.Fatalf("retry after a fresh mark = %v, want %v", got, requestLimitTPMWindow)
	}
	if got := (&requestLimitTokenWindow{}).retryAfter(1000); got != time.Second {
		t.Fatalf("retry after an empty window = %v, want 1s", got)
	}
}

// 用户隔离 + 方案分桶：别人的 token、别的方案的 token 都不能算进这条窗口。
func TestRequestLimitTPMTokensNeverShareABucket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	base := time.Now()
	now := base
	setRequestLimitClock(t, func() time.Time { return now })

	// 两个普通用户（管理员账号已经叫 admin，这里用各自的名字）。
	mkUser := func(name string) model.User {
		t.Helper()
		user, err := op.UserCreate(model.UserCreateRequest{
			Username: name, Password: "password-" + name, Role: model.UserRoleUser,
			Status: model.UserStatusActive, Balance: 100,
		}, ctx)
		if err != nil {
			t.Fatalf("create user %s: %v", name, err)
		}
		return user
	}
	alice, bob := mkUser("rl-tpm-alice"), mkUser("rl-tpm-bob")
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1})
	for _, user := range []model.User{alice, bob} {
		enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitTPM: intPtr(1000)})
	}
	keyA := createMiddlewareAuthAPIKey(t, ctx, alice, "rl-tpm-a", "sk-moxia-rl-tpm-a", nil)
	keyB := createMiddlewareAuthAPIKey(t, ctx, bob, "rl-tpm-b", "sk-moxia-rl-tpm-b", nil)

	// 方案 A 与方案 B 各是一行绑定；方案桶只认数值 plan ID（报告 R10）。
	planA := model.AccessPlan{Slug: "tpm-a", DisplayName: "TPM A", Enabled: true, IsDefault: true}
	if err := op.AccessPlanCreate(&planA, ctx); err != nil {
		t.Fatalf("create plan A: %v", err)
	}
	planB := model.AccessPlan{Slug: "tpm-b", DisplayName: "TPM B", Enabled: true}
	if err := op.AccessPlanCreate(&planB, ctx); err != nil {
		t.Fatalf("create plan B: %v", err)
	}
	bindRequestLimitPlan(t, ctx, alice, []model.APIKey{keyA}, []int{planA.ID, planB.ID}, planA.ID)

	aliceRouter := newRequestLimitTPMRouter(requestLimitTPMTokens, nil, nil)
	// Alice 在方案 A 上先烧掉 1200（两发 × 600），方案 A 的窗口进入超限。
	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequestWithPlan(t, aliceRouter, "/v1/chat/completions", keyA.APIKey, planA.Slug); rec.Code != http.StatusOK {
			t.Fatalf("alice request %d on plan A must pass, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := performRequestLimitRequestWithPlan(t, aliceRouter, "/v1/chat/completions", keyA.APIKey, planA.Slug); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("alice's plan A bucket is full and must reject, got %d: %s", rec.Code, rec.Body.String())
	}
	// 同一个人的另一个方案：另一条窗口，照样放行。
	if rec := performRequestLimitRequestWithPlan(t, aliceRouter, "/v1/chat/completions", keyA.APIKey, planB.Slug); rec.Code != http.StatusOK {
		t.Fatalf("alice's plan B is a different bucket and must still admit, got %d: %s", rec.Code, rec.Body.String())
	}
	if marks, tokens := requestLimitTPMBucket(alice.ID, planB.ID); marks != 1 || tokens != requestLimitTPMTokens {
		t.Fatalf("plan B bucket = (%d marks, %d tokens), want (1, %d)", marks, tokens, requestLimitTPMTokens)
	}
	// 另一个人：Alice 桶已满，Bob 在站点默认档（planA）自己的桶仍可正常放行两发（2×600=1200），第三发才撞自己的 1000 TPM 上限。
	bobRouter := newRequestLimitTPMRouter(requestLimitTPMTokens, nil, nil)
	for i := 1; i <= 2; i++ {
		if rec := performRequestLimitRequest(t, bobRouter, "/v1/chat/completions", keyB.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("bob request %d must pass on his own window, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := performRequestLimitRequest(t, bobRouter, "/v1/chat/completions", keyB.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("bob's 3rd request must hit his own 1000-TPM cap, got %d: %s", rec.Code, rec.Body.String())
	}
	if marks, tokens := requestLimitTPMBucket(bob.ID, planA.ID); marks != 2 || tokens != 2*requestLimitTPMTokens {
		t.Fatalf("bob's bucket = (%d marks, %d tokens), want (2, %d)", marks, tokens, 2*requestLimitTPMTokens)
	}
	if marks, _ := requestLimitTPMBucket(alice.ID, planA.ID); marks != 2 {
		t.Fatalf("alice's plan A bucket = %d marks, want 2 (bob's traffic must not land in it)", marks)
	}
}

// 只配 TPM（RPM/成功数 0、周期 0）：不能被 unlimited 跳过，默认 1 分钟且无 slot 也必须记账。
func TestRequestLimitTPMOnlyIsNotBypassed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	base := time.Now()
	now := base
	setRequestLimitClock(t, func() time.Time { return now })

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-tpm-only", "sk-moxia-rl-tpm-only", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1})
	// 周期故意留空（0）= 界面上的「周期没填」：运行时按 1 分钟。
	enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitTPM: intPtr(500)})

	var admissions []RequestLimitAdmission
	router := newRequestLimitTPMRouter(requestLimitTPMTokens, nil, func(admission RequestLimitAdmission) {
		admissions = append(admissions, admission)
	})

	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("a TPM-only layer must admit the first request, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(admissions) != 1 {
		t.Fatalf("admissions = %d, want 1 (the gate ran; it was not skipped by the unlimited fast path)", len(admissions))
	}
	// TPM-only：RPM / 成功数都是 0，周期默认 1 分钟，TPM 原样带进准入结果。
	if got := admissions[0]; got.MaxTPM != 500 || got.MaxRequests != 0 || got.MaxSuccess != 0 || got.WindowMinutes != 1 {
		t.Fatalf("TPM-only admission = %+v, want {MaxTPM:500 MaxRequests:0 MaxSuccess:0 WindowMinutes:1}", got)
	}
	if marks, tokens := requestLimitTPMBucket(user.ID, admissions[0].PlanID); marks != 1 || tokens != requestLimitTPMTokens {
		t.Fatalf("TPM-only request must record its tokens without a success slot: (%d marks, %d tokens)", marks, tokens)
	}
	rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "tokens 600/500") {
		t.Fatalf("the second TPM-only request must be 429 with tokens 600/500, got %d: %s", rec.Code, rec.Body.String())
	}
}

// 关掉就不生效：用户层关着时 TPM 一分钱都不算；用户层开着时与全站总开关无关（Track 2）。
func TestRequestLimitTPMIsOffUnlessTheLayerIsOn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	base := time.Now()
	now := base
	setRequestLimitClock(t, func() time.Time { return now })

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-tpm-off", "sk-moxia-rl-tpm-off", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1})
	// 只写 TPM、开关不打开：这一层没启用（TPM 已经在库里，但不能生效）。
	if _, err := op.UserPatch(model.UserPatchRequest{ID: user.ID, RequestLimitTPM: intPtr(1)}, user.ID, ctx); err != nil {
		t.Fatalf("set tpm only: %v", err)
	}

	var calls atomic.Int64
	var admissions atomic.Int64
	router := newRequestLimitTPMRouter(requestLimitTPMTokens, &calls, func(RequestLimitAdmission) { admissions.Add(1) })
	for i := 1; i <= 3; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("request %d must pass while the user layer is off, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if marks, tokens := requestLimitTPMUserTotal(user.ID); marks != 0 || tokens != 0 {
		t.Fatalf("a disabled user layer must not record tokens, got (%d marks, %d tokens)", marks, tokens)
	}
	if admissions.Load() != 0 {
		t.Fatalf("admissions = %d, want 0 (the layer is off)", admissions.Load())
	}

	// 用户层打开之后开始生效：第一发就撞上 1 token 的上限窗口（先记一笔 600）。
	enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitTPM: intPtr(1)})
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("the first request after enabling must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("once the user layer is on, the 1-TPM window must reject, got %d: %s", rec.Code, rec.Body.String())
	}
	// 全站总开关关掉：用户层已经开着，TPM 照旧生效（Track 2：总开关只管方案覆盖与全站默认）。
	ResetRequestLimits()
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: false, WindowMinutes: 1})
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("with the site-wide switch off the user's own TPM must still admit the first request, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("with the site-wide switch off the user's own 1-TPM window must still reject, got %d: %s", rec.Code, rec.Body.String())
	}
	if marks, tokens := requestLimitTPMUserTotal(user.ID); marks != 1 || tokens != requestLimitTPMTokens {
		t.Fatalf("the site-wide switch must not stop the user layer's accounting, got (%d marks, %d tokens)", marks, tokens)
	}
}

// ResetRequestLimits 一并清空 token 表（重启清零、测试防串味的同一个动作）。
func TestRequestLimitTPMResetClearsTokenWindows(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	base := time.Now()
	now := base
	setRequestLimitClock(t, func() time.Time { return now })

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-tpm-reset", "sk-moxia-rl-tpm-reset", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1})
	enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitTPM: intPtr(500)})

	router := newRequestLimitTPMRouter(requestLimitTPMTokens, nil, nil)
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("first request = %d, want 200", rec.Code)
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the 500-TPM window must be full, got %d: %s", rec.Code, rec.Body.String())
	}

	ResetRequestLimits()
	if marks, tokens := requestLimitTPMUserTotal(user.ID); marks != 0 || tokens != 0 {
		t.Fatalf("ResetRequestLimits must clear the token table, got (%d marks, %d tokens)", marks, tokens)
	}
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("after a reset the window must be empty again, got %d: %s", rec.Code, rec.Body.String())
	}
}

// 没有本次限速上下文 / 非正数 token：RequestLimitRecordTokens 必须是空操作（不 panic、不记账）。
func TestRequestLimitRecordTokensWithoutALimitContextIsANoOp(t *testing.T) {
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	user := createMiddlewareAuthUser(t, setupMiddlewareAuthDB(t))
	requestLimitTokens.record(requestLimitCounterKey{userID: user.ID}, requestLimitTPMTokens)

	RequestLimitRecordTokens(context.Background(), requestLimitTPMTokens)
	RequestLimitRecordTokens(context.Background(), 0)
	RequestLimitRecordTokens(nil, requestLimitTPMTokens) //nolint:staticcheck // 显式钉住 nil ctx 不 panic
	if marks, tokens := requestLimitTPMBucket(user.ID, 0); marks != 1 || tokens != requestLimitTPMTokens {
		t.Fatalf("a call without a limit context must not touch any bucket, got (%d marks, %d tokens)", marks, tokens)
	}
}

// 并发安全：并发 10 发记账不丢不重；打满 5 笔后并发请求全部 429 且不记账。
func TestRequestLimitTPMIsConcurrencySafe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	base := time.Now()
	now := base
	setRequestLimitClock(t, func() time.Time { return now })

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-tpm-race", "sk-moxia-rl-tpm-race", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1})
	enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitTPM: intPtr(100 * requestLimitTPMTokens)})
	var planID atomic.Int64
	router := newRequestLimitTPMRouter(requestLimitTPMTokens, nil, func(a RequestLimitAdmission) { planID.Store(int64(a.PlanID)) })

	const concurrent = 10
	var wg sync.WaitGroup
	codes := make([]int, concurrent)
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			codes[index] = performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey).Code
		}(i)
	}
	wg.Wait()
	for _, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("concurrent statuses = %v, want all 200 (limit is wide enough)", codes)
		}
	}
	if marks, tokens := requestLimitTPMBucket(user.ID, int(planID.Load())); marks != concurrent || tokens != int64(concurrent)*requestLimitTPMTokens {
		t.Fatalf("after %d concurrent requests = (%d marks, %d tokens), want (%d, %d): no lost, duplicated or torn records",
			concurrent, marks, tokens, concurrent, int64(concurrent)*requestLimitTPMTokens)
	}

	ResetRequestLimits()
	enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitTPM: intPtr(5 * requestLimitTPMTokens)})
	for i := 0; i < 5; i++ {
		if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("priming request %d = %d, want 200: %s", i+1, rec.Code, rec.Body.String())
		}
	}
	rejected := make([]int, concurrent)
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			rejected[index] = performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey).Code
		}(i)
	}
	wg.Wait()
	for _, code := range rejected {
		if code != http.StatusTooManyRequests {
			t.Fatalf("concurrent statuses over a full window = %v, want all 429", rejected)
		}
	}
	if marks, tokens := requestLimitTPMBucket(user.ID, int(planID.Load())); marks != 5 || tokens != 5*requestLimitTPMTokens {
		t.Fatalf("a rejected request must not record: (%d marks, %d tokens), want (5, %d)", marks, tokens, 5*requestLimitTPMTokens)
	}
}

// 429 的 Retry-After 头与 body 必须是同值整数秒且 ≥ 1。
func TestRequestLimitTPMRetryAfterHeaderIsWholeSeconds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	base := time.Now()
	now := base
	setRequestLimitClock(t, func() time.Time { return now })

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-tpm-retry", "sk-moxia-rl-tpm-retry", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1})
	enableRequestLimitTPM(t, ctx, user, model.UserPatchRequest{RequestLimitTPM: intPtr(1)})

	router := newRequestLimitTPMRouter(requestLimitTPMTokens, nil, nil)
	if rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey); rec.Code != http.StatusOK {
		t.Fatalf("first request = %d, want 200", rec.Code)
	}
	// 差 500 毫秒就滑出：向上取整到 1 秒，不会回 0。
	now = base.Add(requestLimitTPMWindow - 500*time.Millisecond)
	rec := performRequestLimitRequest(t, router, "/v1/chat/completions", key.APIKey)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("still inside the window: got %d, want 429: %s", rec.Code, rec.Body.String())
	}
	header := strings.TrimSpace(rec.Header().Get("Retry-After"))
	seconds, err := strconv.Atoi(header)
	if err != nil || seconds < 1 {
		t.Fatalf("Retry-After = %q, want a positive integer number of seconds", header)
	}
	if !strings.Contains(rec.Body.String(), "retry after "+strconv.Itoa(seconds)+"s") {
		t.Fatalf("body must carry the same seconds as the header (%d), got %s", seconds, rec.Body.String())
	}
}

// 旧形态兼容：仅配 RPM/TPM 时周期 0 读作 1 分钟；只配成功数的旧形态仍回退全站周期与既有校验。
func TestRequestLimitUserWindowKeepsLegacyFallback(t *testing.T) {
	legacy := userRequestLimitLayer(model.User{RequestLimitEnabled: true, RequestLimitSuccess: 3}, 5)
	if legacy.windowMinutes != 5 || legacy.maxSuccess != 3 || legacy.maxTPM != 0 {
		t.Fatalf("success-only legacy shape = %+v, want the site default window 5", legacy)
	}
	explicit := userRequestLimitLayer(model.User{RequestLimitEnabled: true, RequestLimitWindowMinutes: 3, RequestLimitSuccess: 3}, 5)
	if explicit.windowMinutes != 3 {
		t.Fatalf("an explicit window must never be overwritten, got %d", explicit.windowMinutes)
	}
	for _, owner := range []model.User{
		{RequestLimitEnabled: true, RequestLimitRequests: 2},
		{RequestLimitEnabled: true, RequestLimitTPM: 900},
	} {
		if got := userRequestLimitLayer(owner, 5); got.windowMinutes != 1 {
			t.Fatalf("RPM/TPM shape %+v must default to 1 minute, got %d", owner, got.windowMinutes)
		}
	}

	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	user := createMiddlewareAuthUser(t, ctx)
	on, zero, success, requests := true, 0, 3, 5
	if _, err := op.UserPatch(model.UserPatchRequest{
		ID: user.ID, RequestLimitEnabled: &on, RequestLimitWindowMinutes: &zero, RequestLimitSuccess: &success,
	}, user.ID, ctx); err == nil {
		t.Fatal("enabled + window 0 + only success must still be rejected (legacy validation)")
	}
	if _, err := op.UserPatch(model.UserPatchRequest{
		ID: user.ID, RequestLimitEnabled: &on, RequestLimitWindowMinutes: &zero, RequestLimitRequests: &requests,
	}, user.ID, ctx); err != nil {
		t.Fatalf("enabled + window 0 + RPM must be accepted: %v", err)
	}
}
