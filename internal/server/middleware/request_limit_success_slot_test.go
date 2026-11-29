package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/octopus/internal/model"
)

// 「用户 × 方案 成功数」的**原子预留**（next-1130 第 1 笔 M1）在中间件这一侧的行为截图：
//
//	a. 准入即预留：同一把锁里看「已完成数 + 在途数」，在途占满时后来者当场 429，
//	   并发请求不会一起挤过上限（改前 guardSuccess 只看已完成数，一条长请求挡不住任何人）；
//	b. 结算一次：普通 2xx / 失败 / 在途取消 / panic / 重复结算 / 跨窗口 / 总量闸都只结一次，
//	   成功数只加不减、在途位不出现负数；
//	c. 桶的生命周期：有在途位的桶不被过期清扫淘汰；已完成数到上限与在途占满给的
//	   Retry-After 是两个值（前者=窗口内第一个腾位到期，后者=1 秒短值）。
//
// 端到端（真实 relay 打进假上游）的同名用例在 internal/relay 侧，这里钉的是中间件本身。

// requestLimitSuccessBucket 只读地看一眼成功桶的 (已完成数, 在途数)。
func requestLimitSuccessBucket(userID, planID int) (completed int, inFlight int, ok bool) {
	requestLimiter.mu.Lock()
	defer requestLimiter.mu.Unlock()
	entry := requestLimiter.success[requestLimitCounterKey{userID: userID, planID: planID}]
	if entry == nil {
		return 0, 0, false
	}
	return len(entry.marks), entry.inFlight, true
}

// requestLimitSuccessBucketMark 只读地取成功桶里第一笔记账的时间（unix nano）。
func requestLimitSuccessBucketMark(userID, planID int) (int64, bool) {
	requestLimiter.mu.Lock()
	defer requestLimiter.mu.Unlock()
	entry := requestLimiter.success[requestLimitCounterKey{userID: userID, planID: planID}]
	if entry == nil || len(entry.marks) == 0 {
		return 0, false
	}
	return entry.marks[0], true
}

// doRequestLimitSlotRequest 发一发最小请求（可在 goroutine 里用：不碰 testing.T）。
func doRequestLimitSlotRequest(router *gin.Engine, secret string) *httptest.ResponseRecorder {
	return doRequestLimitSlotRequestWithContext(router, context.Background(), secret)
}

