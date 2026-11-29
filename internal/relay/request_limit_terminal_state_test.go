package relay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/server/middleware"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// 「用户 × 方案 成功数」的终态口径（next-1130 第 1 笔 M1）：成功位靠**明确的业务终态**
// 结算，不靠 HTTP 状态码反推。
//
// 每一条都用同一套探针验证桶里到底记没记成功：
//   - 期望成功的用例：这一发把唯一成功位用掉 → 探针（同用户同方案的普通 chat）必须 429，
//     且探针上游零调用；
//   - 期望失败的用例：成功位还在 → 探针必须 200 且真的打到上游。
//
// 表里覆盖：普通 HTTP 成功、流正常收尾、流中拒绝、仅心跳后错误（头已写 200）、
// 救援成功、异步任务受理（202）、WebSocket 正常终态与协议失败（101 只是握手）。
// http_error / 客户端断开 / 失败后换家成功三条由 request_limit_success_reservation_test.go
// 的 TestRequestLimitSuccessSlotReturnsAfterRelayFailure 覆盖，不再重复造一遍。
func TestRequestLimitUsesRelayTerminalState(t *testing.T) {
	const anthropicModel = "claude-terminal-fixture"

	cases := []struct {
		name string
		// wantSuccess 是这次请求在「用户×方案」成功数上应不应该记一笔。
		wantSuccess bool
		run         func(t *testing.T, ctx context.Context, key dbmodel.APIKey)
	}{
		{
			// 普通 HTTP：状态码 < 400 就是成功。
			name:        "http_ok",
			wantSuccess: true,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
					writeReservationChatSuccess(w)
				})
				createPathTestChannel(t, ctx, "terminal-http-ok", outbound.OutboundTypeOpenAIChat, upstream.URL, reservationChatModel, nil)
				router := newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat)
				rec := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", reservationChatBody)
				if rec.Code != http.StatusOK {
					t.Fatalf("普通成功请求 = %d，want 200: %s", rec.Code, rec.Body.String())
				}
				if got := atomic.LoadInt32(hits); got != 1 {
					t.Fatalf("普通成功请求上游调用 = %d，want 1", got)
				}
			},
		},
		{
			// 流正常收尾：内容 + [DONE]，成功。
			name:        "stream_normal",
			wantSuccess: true,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, chatContentEvent("terminal-ok"))
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				}))
				t.Cleanup(upstream.Close)
				createPathTestChannel(t, ctx, "terminal-stream-ok", outbound.OutboundTypeOpenAIChat, upstream.URL, reservationChatModel, nil)
				router := newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat)
				body := `{"stream":true,"model":"` + reservationChatModel + `","messages":[{"role":"user","content":"hello"}]}`
				rec := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", body)
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "terminal-ok") {
					t.Fatalf("正常收尾的流 = %d（%s），want 200 且带内容", rec.Code, rec.Body.String())
				}
			},
		},
		{
			// 流中拒绝：头 200、真内容已经交付，之后是明确失败 —— 不能算成功。
			name:        "stream_mid_error",
			wantSuccess: false,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_terminal\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\""+anthropicModel+"\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n")
					_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
					_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"terminal-partial\"}}\n\n")
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"fixture stream failed\"}}\n\n")
				}))
				t.Cleanup(upstream.Close)
				createPathTestChannel(t, ctx, "terminal-stream-error", outbound.OutboundTypeAnthropic, upstream.URL, anthropicModel, nil)
				router := newReservationRouter("/v1/messages", inbound.InboundTypeAnthropic)
				body := `{"stream":true,"model":"` + anthropicModel + `","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
				rec := runReservationRequest(router, ctx, "/v1/messages", key.APIKey, "", body)
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "terminal-partial") {
					t.Fatalf("流中拒绝 = %d（%s），want 200 且已交付内容", rec.Code, rec.Body.String())
				}
			},
		},
		{
			// 仅心跳后错误：头已经被我们自己的 SSE 注释心跳写成 200，然后整轮失败 ——
			// 拿「头已写 200」当成功会白送一个成功位。
			name:        "heartbeat_then_error",
			wantSuccess: false,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				// 首字死线 2s、首字节心跳 1s：先有注释心跳（头提交成 200），再整轮失败。
				setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "2")
				setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
				setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
				setIdleSetting(t, dbmodel.SettingKeyFirstByteKeepaliveDelaySeconds, "1")
				setIdleSetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "2")
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					// 只回到响应头，一个内容字节都不给：下游只会收到注释心跳。
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					<-r.Context().Done()
				}))
				t.Cleanup(upstream.Close)
				createPathTestChannel(t, ctx, "terminal-heartbeat", outbound.OutboundTypeOpenAIChat, upstream.URL, reservationChatModel, nil)
				router := newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat)
				body := `{"stream":true,"model":"` + reservationChatModel + `","messages":[{"role":"user","content":"hello"}]}`
				rec := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", body)
				if rec.Code != http.StatusOK {
					t.Fatalf("仅心跳后失败 = %d，want 200（头已写）: %s", rec.Code, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), ":\n\n") {
					t.Fatalf("前置条件不成立：这条路必须真的只吐过心跳，body=%q", rec.Body.String())
				}
			},
		},
		{
			// 救援成功：首发 500，救援轮打同一渠道成功 —— 最终只结一次成功。
			//
			// 救援的前置条件必须真的成立，否则这条用例测的就不是「救援成功」：setupRelayErrorDB
			// 关掉了 relay_intervention_enabled（普通用例要快速失败），此时 relay 的
			// autoRescue = rescuable && (intervention.Enabled() || sawNoBreakerChannel) && 预算 > 0
			// 只有「无熔断渠道」（channel.DisableCircuitBreaker）这一条路可走，而
			// relay_no_breaker_retry_budget_seconds 这份预算也只对无熔断渠道生效。渠道不带这个
			// 标记时，首发 500 之后一个候选都不剩、救援窗口压根没开，收尾就是上游那个 500 的公开
			// 包装（502 service_busy），跟成功位结算毫无关系 —— 这条用例曾经这样红过。
			name:        "rescue_success",
			wantSuccess: true,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				setIdleSetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "10")
				upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, hit int32) {
					if hit == 1 {
						http.Error(w, `{"error":{"message":"overloaded","type":"overloaded_error"}}`, http.StatusInternalServerError)
						return
					}
					writeReservationChatSuccess(w)
				})
				// DisableCircuitBreaker：这条渠道按「无熔断渠道」自救（预算在上一步配成 10s），
				// 首发失败后自动救援会重新选到它自己并在下一轮成功。
				createPathTestChannel(t, ctx, "terminal-rescue", outbound.OutboundTypeOpenAIChat, upstream.URL, reservationChatModel, func(ch *dbmodel.Channel) {
					ch.DisableCircuitBreaker = true
				})
				router := newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat)
				rec := runReservationRequest(router, ctx, "/v1/chat/completions", key.APIKey, "", reservationChatBody)
				if rec.Code != http.StatusOK {
					t.Fatalf("救援成功 = %d，want 200: %s", rec.Code, rec.Body.String())
				}
				if got := atomic.LoadInt32(hits); got < 2 {
					t.Fatalf("救援成功必须真的打过两次上游（首发失败 + 救援轮），got %d", got)
				}
			},
		},
		{
			// 异步受理：202 就是「任务被成功接受」，后台作业状态与这条请求无关。
			name:        "async_accept",
			wantSuccess: true,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				setIdleSetting(t, dbmodel.SettingKeyAsyncImageEnabled, "true")
				const asyncModel = "terminal-async-image"
				// 异步提交不在这里打上游：真正出站在后台执行器。
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					t.Errorf("异步提交在受理阶段不该打上游")
					w.WriteHeader(http.StatusOK)
				}))
				t.Cleanup(upstream.Close)
				createPathTestChannel(t, ctx, "terminal-async-image", outbound.OutboundTypeOpenAIChat, upstream.URL, asyncModel, nil)
				router := gin.New()
				router.POST("/v1/images/generations/async", middleware.APIKeyAuth(), func(c *gin.Context) {
					ImagesAsyncSubmit(dbmodel.ImageTaskEndpointGenerations, c)
				})
				body := `{"model":"` + asyncModel + `","prompt":"a cat"}`
				rec := runReservationRequest(router, ctx, "/v1/images/generations/async", key.APIKey, "", body)
				if rec.Code != http.StatusAccepted {
					t.Fatalf("异步提交 = %d，want 202: %s", rec.Code, rec.Body.String())
				}
			},
		},
		{
			// WebSocket 正常终态：握手 101 本身不结算，会话用正常关闭码收场才记成功。
			name:        "ws_normal_terminal",
			wantSuccess: true,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				upstream := newFakeRealtimeUpstream(t, 0,
					func(conn *websocket.Conn) {
						_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created"}`))
					},
					func(conn *websocket.Conn, _ int, _ []byte) {
						_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.done"}`))
					})
				createRawProtocolGroup(t, ctx, upstream.srv.URL, GrokRealtimeDefaultModel, GrokRealtimeDefaultModel, "rt-terminal-key")
				gw, settled := newTerminalRealtimeGateway(t)
				client, resp, err := websocket.DefaultDialer.Dial(realtimeWSURL(gw, ""),
					http.Header{"Authorization": []string{"Bearer " + key.APIKey}})
				if err != nil {
					t.Fatalf("dial gateway: %v (resp=%v)", err, resp)
				}
				_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
				if _, _, err := client.ReadMessage(); err != nil {
					t.Fatalf("client read: %v", err)
				}
				if err := client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create"}`)); err != nil {
					t.Fatalf("client write: %v", err)
				}
				_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
				if _, _, err := client.ReadMessage(); err != nil {
					t.Fatalf("client read: %v", err)
				}
				_ = client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "bye"), time.Now().Add(time.Second))
				_ = client.Close()
				waitTerminalRealtimeSettled(t, settled)
			},
		},
		{
			// response.done 带 status=completed：这是真正的业务终态 —— 正常关闭收场就记成功。
			// （上面 ws_normal_terminal 钉的是「只发 {"type":"response.done"}、没 status」的老写法，
			// 缺省按 completed 算；这条钉的是显式 status 的解析。）
			name:        "ws_response_done_completed",
			wantSuccess: true,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				upstream := newFakeRealtimeUpstream(t, 0,
					func(conn *websocket.Conn) {
						_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created"}`))
					},
					func(conn *websocket.Conn, _ int, _ []byte) {
						_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.done","response":{"id":"resp_terminal_ok","object":"response","status":"completed"}}`))
					})
				runTerminalRealtimeCase(t, ctx, key, upstream, `{"type":"response.create"}`)
			},
		},
		{
			// 只收到 session.created（建立帧）就以 1000 正常关闭（M1 返工中危 2 反例①）：
			// 握手 101、收过帧、正常关闭码三样都齐了，但一次 response.done 都没有 ——
			// 名额归还、成功数不增。
			name:        "ws_session_created_only",
			wantSuccess: false,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				upstream := newFakeRealtimeUpstream(t, 0, func(conn *websocket.Conn) {
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created","session":{"id":"sess_terminal_fixture"}}`))
				}, nil)
				runTerminalRealtimeCase(t, ctx, key, upstream, "")
			},
		},
		{
			// response.failed 之后以 1000 正常关闭（M1 返工中危 2 反例②）：正常关闭码只说明
			// 双方收场干净，不说明业务成功 —— 名额归还、成功数不增。
			name:        "ws_response_failed_then_normal_close",
			wantSuccess: false,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				upstream := newFakeRealtimeUpstream(t, 0,
					func(conn *websocket.Conn) {
						_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.created"}`))
					},
					func(conn *websocket.Conn, _ int, _ []byte) {
						_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.failed","response":{"id":"resp_terminal_fixture","object":"response","status":"failed","status_details":{"error":{"type":"server_error","message":"fixture response failed"}}}}`))
					})
				runTerminalRealtimeCase(t, ctx, key, upstream, `{"type":"response.create"}`)
			},
		},
		{
			// WebSocket 协议失败：握手 101 成功了，但对面没有关闭帧就消失 —— 按未完成归还。
			name:        "ws_abnormal_close",
			wantSuccess: false,
			run: func(t *testing.T, ctx context.Context, key dbmodel.APIKey) {
				upstream := newFakeRealtimeUpstream(t, 0, func(conn *websocket.Conn) {
					// 握手成功之后立刻断 TCP：没有关闭帧，属协议失败/异常断开。
					_ = conn.UnderlyingConn().Close()
				}, nil)
				createRawProtocolGroup(t, ctx, upstream.srv.URL, GrokRealtimeDefaultModel, GrokRealtimeDefaultModel, "rt-terminal-key")
				gw, settled := newTerminalRealtimeGateway(t)
				client, resp, err := websocket.DefaultDialer.Dial(realtimeWSURL(gw, ""),
					http.Header{"Authorization": []string{"Bearer " + key.APIKey}})
				if err != nil {
					t.Fatalf("dial gateway: %v (resp=%v)", err, resp)
				}
				_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
				_, _, _ = client.ReadMessage() // 会话会被对面断开，读到错误是预期
				_ = client.Close()
				waitTerminalRealtimeSettled(t, settled)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			ctx := setupRelayErrorDB(t)
			middleware.ResetRequestLimits()
			t.Cleanup(middleware.ResetRequestLimits)
			// 失败用例要有个确定的上限：自动救援窗口压到 2 秒，测试不会挂几分钟。
			setIdleSetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "2")
			user := seedRequestLimitUser(t, ctx)
			key := seedRequestLimitKey(t, ctx, user.ID, "sk-octopus-terminal-"+tc.name)
			setReservationLimit(t, 1)

			tc.run(t, ctx, key)

			// 探针：同用户 + 同方案（默认方案）的普通 chat。它能不能过，就是用户桶的真实状态。
			probeModel := "terminal-probe-" + tc.name
			probeUpstream, probeHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
				writeReservationChatSuccess(w)
			})
			createPathTestChannel(t, ctx, "terminal-probe-"+tc.name, outbound.OutboundTypeOpenAIChat, probeUpstream.URL, probeModel, nil)
			probeBody := `{"model":"` + probeModel + `","messages":[{"role":"user","content":"hello"}]}`
			probeRouter := newReservationRouter("/v1/chat/completions", inbound.InboundTypeOpenAIChat)
			rec := runReservationRequest(probeRouter, ctx, "/v1/chat/completions", key.APIKey, "", probeBody)
			hits := atomic.LoadInt32(probeHits)
			if tc.wantSuccess {
				if rec.Code != http.StatusTooManyRequests {
					t.Fatalf("这一发应当已经用掉唯一成功位，探针必须 429，got %d: %s", rec.Code, rec.Body.String())
				}
				if hits != 0 {
					t.Fatalf("成功位已满时探针不该到上游，hits = %d", hits)
				}
				return
			}
			if rec.Code != http.StatusOK || hits != 1 {
				t.Fatalf("失败终态不该占成功位，探针必须 200 且真到上游，got %d / hits=%d: %s", rec.Code, hits, rec.Body.String())
			}
		})
	}
}

