package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// 报告 H3 的端到端覆盖：每个入口的桶、方案头处理，以及「被拒时上游零调用」。
//
//   - 普通推理：方案解析失败时沿用 relay 自己的 403（selectRouteGroup 的拒绝语义），
//     绝不被限速层换成 429 —— 哪怕「无方案」桶已经满了（合并条件 5）；
//   - 统一任务查询：按任务归属读库，固定落无方案桶，方案头对它没有语义；
//   - 方案桶不被这些无选档入口吃掉，反之亦然。

// seedRequestLimitPlan 建一个带请求数覆盖的方案，并绑到用户名下和这把 Key 上。
func seedRequestLimitPlan(t *testing.T, ctx context.Context, userID, keyID int, slug string, maxRequests int) dbmodel.AccessPlan {
	t.Helper()
	plan := dbmodel.AccessPlan{
		Slug:                 slug,
		DisplayName:          slug,
		Enabled:              true,
		IsDefault:            true,
		RequestLimitRequests: maxRequests,
	}
	if err := op.AccessPlanCreate(&plan, ctx); err != nil {
		t.Fatalf("create plan %s: %v", slug, err)
	}
	// 先挂到用户名下，再绑 Key：APIKeyAccessPlanSet 会校验这把 Key 的 owner 能不能用这些方案。
	if err := op.UserAccessPlanSet(userID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("bind plan to user: %v", err)
	}
	if err := op.APIKeyAccessPlanSet(keyID, []int{plan.ID}, plan.ID, ctx); err != nil {
		t.Fatalf("bind plan to key: %v", err)
	}
	return plan
}

// bindPlanRouteChannel 把「档 → 模型 → 渠道」写成方案的显式成员与目标行（同一个写事务）。
//
// 用户档位隔离上线后，Key 显式持有的档只在自己的成员渠道里选路：夹具不声明成员，请求会按
// 「档内没有这个模型」404。本文件的用例考的是计数桶与「被拒时上游零调用」，不是选路本身，
// 所以夹具照新口径显式勾选 —— 断言一个都不改。
func bindPlanRouteChannel(t *testing.T, ctx context.Context, plan dbmodel.AccessPlan, requestModel string, channelID int) {
	t.Helper()
	if _, err := op.AccessPlanUpdateRouteTargets(plan.ID, []dbmodel.AccessRouteTarget{{
		AccessPlanID:  plan.ID,
		RequestModel:  requestModel,
		ChannelID:     channelID,
		UpstreamModel: requestModel,
		Priority:      1,
		Weight:        1,
		Enabled:       true,
	}}, ctx); err != nil {
		t.Fatalf("bind plan %q route %q to channel %d: %v", plan.Slug, requestModel, channelID, err)
	}
}

// requestLimitEndpointRouter 挂 APIKeyAuth 的最小 engine：统一任务查询 + 普通推理。
func requestLimitEndpointRouter(taskQueries, chatCalls *int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	v1 := router.Group("/v1")
	v1.Use(middleware.APIKeyAuth())
	v1.GET("/tasks", func(c *gin.Context) {
		*taskQueries = *taskQueries + 1
		TaskListHandler(c)
	})
	v1.GET("/tasks/:key", func(c *gin.Context) {
		*taskQueries = *taskQueries + 1
		TaskGetHandler(c)
	})
	v1.POST("/chat/completions", func(c *gin.Context) {
		*chatCalls = *chatCalls + 1
		Handler(inbound.InboundTypeOpenAIChat, c)
	})
	return router
}

