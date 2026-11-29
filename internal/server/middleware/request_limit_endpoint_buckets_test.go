package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
)

// 报告 H3 的行为截图：限速桶必须是这条端点**实际用的**方案。
//
// 改动前的口径是「除 /api/* 和模型元数据外一律读方案头 + AccessPlanSelect」，可那些
// 端点里有一半根本不按方案处理请求：
//   - 批量图片提交走 batchimage.SelectChannel（全局渠道），方案头对它没有语义；
//   - 统一任务查询 / 批量图片查询按任务归属读库，也没有方案；
//   - 普通 relay 的方案解析失败时，下游本来会回自己的 403/400，可限速层先把这次请求
//     按「无方案」桶记了一笔，无方案桶满时 429 就把那个权限错误顶掉了。
//
// 所以三类路由各有自己的桶与方案头口径：选档（普通推理）、固定无方案（批量提交 / 任务查询）。
// 选档路由还要求「授权、计数、实际处理共用一次解析结果」，见
// TestRequestLimitPlanEndpointsShareOneResolutionWithTheHandler。

// requestLimitRouteTestRouter 造一个最小出口：给定方法与路径挂 APIKeyAuth，命中 handler 就计数。
func requestLimitRouteTestRouter(method, path string, downstream *int, observe func(*gin.Context)) *gin.Engine {
	router := gin.New()
	router.Handle(method, path, APIKeyAuth(), func(c *gin.Context) {
		*downstream = *downstream + 1
		if observe != nil {
			observe(c)
		}
		c.Status(http.StatusOK)
	})
	return router
}