// runTerminalRealtimeCase 跑一次最小实时会话（M1 返工的实时用例共用）：建 raw-protocol 渠道 →
// 真网关握手 → 读第一条上游帧（session.created）→ clientFrame 非空时再发一帧并读回上游的
// 业务终态帧 → 用 1000 正常关闭收场 → 等 handler 返回（会话终态已经落账）。
//
// 调用方随后打探针就能看出这一发在「用户×方案」成功数上到底记没记。
func runTerminalRealtimeCase(t *testing.T, ctx context.Context, key dbmodel.APIKey, upstream *fakeRealtimeUpstream, clientFrame string) {
	t.Helper()
	createRawProtocolGroup(t, ctx, upstream.srv.URL, GrokRealtimeDefaultModel, GrokRealtimeDefaultModel, "rt-terminal-key")
	gw, settled := newTerminalRealtimeGateway(t)
	client, resp, err := websocket.DefaultDialer.Dial(realtimeWSURL(gw, ""),
		http.Header{"Authorization": []string{"Bearer " + key.APIKey}})
	if err != nil {
		t.Fatalf("dial gateway: %v (resp=%v)", err, resp)
	}
	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := client.ReadMessage(); err != nil {
		t.Fatalf("client read session.created: %v", err)
	}
	if clientFrame != "" {
		if err := client.WriteMessage(websocket.TextMessage, []byte(clientFrame)); err != nil {
			t.Fatalf("client write: %v", err)
		}
		_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := client.ReadMessage(); err != nil {
			t.Fatalf("client read terminal frame: %v", err)
		}
	}
	_ = client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "bye"), time.Now().Add(time.Second))
	_ = client.Close()
	waitTerminalRealtimeSettled(t, settled)
}

// newTerminalRealtimeGateway 起一个真 HTTP 服务（WebSocket 需要 Hijack）：/v1/realtime 挂真
// APIKeyAuth，返回的 settled 在 handler 真正返回（结算已经做完）时关闭。
func newTerminalRealtimeGateway(t *testing.T) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	settled := make(chan struct{})
	engine := gin.New()
	engine.GET("/v1/realtime", middleware.APIKeyAuth(), func(c *gin.Context) {
		GrokRealtimeHandler(c)
		close(settled)
	})
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)
	return srv, settled
}

// waitTerminalRealtimeSettled 等实时 handler 返回：会话终态的结算在它返回前完成，
// 之后再去打探针才是确定的。
func waitTerminalRealtimeSettled(t *testing.T, settled <-chan struct{}) {
	t.Helper()
	select {
	case <-settled:
	case <-time.After(10 * time.Second):
		t.Fatalf("实时会话结束后 handler 没有返回（结算没做完）")
	}
}