// doRequestLimitSlotRequestWithContext 同 doRequestLimitSlotRequest，但用调用方给的上下文：
// 用例要在 handler 里把请求上下文取消掉（＝客户端中途断开），验兜底结算。
func doRequestLimitSlotRequestWithContext(router *gin.Engine, ctx context.Context, secret string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// requestLimitSlotPlanID 记录一次请求落在哪个方案桶上（桶的身份就是它）。
type requestLimitSlotPlanID struct{ value atomic.Int64 }

func (p *requestLimitSlotPlanID) load() int { return int(p.value.Load()) }

// newRequestLimitSlotRouter 造一个挂 APIKeyAuth 的最小出口；handler 拿到的已经是准入之后的上下文。
func newRequestLimitSlotRouter(planID *requestLimitSlotPlanID, handler func(*gin.Context)) *gin.Engine {
	router := gin.New()
	router.POST("/v1/chat/completions", APIKeyAuth(), func(c *gin.Context) {
		if admission, ok := RequestLimitAdmissionOf(c); ok && planID != nil {
			planID.value.Store(int64(admission.PlanID))
		}
		handler(c)
	})
	return router
}

// seedRequestLimitSlot 建一个用户 + 一把 Key 并写好全站默认那一层配置。
func seedRequestLimitSlot(t *testing.T, ctx context.Context, user model.User, name, secret string, cfg model.RequestLimitConfig) model.APIKey {
	t.Helper()
	key := createMiddlewareAuthAPIKey(t, ctx, user, name, secret, nil)
	setRequestLimitSetting(t, cfg)
	return key
}

// setRequestLimitClock 把窗口时钟拨到固定/可变的假时间上，用例结束后恢复。
func setRequestLimitClock(t *testing.T, now func() time.Time) {
	t.Helper()
	previous := requestLimitNow
	requestLimitNow = now
	t.Cleanup(func() { requestLimitNow = previous })
}

// TestRequestLimitSuccessSlotConcurrentAdmission：上限 1，第一条被假上游卡住，其余 9 条必须当场
// 429 —— 释放前上游调用严格为 1；第一条失败（500）后下一条必须真正到上游。
func TestRequestLimitSuccessSlotConcurrentAdmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)

	user := createMiddlewareAuthUser(t, ctx)
	key := seedRequestLimitSlot(t, ctx, user, "rl-slot-concurrent", "sk-octopus-rl-slot-concurrent",
		model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 1})

	var upstreamCalls atomic.Int64
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var planID requestLimitSlotPlanID
	router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) {
		upstreamCalls.Add(1)
		entered <- struct{}{}
		<-release
		// 第一条以失败收场：成功位只归还、不记成功，下一条必须还能进门。
		c.Status(http.StatusInternalServerError)
	})

	firstDone := make(chan int, 1)
	go func() {
		firstDone <- doRequestLimitSlotRequest(router, key.APIKey).Code
	}()
	<-entered // 第一条已经进了 handler：成功在途位被它占住

	var wg sync.WaitGroup
	codes := make([]int, 9)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = doRequestLimitSlotRequest(router, key.APIKey).Code
		}(i)
	}
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusTooManyRequests {
			t.Errorf("在途占满时第 %d 条并发请求 = %d，want 429", i+2, code)
		}
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("释放前上游调用 = %d，want 1（上限 1 只允许一条在途）", got)
	}
	if completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load()); !ok || completed != 0 || inFlight != 1 {
		t.Fatalf("在途时成功桶 = (completed %d, inFlight %d, ok %t)，want (0, 1, true)", completed, inFlight, ok)
	}

	close(release)
	if code := <-firstDone; code != http.StatusInternalServerError {
		t.Fatalf("第一条 = %d，want 500", code)
	}
	// 第一条失败已归还在途位：成功数还是 0、在途位回到 0。
	if completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load()); !ok || completed != 0 || inFlight != 0 {
		t.Fatalf("失败结算后成功桶 = (completed %d, inFlight %d, ok %t)，want (0, 0, true)", completed, inFlight, ok)
	}

	// 下一条必须真正到上游（不再被上一笔的在途位挡下）。
	if code := doRequestLimitSlotRequest(router, key.APIKey).Code; code != http.StatusInternalServerError {
		t.Fatalf("失败后的下一条 = %d，want 500（必须真到 handler）", code)
	}
	if got := upstreamCalls.Load(); got != 2 {
		t.Fatalf("失败后的上游调用 = %d，want 2", got)
	}
}