func doRequestLimitEndpoint(t *testing.T, router *gin.Engine, method, path, secret, plan, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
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

// 合并条件 5：无方案桶已经满了，写错方案头的推理请求也必须拿到 relay 自己的 403，
// 不能先被限速层换成 429（那会把「这把 Key 用不了这个方案」说成「你被限速了」）。
func TestRequestLimitBadPlanHeaderKeepsTheRelayRejection(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)

	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-rl-h3-bad-plan")
	// 无方案桶（全站默认）1 个名额；方案桶 5 个。
	setRequestLimitGate(t, 1)
	plan := seedRequestLimitPlan(t, ctx, user.ID, key.ID, "rl-h3-bad-plan-plan", 5)

	chatUpstream := newGateUpstream(t, http.StatusOK, 0)
	chatChannel := createPathTestChannel(t, ctx, "rl-h3-bad-plan-chat", outbound.OutboundTypeOpenAIChat, chatUpstream.URL, requestLimitChatModel, nil)
	bindPlanRouteChannel(t, ctx, plan, requestLimitChatModel, chatChannel.ID)

	taskQueries, chatCalls := 0, 0
	router := requestLimitEndpointRouter(&taskQueries, &chatCalls)

	// 先把「无方案」桶占满：一次统一任务列表（无方案桶 1 个名额）。
	if rec := doRequestLimitEndpoint(t, router, http.MethodGet, "/v1/tasks", key.APIKey, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("the first task listing must pass, got %d: %s", rec.Code, rec.Body.String())
	}

	chatBody := `{"model":"` + requestLimitChatModel + `","messages":[{"role":"user","content":"ping"}]}`
	// 两发都写错方案头：都必须拿到 relay 选路的 403（不是 429），且一次上游都没打。
	for i := 1; i <= 2; i++ {
		rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/v1/chat/completions", key.APIKey, "no-such-plan", chatBody)
		if rec.Code == http.StatusTooManyRequests {
			t.Fatalf("an unresolvable plan header must never be answered with 429 (that eats the endpoint's own rejection), request %d body %s", i, rec.Body.String())
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("request %d must get the relay's plan rejection (403), got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if hits := chatUpstream.hitCount(); hits != 0 {
		t.Fatalf("a rejected plan selection must not reach any upstream, hits = %d", hits)
	}
	if chatCalls != 2 {
		t.Fatalf("the handler must run (and reject) %d times, got %d", 2, chatCalls)
	}

	// 正常请求照旧走方案桶（5 个名额都还在）：被解析失败吃掉的一发都不该记在方案桶或无方案桶里。
	for i := 1; i <= 5; i++ {
		if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/v1/chat/completions", key.APIKey, "", chatBody); rec.Code != http.StatusOK {
			t.Fatalf("relay request %d must pass under the plan bucket (5), got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/v1/chat/completions", key.APIKey, "", chatBody); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth relay request must be limited by the plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
	if hits := chatUpstream.hitCount(); hits != 5 {
		t.Fatalf("upstream hits = %d, want 5 (one per admitted request)", hits)
	}
}

// 统一任务查询（GET /v1/tasks/:key）按任务归属查，固定落「无方案」桶：
// 它吃的是全站默认那份名额，方案头对它没有语义，也不占任何方案桶。
func TestRequestLimitUnifiedTaskQueryUsesTheNoPlanBucket(t *testing.T) {
	ctx := setupRelayErrorDB(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)

	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-rl-h3-task-query")
	setRequestLimitGate(t, 1) // 无方案桶 1 个名额
	plan := seedRequestLimitPlan(t, ctx, user.ID, key.ID, "rl-h3-task-query-plan", 5)

	chatUpstream := newGateUpstream(t, http.StatusOK, 0)
	chatChannel := createPathTestChannel(t, ctx, "rl-h3-task-query-chat", outbound.OutboundTypeOpenAIChat, chatUpstream.URL, requestLimitChatModel, nil)
	bindPlanRouteChannel(t, ctx, plan, requestLimitChatModel, chatChannel.ID)

	taskQueries, chatCalls := 0, 0
	router := requestLimitEndpointRouter(&taskQueries, &chatCalls)

	// 第一发：任务查询带方案头也一样落无方案桶，任务不存在就 404（handler 真的跑过）。
	rec := doRequestLimitEndpoint(t, router, http.MethodGet, "/v1/tasks/task_missing", key.APIKey, plan.Slug, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the first task query must reach the handler and answer 404, got %d: %s", rec.Code, rec.Body.String())
	}
	// 第二发：无方案桶的那 1 个名额已经用掉 → 429，且没有再进 handler。
	rec = doRequestLimitEndpoint(t, router, http.MethodGet, "/v1/tasks/task_missing", key.APIKey, plan.Slug, "")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the second task query must be limited by the no-plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
	if taskQueries != 1 {
		t.Fatalf("task query handler calls = %d, want 1 (a limited query never runs)", taskQueries)
	}

	// 方案桶一个名额都没被任务查询吃掉：5 发推理全过，第 6 发才 429。
	chatBody := `{"model":"` + requestLimitChatModel + `","messages":[{"role":"user","content":"ping"}]}`
	for i := 1; i <= 5; i++ {
		if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/v1/chat/completions", key.APIKey, "", chatBody); rec.Code != http.StatusOK {
			t.Fatalf("relay request %d must pass under the plan bucket (5), got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/v1/chat/completions", key.APIKey, "", chatBody); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth relay request must be limited, got %d: %s", rec.Code, rec.Body.String())
	}
	if chatCalls != 5 {
		t.Fatalf("chat handler calls = %d, want 5", chatCalls)
	}
}

// 返工（Fusion 预审 H3）：MJ 里绑定原任务的后续动作（放大 / 变换 / 弹窗 / 自定义 id）
// 不重新选档，桶必须是固定的「无方案」桶。
//
// 老缺陷：这些提交在中间件里被当成选档端点，方案解析失败（写错方案头 / 没有默认方案）
// 就走「不计数」分支；而它们在 relay 侧走的是钉扎路径（midjourneySubmitPinned），根本
// 不调 selectRouteGroup，所以既不会被 403 拒绝，也不受限速 —— 桶满照样发上游、照样
// 登记新任务。这里钉住修好后的口径：桶满 = 429 + 零上游调用 + 零新任务登记。
func TestRequestLimitMidjourneyBoundSubmitUsesTheNoPlanBucket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	resetMJMemory(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)

	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-rl-h3-mj-bound")
	// 无方案桶 1 个名额（全站默认）；方案桶 5 个。
	setRequestLimitGate(t, 1)
	plan := seedRequestLimitPlan(t, ctx, user.ID, key.ID, "rl-h3-mj-bound-plan", 5)

	upstream := newFakeMJ(t, func(w http.ResponseWriter, r *http.Request, call mjCall) {
		if call.path == "/mj/submit/imagine" {
			_, _ = w.Write([]byte(`{"code":1,"result":"origin-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":1,"result":"child-` + strings.TrimPrefix(call.path, "/mj/submit/") + `"}`))
	})
	mjChannel := createMJChannel(t, ctx, "rl-h3-mj-bound-channel", upstream.srv.URL, []string{"mj-bound-key"},
		"mj_imagine,mj_upscale", 1, outbound.OutboundTypeOpenAIChat)
	// MJ 提交是真选档：档里必须有 mj_imagine 的显式成员渠道，后续动作才谈得上「回到原档」。
	bindPlanRouteChannel(t, ctx, plan, "mj_imagine", mjChannel.ID)

	router := gin.New()
	mj := router.Group("/mj")
	mj.Use(middleware.APIKeyAuth())
	mj.POST("/submit/imagine", func(c *gin.Context) { MidjourneySubmitHandler(c, MidjourneyModeImagine) })
	mj.POST("/submit/change", func(c *gin.Context) { MidjourneySubmitHandler(c, MidjourneyModeChange) })

	ownedTasks := func() int64 {
		t.Helper()
		_, total, err := op.MidjourneyTaskListOwned(ctx, op.TaskOwnerScope{TokenID: key.ID, UserID: user.ID}, op.TaskListWindow{})
		if err != nil {
			t.Fatalf("list midjourney tasks: %v", err)
		}
		return total
	}
	changeCalls := func() int {
		n := 0
		for _, call := range upstream.Calls() {
			if call.path == "/mj/submit/change" {
				n++
			}
		}
		return n
	}

	// 原生提交：真选档，落方案桶（1/5），并登记 origin-1 的归属。
	if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/mj/submit/imagine", key.APIKey, "", `{"prompt":"a cat"}`); rec.Code != http.StatusOK {
		t.Fatalf("imagine must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := ownedTasks(); got != 1 {
		t.Fatalf("registered midjourney tasks = %d, want 1 (the original submit)", got)
	}

	// 后续动作第一发：无方案桶的唯一名额，允许，并登记子任务。
	if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/mj/submit/change", key.APIKey, "",
		`{"taskId":"origin-1","action":"UPSCALE","index":1}`); rec.Code != http.StatusOK {
		t.Fatalf("the first bound follow-up must pass under the no-plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := changeCalls(); got != 1 {
		t.Fatalf("upstream follow-up calls = %d, want 1", got)
	}
	if got := ownedTasks(); got != 2 {
		t.Fatalf("registered midjourney tasks = %d, want 2", got)
	}

	// 后续动作第二发：无方案桶满了 + 方案头写错（老缺陷在这里完全不计数、照发上游）。
	rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/mj/submit/change", key.APIKey, "no-such-plan",
		`{"taskId":"origin-1","action":"UPSCALE","index":2}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a full no-plan bucket must reject the follow-up before any upstream call, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no plan") {
		t.Fatalf("the 429 must name the no-plan bucket, got %s", rec.Body.String())
	}
	if got := changeCalls(); got != 1 {
		t.Fatalf("a limited follow-up must not reach the upstream, calls = %d", got)
	}
	if got := ownedTasks(); got != 2 {
		t.Fatalf("a limited follow-up must not register a new task, tasks = %d", got)
	}

	// 方案桶一个名额都没被后续动作吃掉：还有 4 个（5 - 1 次 imagine）。
	for i := 2; i <= 5; i++ {
		if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/mj/submit/imagine", key.APIKey, "", `{"prompt":"a cat"}`); rec.Code != http.StatusOK {
			t.Fatalf("imagine %d must pass under the plan bucket (5), got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/mj/submit/imagine", key.APIKey, "", `{"prompt":"a cat"}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth imagine must be limited by the plan bucket, got %d: %s", rec.Code, rec.Body.String())
	}
}
