package relay

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

const reservationChatModel = "reservation-chat-fixture"
const reservationChatBody = `{"model":"reservation-chat-fixture","messages":[{"role":"user","content":"hello"}]}`

func TestRequestLimitSuccessSlotConcurrentAdmission(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)
	user := seedRequestLimitUser(t, ctx)
	keys := []dbmodel.APIKey{
		seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-reservation-one"),
		seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-reservation-two"),
	}
	const limit, clients = 2, 8
	setReservationLimit(t, 1)
	plan := dbmodel.AccessPlan{Slug: "reservation-primary", DisplayName: "Primary", Enabled: true, RequestLimitSuccess: limit}
	otherPlan := dbmodel.AccessPlan{Slug: "reservation-other", DisplayName: "Other", Enabled: true, RequestLimitSuccess: 1}
	for _, item := range []*dbmodel.AccessPlan{&plan, &otherPlan} {
		if err := op.AccessPlanCreate(item, ctx); err != nil {
			t.Fatalf("create plan: %v", err)
		}
	}
	ids := []int{plan.ID, otherPlan.ID}
	if err := op.UserAccessPlanSet(user.ID, ids, plan.ID, ctx); err != nil {
		t.Fatalf("bind plans to user: %v", err)
	}
	for _, key := range keys {
		if err := op.APIKeyAccessPlanSet(key.ID, ids, plan.ID, ctx); err != nil {
			t.Fatalf("bind plans to Key: %v", err)
		}
	}

	held := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(held) }) }
	reached := make(chan struct{}, clients+1)
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		reached <- struct{}{}
		select {
		case <-held:
			writeReservationChatSuccess(w)
		case <-r.Context().Done():
		}
	})
	reservationChannel := createPathTestChannel(t, ctx, "reservation-chat", outbound.OutboundTypeOpenAIChat, upstream.URL, reservationChatModel, nil)
	// 两个方案都要显式勾上这条渠道：Key 显式持有的档只在档内成员里选路（见 bindPlanRouteChannel）。
	for _, item := range []dbmodel.AccessPlan{plan, otherPlan} {
		bindPlanRouteChannel(t, ctx, item, reservationChatModel, reservationChannel.ID)
	}
	router := newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat)
	requestCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	start := make(chan struct{})
	finished := make(chan int, clients)
	var workers sync.WaitGroup
	defer func() {
		release()
		cancel()
		workers.Wait()
	}()
	for i := range clients {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			planHeader := ""
			if i%2 != 0 {
				planHeader = plan.Slug
			}
			rec := runReservationRequest(router, requestCtx, "/v1/chat/completions", keys[i%2].APIKey, planHeader, reservationChatBody)
			finished <- rec.Code
		}()
	}
	close(start)

	// Every request either arrives at the held upstream or returns an admission
	// response. Await all decisions before letting any upstream request succeed.
	arrived, rejected := 0, 0
	for range clients {
		select {
		case <-reached:
			arrived++
		case status := <-finished:
			if status != http.StatusTooManyRequests {
				t.Fatalf("request returned %d while upstream was held, want 429", status)
			}
			rejected++
		case <-requestCtx.Done():
			t.Fatalf("admission decisions timed out after %d upstream arrivals and %d rejections", arrived, rejected)
		}
	}
	if arrived != limit || rejected != clients-limit || int(atomic.LoadInt32(hits)) != limit {
		t.Errorf("while requests held: upstream calls=%d, 429s=%d; want %d and %d", arrived, rejected, limit, clients-limit)
	}
	release()
	for range arrived {
		select {
		case status := <-finished:
			if status != http.StatusOK {
				t.Errorf("completed admitted request status=%d, want 200", status)
			}
		case <-requestCtx.Done():
			t.Fatal("admitted requests did not finish")
		}
	}
	if rec := runReservationRequest(router, requestCtx, "/v1/chat/completions", keys[1].APIKey, plan.Slug, reservationChatBody); rec.Code != 429 {
		t.Errorf("completed requests must still fill the same plan bucket, got %d", rec.Code)
	}
	if got := atomic.LoadInt32(hits); got != int32(arrived) {
		t.Errorf("full plan dispatched another request: upstream calls=%d, want %d", got, arrived)
	}
	if rec := runReservationRequest(router, requestCtx, "/v1/chat/completions", keys[1].APIKey, otherPlan.Slug, reservationChatBody); rec.Code != 200 {
		t.Errorf("a different authorized plan must have its own slot, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := atomic.LoadInt32(hits); got != int32(arrived+1) {
		t.Errorf("second plan upstream calls=%d, want %d", got, arrived+1)
	}
}