// TestRequestLimitSuccessSlotCompleteOnce：只结算一次，成功数只加不减、在途不出现负数。
func TestRequestLimitSuccessSlotCompleteOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	user := createMiddlewareAuthUser(t, ctx)

	t.Run("普通 2xx 记一笔成功", func(t *testing.T) {
		ResetRequestLimits()
		key := seedRequestLimitSlot(t, ctx, user, "rl-once-ok", "sk-octopus-rl-once-ok",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 2})
		var planID requestLimitSlotPlanID
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) { c.Status(http.StatusOK) })

		for i := 1; i <= 2; i++ {
			if rec := doRequestLimitSlotRequest(router, key.APIKey); rec.Code != http.StatusOK {
				t.Fatalf("第 %d 次成功请求 = %d: %s", i, rec.Code, rec.Body.String())
			}
		}
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 2 || inFlight != 0 {
			t.Fatalf("两次成功之后 = (completed %d, inFlight %d)，want (2, 0)", completed, inFlight)
		}
		rec := doRequestLimitSlotRequest(router, key.APIKey)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("第三次成功请求 = %d，want 429", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "successful requests 2/2") {
			t.Fatalf("429 必须点名成功数窗口，got %s", rec.Body.String())
		}
	})

	t.Run("失败只归还在途位", func(t *testing.T) {
		ResetRequestLimits()
		key := seedRequestLimitSlot(t, ctx, user, "rl-once-fail", "sk-octopus-rl-once-fail",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 1})
		var planID requestLimitSlotPlanID
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) { c.Status(http.StatusInternalServerError) })

		if rec := doRequestLimitSlotRequest(router, key.APIKey); rec.Code != http.StatusInternalServerError {
			t.Fatalf("失败请求 = %d，want 500", rec.Code)
		}
		if completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load()); !ok || completed != 0 || inFlight != 0 {
			t.Fatalf("失败之后 = (completed %d, inFlight %d, ok %t)，want (0, 0, true)", completed, inFlight, ok)
		}
		// 失败不吃名额：下一条照样进门。
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 0 || inFlight != 0 {
			t.Fatalf("失败不该留下任何在途位，got (completed %d, inFlight %d)", completed, inFlight)
		}
	})

	t.Run("在途取消按未完成归还", func(t *testing.T) {
		ResetRequestLimits()
		key := seedRequestLimitSlot(t, ctx, user, "rl-once-cancel", "sk-octopus-rl-once-cancel",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 1})
		var planID requestLimitSlotPlanID
		// 头已经写成 200（流式响应的常态），但 relay 报的明确终态是失败/取消：
		// 头已写 200 不算成功，这个明确终态必须压过下面兜底的「状态 < 400 = 成功」。
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) {
			c.Status(http.StatusOK)
			RequestLimitSettleTerminalOf(c, false)
		})
		if rec := doRequestLimitSlotRequest(router, key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("取消请求 = %d，want 200（头已写）", rec.Code)
		}
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 0 || inFlight != 0 {
			t.Fatalf("取消之后 = (completed %d, inFlight %d)，want (0, 0)", completed, inFlight)
		}
	})

	t.Run("兜底口径：写了 200 后客户端取消不记成功", func(t *testing.T) {
		ResetRequestLimits()
		key := seedRequestLimitSlot(t, ctx, user, "rl-auto-cancel", "sk-octopus-rl-auto-cancel",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 1})
		var planID requestLimitSlotPlanID
		// 这条 handler 只走**兜底**结算（不调 RequestLimitSettleTerminalOf，也不写失败状态码）：
		// 头已经写成 200、内容也吐了一半，然后客户端断开（请求上下文取消）。返工前这一发按
		// 「状态 < 400」被记成成功；返工后必须只归还在途位、成功数不增。
		reqCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) {
			c.Status(http.StatusOK)
			_, _ = c.Writer.WriteString("partial")
			cancel()
		})
		rec := doRequestLimitSlotRequestWithContext(router, reqCtx, key.APIKey)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "partial") {
			t.Fatalf("取消请求 = %d（%s），want 200 且已写出内容", rec.Code, rec.Body.String())
		}
		if reqCtx.Err() == nil {
			t.Fatal("前置条件不成立：请求上下文必须已经被取消")
		}
		if completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load()); !ok || completed != 0 || inFlight != 0 {
			t.Fatalf("客户端取消之后 = (completed %d, inFlight %d, ok %t)，want (0, 0, true)：名额归还、成功数不增", completed, inFlight, ok)
		}
		// 名额真的还回来了：下一条普通请求进门并记一笔成功。
		plain := newRequestLimitSlotRouter(&planID, func(c *gin.Context) { c.Status(http.StatusOK) })
		if rec := doRequestLimitSlotRequest(plain, key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("取消之后的下一条 = %d，want 200: %s", rec.Code, rec.Body.String())
		}
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 1 || inFlight != 0 {
			t.Fatalf("取消之后正常的一条 = (completed %d, inFlight %d)，want (1, 0)", completed, inFlight)
		}
	})

	t.Run("兜底口径：断开且一个字没写（默认 200）不记成功", func(t *testing.T) {
		ResetRequestLimits()
		key := seedRequestLimitSlot(t, ctx, user, "rl-auto-cancel-default", "sk-octopus-rl-auto-cancel-default",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 1})
		var planID requestLimitSlotPlanID
		// 断得更早：一个字节都没写就返回。gin 的 ResponseWriter 初值就是 200，
		// 拿 Status() 当终态就是白送一个成功位。
		reqCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) { cancel() })
		rec := doRequestLimitSlotRequestWithContext(router, reqCtx, key.APIKey)
		if rec.Code != http.StatusOK {
			t.Fatalf("取消请求 = %d，want 200（gin 默认写出的状态）", rec.Code)
		}
		if completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load()); !ok || completed != 0 || inFlight != 0 {
			t.Fatalf("断连且未写状态之后 = (completed %d, inFlight %d, ok %t)，want (0, 0, true)：名额归还、成功数不增", completed, inFlight, ok)
		}
		plain := newRequestLimitSlotRouter(&planID, func(c *gin.Context) { c.Status(http.StatusOK) })
		if rec := doRequestLimitSlotRequest(plain, key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("断连之后的下一条 = %d，want 200: %s", rec.Code, rec.Body.String())
		}
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 1 || inFlight != 0 {
			t.Fatalf("断连之后正常的一条 = (completed %d, inFlight %d)，want (1, 0)", completed, inFlight)
		}
	})

	t.Run("panic 归还在途位且不记成功", func(t *testing.T) {
		ResetRequestLimits()
		key := seedRequestLimitSlot(t, ctx, user, "rl-once-panic", "sk-octopus-rl-once-panic",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 1})
		var planID requestLimitSlotPlanID
		// recovery 挂在 APIKeyAuth 外层：panic 先穿过本中间件的 defer（归还在途位），
		// 再被 gin 收口成 500 —— 与生产挂了 gin.Recovery 的形状一致。
		router := gin.New()
		var entered atomic.Int64
		router.POST("/v1/chat/completions",
			gin.CustomRecovery(func(c *gin.Context, _ any) { c.AbortWithStatus(http.StatusInternalServerError) }),
			APIKeyAuth(),
			func(c *gin.Context) {
				if admission, ok := RequestLimitAdmissionOf(c); ok {
					planID.value.Store(int64(admission.PlanID))
				}
				if entered.Add(1) == 1 {
					panic("fixture handler panic")
				}
				c.Status(http.StatusOK)
			})

		if rec := doRequestLimitSlotRequest(router, key.APIKey); rec.Code != http.StatusInternalServerError {
			t.Fatalf("panic 请求 = %d，want 500", rec.Code)
		}
		if completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load()); !ok || completed != 0 || inFlight != 0 {
			t.Fatalf("panic 之后 = (completed %d, inFlight %d, ok %t)，want (0, 0, true)", completed, inFlight, ok)
		}
		// 在途位确实还回来了：下一条进门并正常记一笔成功。
		if rec := doRequestLimitSlotRequest(router, key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("panic 之后的下一条 = %d，want 200: %s", rec.Code, rec.Body.String())
		}
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 1 || inFlight != 0 {
			t.Fatalf("panic 之后成功的一条 = (completed %d, inFlight %d)，want (1, 0)", completed, inFlight)
		}
	})

	t.Run("重复结算幂等", func(t *testing.T) {
		ResetRequestLimits()
		key := seedRequestLimitSlot(t, ctx, user, "rl-once-twice", "sk-octopus-rl-once-twice",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 2})
		var planID requestLimitSlotPlanID
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) {
			c.Status(http.StatusOK)
			// 终态记账报了两次成功（各族 metricsSave + 兜底都可能走到），只能记一笔。
			RequestLimitSettleTerminalOf(c, true)
			RequestLimitSettleTerminal(c.Request.Context(), true)
		})
		if rec := doRequestLimitSlotRequest(router, key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("请求 = %d，want 200", rec.Code)
		}
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 1 || inFlight != 0 {
			t.Fatalf("重复结算之后 = (completed %d, inFlight %d)，want (1, 0)", completed, inFlight)
		}
	})

	t.Run("长请求跨窗口按完成时刻记账", func(t *testing.T) {
		ResetRequestLimits()
		base := time.Now()
		now := base
		setRequestLimitClock(t, func() time.Time { return now })
		key := seedRequestLimitSlot(t, ctx, user, "rl-once-window", "sk-octopus-rl-once-window",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 1})
		var planID requestLimitSlotPlanID
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) {
			entered <- struct{}{}
			<-release
			c.Status(http.StatusOK)
		})
		done := make(chan int, 1)
		go func() { done <- doRequestLimitSlotRequest(router, key.APIKey).Code }()
		<-entered
		// 这条请求进门时是 base，完成时已经越过一个窗口。
		now = base.Add(2 * time.Minute)
		close(release)
		if code := <-done; code != http.StatusOK {
			t.Fatalf("跨窗口请求 = %d，want 200", code)
		}
		completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load())
		if completed != 1 || inFlight != 0 {
			t.Fatalf("跨窗口成功之后 = (completed %d, inFlight %d)，want (1, 0)", completed, inFlight)
		}
		if mark, ok := requestLimitSuccessBucketMark(user.ID, planID.load()); !ok || mark != now.UnixNano() {
			t.Fatalf("成功记账时刻 = %d，want 完成时刻 %d", mark, now.UnixNano())
		}
	})

	t.Run("总量闸拒绝不留成功预留", func(t *testing.T) {
		ResetRequestLimits()
		key := seedRequestLimitSlot(t, ctx, user, "rl-once-total", "sk-octopus-rl-once-total",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 1, MaxSuccess: 5})
		var planID requestLimitSlotPlanID
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) { c.Status(http.StatusOK) })

		if rec := doRequestLimitSlotRequest(router, key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("第一发 = %d，want 200: %s", rec.Code, rec.Body.String())
		}
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 1 || inFlight != 0 {
			t.Fatalf("第一发之后 = (completed %d, inFlight %d)，want (1, 0)", completed, inFlight)
		}
		rec := doRequestLimitSlotRequest(router, key.APIKey)
		if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "requests 1/1") {
			t.Fatalf("第二发 = %d（%s），want 429 且点名请求数窗口", rec.Code, rec.Body.String())
		}
		// 被总量闸拒的那一发不许留下成功预留（否则它会白占一个成功位）。
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 1 || inFlight != 0 {
			t.Fatalf("总量闸拒绝之后 = (completed %d, inFlight %d)，want (1, 0)", completed, inFlight)
		}
	})
}

