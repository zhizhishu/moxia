package relay

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// H3 三轮（用户 11-28 15:55 复现①）：MJ 绑定视频请求正文后面带尾随字节时，中间件与 handler
// 曾经的解析分歧（struct Unmarshal 拒 trailing data vs Decoder 只读第一个值）让请求绕过
// 无方案桶。共用一次解析后：原生 /mj/submit/video 与两个统一任务别名在桶满时都必须
// 429、上游 0、任务 0。
func TestRequestLimitMidjourneyBoundVideoWithTrailingJSONUsesTheNoPlanBucket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	resetMJMemory(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)

	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-rl-h3-mj-trail")
	setRequestLimitGate(t, 1) // 无方案桶 1 个名额
	plan := seedRequestLimitPlan(t, ctx, user.ID, key.ID, "rl-h3-mj-trail-plan", 5)

	upstream := newFakeMJ(t, func(w http.ResponseWriter, r *http.Request, call mjCall) {
		if call.path == "/mj/submit/imagine" {
			_, _ = w.Write([]byte(`{"code":1,"result":"origin-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":1,"result":"child-video"}`))
	})
	mjChannel := createMJChannel(t, ctx, "rl-h3-mj-trail-channel", upstream.srv.URL, []string{"mj-trail-key"},
		"mj_imagine,mj_video", 1, outbound.OutboundTypeOpenAIChat)
	// MJ 提交是真选档（不是绑定动作）：Key 显式持有的档只在档内成员里选路，夹具必须把 mj_imagine
	// 显式勾进这一档，否则首发的 imagine 在选档那一步就按「档内没有这个模型」404，走不到无方案桶。
	// 与 TestRequestLimitMidjourneyBoundSubmitUsesTheNoPlanBucket 同一口径：只补夹具，断言一个都不改
	// —— 本条考的仍是「绑定视频带尾随字节时中间件与 handler 不分叉、桶满即 429」。
	bindPlanRouteChannel(t, ctx, plan, "mj_imagine", mjChannel.ID)

	router := gin.New()
	mj := router.Group("/mj")
	mj.Use(middleware.APIKeyAuth())
	mj.POST("/submit/imagine", func(c *gin.Context) { MidjourneySubmitHandler(c, MidjourneyModeImagine) })
	mj.POST("/submit/video", func(c *gin.Context) { MidjourneySubmitHandler(c, MidjourneyModeVideo) })
	v1 := router.Group("/v1")
	v1.Use(middleware.APIKeyAuth())
	v1.POST("/tasks/:key", TaskSubmitHandler)

	ownedTasks := func() int64 {
		t.Helper()
		_, total, err := op.MidjourneyTaskListOwned(ctx, op.TaskOwnerScope{TokenID: key.ID, UserID: user.ID}, op.TaskListWindow{})
		if err != nil {
			t.Fatalf("list midjourney tasks: %v", err)
		}
		return total
	}
	videoCalls := func() int {
		n := 0
		for _, call := range upstream.Calls() {
			if call.path == "/mj/submit/video" {
				n++
			}
		}
		return n
	}

	// 原生 imagine 建 origin-1（真选档，方案桶）。
	if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/mj/submit/imagine", key.APIKey, "", `{"prompt":"a cat"}`); rec.Code != http.StatusOK {
		t.Fatalf("imagine must pass, got %d: %s", rec.Code, rec.Body.String())
	}

	// 第一发绑定视频占掉无方案桶唯一名额。
	if rec := doRequestLimitEndpoint(t, router, http.MethodPost, "/mj/submit/video", key.APIKey, "",
		`{"taskId":"origin-1","prompt":"dance"}`); rec.Code != http.StatusOK {
		t.Fatalf("the first bound video must pass, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := videoCalls(); got != 1 {
		t.Fatalf("upstream video calls = %d, want 1", got)
	}
	base := ownedTasks()

	trailing := `{"taskId":"origin-1","prompt":"dance again"} {"trailing":true}`
	entries := []struct {
		name string
		path string
	}{
		{"native", "/mj/submit/video"},
		{"unified_midjourney", "/v1/tasks/midjourney?mode=video"},
		{"unified_mj", "/v1/tasks/mj?mode=video"},
	}
	for _, entry := range entries {
		t.Run(entry.name, func(t *testing.T) {
			beforeCalls := videoCalls()
			rec := doRequestLimitEndpoint(t, router, http.MethodPost, entry.path, key.APIKey, "", trailing)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("bucket-full trailing-JSON bound video must be 429 at %s, got %d: %s", entry.path, rec.Code, rec.Body.String())
			}
			if got := videoCalls(); got != beforeCalls {
				t.Fatalf("a limited request must not reach upstream at %s (%d -> %d)", entry.path, beforeCalls, got)
			}
			if got := ownedTasks(); got != base {
				t.Fatalf("a limited request must not register a task at %s (%d != %d)", entry.path, got, base)
			}
		})
	}
	_ = strings.TrimSpace // keep strings import if unused in future edits
}
