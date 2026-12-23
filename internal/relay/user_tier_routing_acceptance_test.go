package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

const tierChatPath = "/v1/chat/completions"
const tierRequestModel = "tier-fixture-chat"
const tierChatBody = `{"model":"tier-fixture-chat","messages":[{"role":"user","content":"hello"}]}`

func tierRelayFixture(t *testing.T) (context.Context, model.User, model.APIKey, model.AccessPlan, model.AccessPlan) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-moxia-tier-relay-fixture")
	plans, err := op.AccessPlanList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var vip, svip model.AccessPlan
	for _, plan := range plans {
		switch plan.Slug {
		case "vip":
			vip = plan
		case "svip":
			svip = plan
		}
	}
	if vip.ID == 0 || svip.ID == 0 || !vip.Enabled || !svip.Enabled {
		t.Fatal("fixture requires enabled VIP and SVIP")
	}
	if err := op.UserAccessPlanSet(user.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.APIKeyAccessPlanSet(key.ID, []int{vip.ID}, vip.ID, ctx); err != nil {
		t.Fatal(err)
	}
	return ctx, user, key, vip, svip
}

func tierChatRouter() *gin.Engine {
	router := gin.New()
	router.POST(tierChatPath, middleware.APIKeyAuth(), func(c *gin.Context) { Handler(inbound.InboundTypeOpenAIChat, c) })
	return router
}

func tierFakeChatChannel(t *testing.T, ctx context.Context, name string, status int) (model.Channel, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"id":"tier-result","object":"chat.completion","model":"tier-fixture-chat","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
		} else {
			_, _ = w.Write([]byte(`{"error":{"message":"fixture channel unavailable","type":"server_error"}}`))
		}
	}))
	t.Cleanup(upstream.Close)
	return newRouteFallbackChannel(t, ctx, upstream.URL, name, tierRequestModel, tierRequestModel), &calls
}

func TestTierRejectsUnavailablePlans(t *testing.T) {
	ctx, user, key, vip, svip := tierRelayFixture(t)
	// Keep the site default healthy in case the selector tries to substitute it.
	_, calls := tierFakeChatChannel(t, ctx, "tier-healthy-site-channel", http.StatusOK)
	if err := op.UserAccessPlanSet(user.ID, []int{vip.ID, svip.ID}, svip.ID, ctx); err != nil {
		t.Fatal(err)
	}
	if err := op.APIKeyAccessPlanSet(key.ID, []int{svip.ID}, svip.ID, ctx); err != nil {
		t.Fatal(err)
	}
	svip.Enabled = false
	if err := op.AccessPlanUpdate(&svip, ctx); err != nil {
		t.Fatal(err)
	}

	router := tierChatRouter()
	for _, header := range []string{"", "svip", "vip"} {
		before := calls.Load()
		rec := doRequestLimitEndpoint(t, router, http.MethodPost, tierChatPath, key.APIKey, header, tierChatBody)
		if delta := calls.Load() - before; rec.Code != http.StatusForbidden || delta != 0 {
			t.Errorf("plan header %q returned %d, upstream calls=%d, want 403 and zero calls", header, rec.Code, delta)
		}
	}
}

func TestTierInitialRouteUsesPlanMembers(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	_, calls := tierFakeChatChannel(t, ctx, "tier-foreign-initial-channel", http.StatusOK)
	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
	if rec.Code != http.StatusNotFound || calls.Load() != 0 {
		t.Errorf("model absent from plan: HTTP %d, foreign upstream calls=%d, want 404 and zero calls", rec.Code, calls.Load())
	}
}

func TestTierFallbackNeverLeavesPlan(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	// 三档统一救援后，档内成员在可恢复失败上会被反复重试（单成员档也不例外）；本用例要守的
	// 是「档外一个都不许进」，所以把救援窗口缩到足够发生一次档内重试，避免空跑 300s。
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 900*time.Millisecond)
	member, memberCalls := tierFakeChatChannel(t, ctx, "tier-configured-failing-channel", http.StatusInternalServerError)
	_, foreignCalls := tierFakeChatChannel(t, ctx, "tier-foreign-fallback-channel", http.StatusOK)
	withAccessRouteTo(t, ctx, tierRequestModel, member.ID, tierRequestModel)
	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
	if memberCalls.Load() < 2 {
		t.Fatalf("fixture should exercise an in-plan retry (first attempt + one rescue round), got %d member calls (HTTP %d)", memberCalls.Load(), rec.Code)
	}
	if rec.Code < 400 || foreignCalls.Load() != 0 {
		t.Errorf("after member failure: HTTP %d, foreign upstream calls=%d, want failure and zero foreign calls", rec.Code, foreignCalls.Load())
	}
}

func TestTierBatchAndMediaHonorOriginPlan(t *testing.T) {
	t.Run("MidjourneyBoundSubmitAfterDowngrade", func(t *testing.T) {
		ctx, user, key, _, svip := tierRelayFixture(t)
		resetMJMemory(t)
		upstream := newFakeMJ(t, func(w http.ResponseWriter, r *http.Request, call mjCall) {
			if call.path == "/mj/submit/imagine" {
				_, _ = w.Write([]byte(`{"code":1,"result":"tier-fixture-parent"}`))
			} else {
				_, _ = w.Write([]byte(`{"code":1,"result":"tier-fixture-child"}`))
			}
		})
		channel := createMJChannel(t, ctx, "tier-origination-MJ", upstream.srv.URL, []string{"tier-mj-upstream-key"},
			"mj_imagine,mj_upscale", 1, outbound.OutboundTypeOpenAIChat)
		withAccessRouteTo(t, ctx, "mj_imagine", channel.ID, "mj_imagine")
		router := gin.New()
		mj := router.Group("/mj", middleware.APIKeyAuth())
		mj.POST("/submit/imagine", func(c *gin.Context) { MidjourneySubmitHandler(c, MidjourneyModeImagine) })
		mj.POST("/submit/change", func(c *gin.Context) { MidjourneySubmitHandler(c, MidjourneyModeChange) })

		rec := postRequestLimitGate(t, router, "/mj/submit/imagine", key.APIKey, `{"prompt":"a cat"}`)
		if rec.Code != http.StatusOK || len(upstream.Calls()) != 1 {
			t.Fatalf("fixture did not create an origin task through VIP: HTTP %d, calls=%d", rec.Code, len(upstream.Calls()))
		}
		if err := op.UserAccessPlanSet(user.ID, []int{svip.ID}, svip.ID, ctx); err != nil {
			t.Fatal(err)
		}
		rec = postRequestLimitGate(t, router, "/mj/submit/change", key.APIKey, `{"taskId":"tier-fixture-parent","action":"UPSCALE","index":1}`)
		if (rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound) || len(upstream.Calls()) != 1 {
			t.Errorf("bound submit after loss of origin plan: HTTP %d, additional upstream calls=%d, want 403/404 and zero calls",
				rec.Code, len(upstream.Calls())-1)
		}
	})
}