// TestRequestLimitSuccessSlotSurvivesPurge：有在途位的桶不被过期清扫淘汰；已完成数仍有效；
// 「限制下调（已完成到上限）」与「在途占满」的 Retry-After 是两个值。
func TestRequestLimitSuccessSlotSurvivesPurge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupMiddlewareAuthDB(t)
	ResetRequestLimits()
	t.Cleanup(ResetRequestLimits)
	user := createMiddlewareAuthUser(t, ctx)

	t.Run("pending 未过期不淘汰", func(t *testing.T) {
		ResetRequestLimits()
		base := time.Now()
		now := base
		setRequestLimitClock(t, func() time.Time { return now })
		key := seedRequestLimitSlot(t, ctx, user, "rl-purge-pending", "sk-octopus-rl-purge-pending",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 1})
		var planID requestLimitSlotPlanID
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		router := newRequestLimitSlotRouter(&planID, func(c *gin.Context) {
			entered <- struct{}{}
			<-release
			c.Status(http.StatusOK)
		})
		done := make(chan int, 1)
		go func() { done <- doRequestLimitSlotRequest(router, key.APIKey).Code }()
		<-entered

		// 越过清扫间隔与窗口之后发一发：任何一次准入都会先跑一遍全表清扫（purgeLocked），
		// 而这一发本身也仍然要等在途腾位。
		now = base.Add(3 * time.Minute)
		plain := newRequestLimitSlotRouter(&planID, func(c *gin.Context) { c.Status(http.StatusOK) })
		rec := doRequestLimitSlotRequest(plain, key.APIKey)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("在途占满时新请求 = %d，want 429: %s", rec.Code, rec.Body.String())
		}
		if completed, inFlight, ok := requestLimitSuccessBucket(user.ID, planID.load()); !ok || completed != 0 || inFlight != 1 {
			t.Fatalf("在途桶被清掉了：= (completed %d, inFlight %d, ok %t)，want (0, 1, true)", completed, inFlight, ok)
		}

		close(release)
		if code := <-done; code != http.StatusOK {
			t.Fatalf("在途请求 = %d，want 200", code)
		}
		// 完成数仍有效：这一笔成功落在完成时刻（now），窗口内。
		if completed, inFlight, _ := requestLimitSuccessBucket(user.ID, planID.load()); completed != 1 || inFlight != 0 {
			t.Fatalf("结算之后 = (completed %d, inFlight %d)，want (1, 0)", completed, inFlight)
		}
	})

	t.Run("在途占满与已完成到顶的 Retry-After 分开", func(t *testing.T) {
		ResetRequestLimits()
		base := time.Now()
		now := base
		setRequestLimitClock(t, func() time.Time { return now })
		key := seedRequestLimitSlot(t, ctx, user, "rl-purge-retry", "sk-octopus-rl-purge-retry",
			model.RequestLimitConfig{Enabled: true, WindowMinutes: 1, MaxRequests: 0, MaxSuccess: 2})
		var planID requestLimitSlotPlanID
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		blocking := newRequestLimitSlotRouter(&planID, func(c *gin.Context) {
			entered <- struct{}{}
			<-release
			c.Status(http.StatusOK)
		})
		plain := newRequestLimitSlotRouter(&planID, func(c *gin.Context) { c.Status(http.StatusOK) })

		// 已完成 1 笔（plain 发一发）。
		if rec := doRequestLimitSlotRequest(plain, key.APIKey); rec.Code != http.StatusOK {
			t.Fatalf("第一发 = %d，want 200: %s", rec.Code, rec.Body.String())
		}
		// 再让一条在途：completed=1、inFlight=1，恰好把 2 个成功位占满。
		done := make(chan int, 1)
		go func() { done <- doRequestLimitSlotRequest(blocking, key.APIKey).Code }()
		<-entered

		rec := doRequestLimitSlotRequest(plain, key.APIKey)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("在途占满时 = %d，want 429: %s", rec.Code, rec.Body.String())
		}
		if got := strings.TrimSpace(rec.Header().Get("Retry-After")); got != "1" {
			t.Fatalf("在途占满的 Retry-After = %q，want 1（短值：腾位靠在途结算，不是等窗口到期）", got)
		}
		if !strings.Contains(rec.Body.String(), "in flight") {
			t.Fatalf("429 必须说明是成功位在途占满，got %s", rec.Body.String())
		}

		// 在途那条成功结算 → completed=2（到上限），此时的 Retry-After 必须是窗口到期时间。
		now = base.Add(10 * time.Second)
		close(release)
		if code := <-done; code != http.StatusOK {
			t.Fatalf("在途请求 = %d，want 200", code)
		}
		rec = doRequestLimitSlotRequest(plain, key.APIKey)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("已完成到上限时 = %d，want 429: %s", rec.Code, rec.Body.String())
		}
		seconds := strings.TrimSpace(rec.Header().Get("Retry-After"))
		if seconds == "1" {
			t.Fatalf("已完成数到上限的 Retry-After 不能是 1 秒短值（要等窗口腾位），got %q", seconds)
		}
		if !strings.Contains(rec.Body.String(), "successful requests 2/2") {
			t.Fatalf("429 必须点名已完成数窗口，got %s", rec.Body.String())
		}
	})
}