func TestRequestLimitSuccessSlotReturnsAfterRelayFailure(t *testing.T) {
	for _, outcome := range []string{"http_error", "client_cancel", "stream_error"} {
		t.Run(outcome, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			ctx := setupRelayErrorDB(t)
			middleware.ResetRequestLimits()
			t.Cleanup(middleware.ResetRequestLimits)
			user := seedRequestLimitUser(t, ctx)
			key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-reservation-return")
			setReservationLimit(t, 1)
			const path = "/v1/messages"
			const model = "claude-reservation-fixture"
			const messages = `"model":"claude-reservation-fixture","max_tokens":64,"messages":[{"role":"user","content":"hello"}]`
			const successRequest = `{"stream":true,` + messages + "}"

			upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, hit int32) {
				if hit == 1 && outcome == "http_error" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"fixture request rejected"}}`))
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg_partial","type":"message","role":"assistant","model":%q,"content":[],"usage":{"input_tokens":1,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"reservation-partial"}}

`, model)
				w.(http.Flusher).Flush()
				if hit != 1 {
					_, _ = w.Write([]byte(`event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`))
					return
				}
				if outcome == "client_cancel" {
					<-r.Context().Done()
					return
				}
				_, _ = w.Write([]byte("event: error\n" +
					`data: {"type":"error","error":{"type":"overloaded_error","message":"fixture stream failed"}}` + "\n\n"))
			})
			createPathTestChannel(t, ctx, "reservation-messages", outbound.OutboundTypeAnthropic, upstream.URL, model, nil)
			router := gin.New()
			firstCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			router.POST(path, middleware.APIKeyAuth(), func(c *gin.Context) {
				if outcome == "client_cancel" {
					c.Writer = &reservationCancelOnContentWriter{ResponseWriter: c.Writer, cancel: cancel}
				}
				Handler(inbound.InboundTypeAnthropic, c)
			})
			first := runReservationRequest(router, firstCtx, path, key.APIKey, "", `{"stream":`+
				fmt.Sprint(outcome != "http_error")+","+messages+"}")
			if outcome == "http_error" {
				if first.Code != http.StatusBadRequest {
					t.Fatalf("fixture HTTP failure status=%d: %s", first.Code, first.Body.String())
				}
			} else {
				if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "reservation-partial") {
					t.Fatalf("fixture must commit content before %s, got %d: %s", outcome, first.Code, first.Body.String())
				}
				if outcome == "stream_error" && !strings.Contains(first.Body.String(), "event: error") {
					t.Fatalf("fixture must produce an SSE error, got %s", first.Body.String())
				}
			}
			if got := atomic.LoadInt32(hits); got != 1 {
				t.Fatalf("failed request upstream calls=%d, want one", got)
			}

			before := op.StatsTotalGet()
			next := runReservationRequest(router, ctx, path, key.APIKey, "", successRequest)
			successes := op.StatsTotalGet().RequestSuccess - before.RequestSuccess
			if next.Code != http.StatusOK || atomic.LoadInt32(hits) != 2 || successes != 1 {
				t.Errorf("after %s: next status=%d, upstream calls=%d, successes=%d; want 200, 2 and 1", outcome, next.Code, atomic.LoadInt32(hits), successes)
				return
			}
			if rec := runReservationRequest(router, ctx, path, key.APIKey, "", successRequest); rec.Code != 429 || atomic.LoadInt32(hits) != 2 {
				t.Errorf("after subsequent success: status=%d, upstream calls=%d; want 429 and 2", rec.Code, atomic.LoadInt32(hits))
			}
		})
	}
}

func TestRequestLimitSuccessSlotReturnsAfterPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	middleware.ResetRequestLimits()
	t.Cleanup(middleware.ResetRequestLimits)
	user := seedRequestLimitUser(t, ctx)
	key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-reservation-panic")
	setReservationLimit(t, 1)
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		writeReservationChatSuccess(w)
	})
	createPathTestChannel(t, ctx, "reservation-panic", outbound.OutboundTypeOpenAIChat, upstream.URL, reservationChatModel, nil)
	router := gin.New()
	const path = "/v1/chat/completions"
	var entered int
	router.POST(path, gin.CustomRecovery(func(c *gin.Context, _ any) {
		c.AbortWithStatus(http.StatusInternalServerError)
	}), middleware.APIKeyAuth(), func(c *gin.Context) {
		entered++
		if entered == 1 {
			panic("fixture handler panic")
		}
		Handler(inbound.InboundTypeOpenAIChat, c)
	})
	first := runReservationRequest(router, ctx, path, key.APIKey, "", reservationChatBody)
	if got := atomic.LoadInt32(hits); first.Code != http.StatusInternalServerError || got != 0 {
		t.Fatalf("panicked request: status=%d, upstream calls=%d; want 500 and zero", first.Code, got)
	}
	next := runReservationRequest(router, ctx, path, key.APIKey, "", reservationChatBody)
	if got := atomic.LoadInt32(hits); next.Code != http.StatusOK || got != 1 {
		t.Errorf("after panic: next status=%d, upstream calls=%d; want 200 and one", next.Code, got)
	}
}

type reservationCancelOnContentWriter struct {
	gin.ResponseWriter
	cancel context.CancelFunc
}

func (w *reservationCancelOnContentWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 && strings.Contains(string(p[:n]), "reservation-partial") {
		w.cancel()
	}
	return n, err
}

func newReservationRouter(path string, typ inbound.InboundType) *gin.Engine {
	router := gin.New()
	router.POST(path, middleware.APIKeyAuth(), func(c *gin.Context) { Handler(typ, c) })
	return router
}

func runReservationRequest(router *gin.Engine, ctx context.Context, path, key, plan, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	if plan != "" {
		req.Header.Set("X-Octopus-Plan", plan)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func setReservationLimit(t *testing.T, limit int) {
	t.Helper()
	cfg := fmt.Sprintf(`{"enabled":true,"window_minutes":1,"max_requests":0,"max_success":%d}`, limit)
	if err := op.SettingSetString(dbmodel.SettingKeyUserRequestLimit, cfg); err != nil {
		t.Fatalf("configure success limit: %v", err)
	}
}

func writeReservationChatSuccess(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"id":"chatcmpl-reservation","object":"chat.completion","model":"reservation-chat-fixture","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
}