// performRequestLimitRouteRequest 发一发：路径带参数时（:id）用替换后的真实路径。
func performRequestLimitRouteRequest(t *testing.T, router *gin.Engine, method, path, secret, plan string) *httptest.ResponseRecorder {
	t.Helper()
	payload := ""
	if method == http.MethodPost {
		payload = `{"model":"m","prompt":"a cat","items":[{"prompt":"a cat"}]}`
	}
	req := httptest.NewRequest(method, path, strings.NewReader(payload))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	if plan != "" {
		req.Header.Set("X-Octopus-Plan", plan)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// 路由分类的本体：写错一条就等于把某个入口的额度记进别人的桶里，所以逐条钉住。
func TestRequestLimitRouteSemanticsClassification(t *testing.T) {
	cases := []struct {
		method string
		path   string
		want   requestLimitRouteSemantics
	}{
		// 选档：这些入口自己按方案选路（relay.selectRouteGroup）。
		{http.MethodPost, "/v1/chat/completions", requestLimitRoutePlan},
		{http.MethodPost, "/chat/completions", requestLimitRoutePlan},
		{http.MethodPost, "/v1/responses", requestLimitRoutePlan},
		{http.MethodPost, "/backend-api/codex/responses", requestLimitRoutePlan},
		{http.MethodPost, "/v1/messages", requestLimitRoutePlan},
		{http.MethodPost, "/v1/embeddings", requestLimitRoutePlan},
		{http.MethodPost, "/v1/completions", requestLimitRoutePlan},
		{http.MethodPost, "/v1/audio/speech", requestLimitRoutePlan},
		{http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", requestLimitRoutePlan},
		{http.MethodPost, "/v1/images/generations", requestLimitRoutePlan},
		{http.MethodPost, "/v1/images/generations/async", requestLimitRoutePlan},
		{http.MethodPost, "/v1/videos/generations", requestLimitRoutePlan},
		{http.MethodPost, "/v1/tasks/video", requestLimitRoutePlan},
		{http.MethodPost, "/v1/video/generations", requestLimitRoutePlan},
		{http.MethodPost, "/mj/submit/imagine", requestLimitRoutePlan},
		{http.MethodGet, "/v1/realtime", requestLimitRoutePlan},

		// 无方案：清单/自助接口（报告 R9）。
		{http.MethodGet, "/v1/models", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/models/gpt-4o", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1beta/models", requestLimitRouteNoPlan},
		{http.MethodGet, "/api/v1/apikey/stats", requestLimitRouteNoPlan},
		{http.MethodPost, "/api/v1/apikey/create", requestLimitRouteNoPlan},

		// 无方案：任务查询（按任务归属读库 / 向任务所属渠道问状态）。
		{http.MethodGet, "/v1/tasks", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/tasks/task_abc", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/videos/generations/vid_1", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/videos/vid_1/content", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/video/generations/vid_1", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/images/tasks/img_1", requestLimitRouteNoPlan},
		{http.MethodGet, "/mj/task/mj_1/fetch", requestLimitRouteNoPlan},
		{http.MethodPost, "/mj/task/list-by-condition", requestLimitRouteNoPlan},

		// 无方案：批量图片整族（含提交，见文件头的选择理由）。
		{http.MethodPost, "/v1/images/batches", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/images/batches", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/images/batches/models", requestLimitRouteNoPlan},
		{http.MethodGet, "/v1/images/batches/imgbatch_1", requestLimitRouteNoPlan},
		{http.MethodPost, "/v1/images/batches/imgbatch_1/cancel", requestLimitRouteNoPlan},

		// 无方案：本地 tiktoken 估算，一次上游都不打。
		{http.MethodPost, "/v1/messages/count_tokens", requestLimitRouteNoPlan},
	}
	for _, tc := range cases {
		if got := requestLimitRouteSemanticsFor(tc.method, tc.path); got != tc.want {
			want := "no-plan"
			if tc.want == requestLimitRoutePlan {
				want = "plan"
			}
			gotLabel := "no-plan"
			if got == requestLimitRoutePlan {
				gotLabel = "plan"
			}
			t.Errorf("%s %s: semantics = %s, want %s", tc.method, tc.path, gotLabel, want)
		}
	}
}

// 批量提交与统一任务查询共用一个固定「无方案」桶：方案头对它们没有语义，也不能凭方案头
// 挪进方案桶（那正是报告 H3 说的「限速算的方案不是端点用的方案」）。
func TestRequestLimitBatchSubmitAndTaskQueryUseTheNoPlanBucket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-h3-noplan", "sk-octopus-rl-h3-noplan", nil)
	// 无方案桶（全站默认）只有 1 个名额；方案桶 5 个。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1})
	plan := model.AccessPlan{Slug: "h3-plan", DisplayName: "H3", Enabled: true, IsDefault: true, RequestLimitRequests: 5}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	taskQueries, batchSubmits, relayRequests := 0, 0, 0
	taskRouter := requestLimitRouteTestRouter(http.MethodGet, "/v1/tasks/:key", &taskQueries, nil)
	batchRouter := requestLimitRouteTestRouter(http.MethodPost, "/v1/images/batches", &batchSubmits, nil)
	relayRouter := requestLimitRouteTestRouter(http.MethodPost, "/v1/chat/completions", &relayRequests, nil)

	// 第一发：统一任务查询吃掉「无方案」桶的唯一名额（带方案头也一样——查询不选档）。
	if rec := performRequestLimitRouteRequest(t, taskRouter, http.MethodGet, "/v1/tasks/task_1", key.APIKey, plan.Slug); rec.Code != http.StatusOK {
		t.Fatalf("the first task query must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	// 第二发：批量提交同样落在「无方案」桶 → 429，且 handler 一次都没跑（没有建任务）。
	rec := performRequestLimitRouteRequest(t, batchRouter, http.MethodPost, "/v1/images/batches", key.APIKey, plan.Slug)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("batch submit shares the no-plan bucket and must be limited here, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no plan") {
		t.Fatalf("the 429 must name the no-plan bucket, got %s", rec.Body.String())
	}
	if batchSubmits != 0 {
		t.Fatalf("a limited batch submit must never reach the handler (it would create a job), calls = %d", batchSubmits)
	}
	if taskQueries != 1 {
		t.Fatalf("task queries = %d, want 1", taskQueries)
	}

	// 方案桶一个名额都没被这两类吃掉：普通推理的 5 个名额还在。
	for i := 1; i <= 5; i++ {
		if rec := performRequestLimitRouteRequest(t, relayRouter, http.MethodPost, "/v1/chat/completions", key.APIKey, ""); rec.Code != http.StatusOK {
			t.Fatalf("relay request %d must pass under the plan bucket (5), got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := performRequestLimitRouteRequest(t, relayRouter, http.MethodPost, "/v1/chat/completions", key.APIKey, ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth relay request must be limited by the plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
	if relayRequests != 5 {
		t.Fatalf("relay handler calls = %d, want 5", relayRequests)
	}
}

// 报告 H3 合并条件 2：选档端点的授权、计数、实际处理共用**同一次**解析结果。
//
// handler 里读得到的那份解析（relay 选路要用的那份）必须就是限速层记桶用的那个方案，
// 否则「限速按 A 方案、请求按 B 方案发」会同时骗过两边。
func TestRequestLimitPlanEndpointsShareOneResolutionWithTheHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-h3-shared", "sk-octopus-rl-h3-shared", nil)
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 10})
	plan := model.AccessPlan{Slug: "h3-shared", DisplayName: "Shared", Enabled: true, IsDefault: true}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	var (
		downstream      int
		resolvedPlanID  int
		resolutionError error
		sawResolution   bool
		admissionPlanID = -1
	)
	router := requestLimitRouteTestRouter(http.MethodPost, "/v1/chat/completions", &downstream, func(c *gin.Context) {
		resolution, ok := AccessPlanResolutionOf(c)
		sawResolution = ok
		resolutionError = resolution.Err
		if resolution.Plan != nil {
			resolvedPlanID = resolution.Plan.ID
		}
		if admission, ok := RequestLimitAdmissionOf(c); ok {
			admissionPlanID = admission.PlanID
		}
	})

	if rec := performRequestLimitRouteRequest(t, router, http.MethodPost, "/v1/chat/completions", key.APIKey, ""); rec.Code != http.StatusOK {
		t.Fatalf("the relay request must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	if downstream != 1 {
		t.Fatalf("handler calls = %d, want 1", downstream)
	}
	if !sawResolution {
		t.Fatal("a plan-mode endpoint must hand its one plan resolution to the handler (relay reuses it)")
	}
	if resolutionError != nil {
		t.Fatalf("resolution error = %v, want nil", resolutionError)
	}
	if resolvedPlanID != plan.ID {
		t.Fatalf("the handler must see plan %d (the one the limiter used), got %d", plan.ID, resolvedPlanID)
	}
	if admissionPlanID != plan.ID {
		t.Fatalf("the counted bucket = plan %d, want %d (counting and processing must agree)", admissionPlanID, plan.ID)
	}
}

// ---- 返工（Fusion 预审 H3）：MJ 绑定原任务的后续动作固定落无方案桶 ----

// 分类本体：哪一次 MJ 提交是「绑定原任务的后续动作」。钉错了就是把一次**不重新选档**的
// 提交记进方案桶（甚至因为方案解析失败而完全不计数），所以逐条列出来。
func TestRequestLimitMidjourneyBoundSubmitClassification(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name string
		path string
		body string
		want bool
	}{
		// 这些模式必须带 taskId（relay 会 400 拒绝缺 taskId 的请求）：只看路径就能定。
		{"change", "/mj/submit/change", `{"taskId":"origin-1","action":"UPSCALE","index":1}`, true},
		{"simple-change", "/mj/submit/simple-change", `{"content":"origin-1 U1"}`, true},
		{"modal", "/mj/submit/modal", `{"taskId":"origin-1","prompt":"x"}`, true},
		{"action", "/mj/submit/action", `{"taskId":"origin-1","customId":"MJ::JOB::upsample::1::x"}`, true},

		// video 有没有 taskId 是两条不同分支：带的钉回原任务，不带的真选档。
		{"video with task", "/mj/submit/video", `{"taskId":"origin-1","prompt":"move"}`, true},
		{"video without task", "/mj/submit/video", `{"prompt":"move"}`, false},
		{"video with empty task", "/mj/submit/video", `{"taskId":"  ","prompt":"move"}`, false},

		// 其余提交都自己按模型选档。
		{"imagine", "/mj/submit/imagine", `{"prompt":"a cat"}`, false},
		{"describe", "/mj/submit/describe", `{"prompt":"a cat"}`, false},
		{"blend", "/mj/submit/blend", `{"prompt":["a","b"]}`, false},
		{"upload", "/mj/submit/upload-discord-images", `{"base64Array":["data:image/png;base64,AA"]}`, false},
		{"swap-face", "/mj/insight-face/swap", `{"sourceBase64":"AA"}`, false},

		// /v1/tasks 的 MJ 提交是同一个处理器、同一条链：mode 从查询串来（缺省 imagine）。
		{"tasks mj default", "/v1/tasks/midjourney", `{"prompt":"a cat"}`, false},
		{"tasks mj change", "/v1/tasks/midjourney?mode=change", `{"taskId":"origin-1","action":"UPSCALE","index":1}`, true},
		{"tasks mj video", "/v1/tasks/mj?mode=video", `{"taskId":"origin-1","prompt":"move"}`, true},
		{"tasks mj video free", "/v1/tasks/mj?mode=video", `{"prompt":"move"}`, false},
		// 统一任务入口里的非 MJ 提交（视频/图片）仍然真选档。
		{"tasks video", "/v1/tasks/video", `{"taskId":"origin-1"}`, false},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		if got := requestLimitMidjourneyBoundSubmit(c); got != tc.want {
			t.Errorf("%s (%s %s): bound = %v, want %v", tc.name, http.MethodPost, tc.path, got, tc.want)
		}
		// 只读判定：请求体必须一个字节不少地留给下游（video 分支要读 body 才能定桶）。
		replayed, err := io.ReadAll(c.Request.Body)
		if err != nil {
			t.Fatalf("%s: read replayed body: %v", tc.name, err)
		}
		if string(replayed) != tc.body {
			t.Fatalf("%s: the limiter must hand the request body back untouched, got %q want %q", tc.name, string(replayed), tc.body)
		}
		if err := c.Request.Body.Close(); err != nil {
			t.Fatalf("%s: close body: %v", tc.name, err)
		}
	}
}

// 行为口径：绑定原任务的后续动作**不写方案头也照样计**，写错方案头也不许溜过去 ——
// 无方案桶满了就 429，handler 一次都不跑（relay 那边就是「零上游调用、零新任务登记」）。
func TestRequestLimitMidjourneyBoundSubmitUsesTheNoPlanBucket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := createMiddlewareAuthAPIKey(t, ctx, user, "rl-h3-mj-bound", "sk-octopus-rl-h3-mj-bound", nil)
	// 无方案桶 1 个名额；方案桶 5 个。
	setRequestLimitSetting(t, model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1})
	plan := model.AccessPlan{Slug: "h3-mj-bound", DisplayName: "MJ bound", Enabled: true, IsDefault: true, RequestLimitRequests: 5}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	bindRequestLimitPlan(t, ctx, user, []model.APIKey{key}, []int{plan.ID}, plan.ID)

	var (
		boundSubmits  int
		admissionPlan = -1
	)
	boundRouter := requestLimitRouteTestRouter(http.MethodPost, "/mj/submit/change", &boundSubmits, func(c *gin.Context) {
		if admission, ok := RequestLimitAdmissionOf(c); ok {
			admissionPlan = admission.PlanID
		}
	})
	relayRequests := 0
	relayRouter := requestLimitRouteTestRouter(http.MethodPost, "/v1/chat/completions", &relayRequests, nil)

	// 第一发：绑定原任务的后续动作带**合法**方案头也落无方案桶（它压根不按方案选路）。
	if rec := performRequestLimitRouteRequest(t, boundRouter, http.MethodPost, "/mj/submit/change", key.APIKey, plan.Slug); rec.Code != http.StatusOK {
		t.Fatalf("the first bound submit must pass under the no-plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
	if admissionPlan != 0 {
		t.Fatalf("a bound follow-up must be counted in the no-plan bucket (plan 0), got %d", admissionPlan)
	}

	// 第二发：无方案桶满了 + 方案头写错 —— 老缺陷在这里既不计桶又照发上游；现在必须 429。
	rec := performRequestLimitRouteRequest(t, boundRouter, http.MethodPost, "/mj/submit/change", key.APIKey, "no-such-plan")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a bound follow-up with an unresolvable plan header must still be rate limited, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no plan") {
		t.Fatalf("the 429 must name the no-plan bucket, got %s", rec.Body.String())
	}
	if boundSubmits != 1 {
		t.Fatalf("a limited bound submit must never reach the handler (that would send upstream and register a task), calls = %d", boundSubmits)
	}

	// 方案桶一个名额都没被它吃掉：普通推理的 5 个名额都还在。
	for i := 1; i <= 5; i++ {
		if rec := performRequestLimitRouteRequest(t, relayRouter, http.MethodPost, "/v1/chat/completions", key.APIKey, ""); rec.Code != http.StatusOK {
			t.Fatalf("relay request %d must pass under the plan bucket (5), got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := performRequestLimitRouteRequest(t, relayRouter, http.MethodPost, "/v1/chat/completions", key.APIKey, ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth relay request must be limited by the plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
	if relayRequests != 5 {
		t.Fatalf("relay handler calls = %d, want 5", relayRequests)
	}
}
