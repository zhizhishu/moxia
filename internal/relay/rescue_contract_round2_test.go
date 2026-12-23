package relay

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// 本文件是 MX3 修复轮 A（救援与对外报错）的验收：A06 绝对 Retry-After、A07 最后一次机会
// 收紧、A12+B05 首拍同步与写失败反馈、A13+C13 只在真实派发时计轮、B03 统一报错默认档、
// B04 非流 JSON 保活后的统一错误体、B06 心跳前写 request-id 与 Gemini 原生错误形状、
// B07 管理员取消不等于客户端断开、B10 终帧标记以真实写成功为准。
// 端到端一律注入零抖动，让退避下限可以被精确断言；假上游只用回环 httptest。

// --- A06：Retry-After 在收到时换算成绝对 not-before ---

func TestRescueSchedulerUpstreamNotBeforeIsAbsolute(t *testing.T) {
	withZeroRescueJitter(t)
	S := time.Unix(1_700_000_000, 0)
	newScheduler := func() *rescueScheduler {
		scheduler := newRescueScheduler(time.Time{})
		scheduler.setWindow(30*time.Second, true)
		scheduler.begin(S)
		return scheduler
	}
	// 上游在 S 时刻回了 Retry-After: 6，收到时钉成绝对 not-before = S+6s。
	scheduler := newScheduler()
	scheduler.noteUpstreamRetryAfter(6*time.Second, S)
	// 扫描候选/重新选组花了 4s：只剩 2s，不能又变成 now+6s。
	decision := scheduler.next(rescueScheduleInput{Now: S.Add(4 * time.Second)})
	if !decision.Dispatch || decision.Wait != 2*time.Second {
		t.Fatalf("decision = %+v, want a 2s wait (absolute not-before S+6s, not now+6s)", decision)
	}
	// 同一个下限被再次读到（重选组失败重入）不得延长：两次决策得到同一份剩余等待。
	reentry := newScheduler()
	reentry.noteUpstreamRetryAfter(6*time.Second, S)
	first := reentry.next(rescueScheduleInput{Now: S.Add(4 * time.Second)})
	second := reentry.next(rescueScheduleInput{Now: S.Add(4 * time.Second)})
	if first.Wait != 2*time.Second || second.Wait != 2*time.Second {
		t.Fatalf("re-entry re-based the floor: first=%v second=%v, want both 2s", first.Wait, second.Wait)
	}
	// 多次记录取更晚的那个（不同错误真的要求更晚），且到点之后不再有剩余。
	reentry.noteUpstreamRetryAfter(2*time.Second, S)
	if got := reentry.upstreamRemaining(S.Add(5 * time.Second)); got != time.Second {
		t.Fatalf("a shorter later hint must not shorten the pinned floor, remaining = %v", got)
	}
	if got := reentry.upstreamRemaining(S.Add(7 * time.Second)); got != 0 {
		t.Fatalf("an expired floor must report no remaining wait, got %v", got)
	}
}

// --- A07：最后一次等待收紧进窗口 ---

func TestRescueSchedulerFinalAttemptTightensIntoWindow(t *testing.T) {
	withZeroRescueJitter(t)
	S := time.Unix(1_700_000_000, 0)
	cases := []struct {
		name     string
		window   time.Duration
		elapsed  time.Duration
		retryAft time.Duration
		wantWait time.Duration
		wantStop rescueStopReason
	}{
		// 剩余 1.5s（≥500ms）：名义退避 2s 会越过 D，收紧到 D-200ms 再发最后一次。
		{name: "tightened into the window", window: 3 * time.Second, elapsed: 1500 * time.Millisecond, wantWait: 1300 * time.Millisecond},
		// 剩余 300ms（<500ms）：没有最后一次机会，直接收尾。
		{name: "no room for a final attempt", window: 3 * time.Second, elapsed: 2700 * time.Millisecond, wantStop: rescueStopWindowExhausted},
		// 上游 Retry-After 落在 D 之后：仍然不发（不被收紧口径破例）。
		{name: "upstream floor past the deadline", window: 3 * time.Second, elapsed: 1500 * time.Millisecond, retryAft: 5 * time.Second, wantStop: rescueStopRetryAfterLate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scheduler := newRescueScheduler(time.Time{})
			scheduler.setWindow(tc.window, true)
			scheduler.begin(S)
			// 名义退避推到第 3 轮（2s），才能真的「越过」D 而落到收紧分支。
			scheduler.decisionSeq = 2
			decision := scheduler.next(rescueScheduleInput{Now: S.Add(tc.elapsed), RetryAfter: tc.retryAft})
			if tc.wantStop != "" {
				if decision.Dispatch || decision.StopReason != tc.wantStop {
					t.Fatalf("decision = %+v, want a stop with reason %q", decision, tc.wantStop)
				}
				return
			}
			if !decision.Dispatch || decision.Wait != tc.wantWait {
				t.Fatalf("decision = %+v, want a dispatch after %v (D-200ms)", decision, tc.wantWait)
			}
			if !scheduler.dispatchable(S.Add(tc.elapsed).Add(decision.Wait)) {
				t.Fatal("the tightened final attempt must still land before the deadline")
			}
		})
	}
}

// --- A13 + C13：轮次只在真实派发时 +1 ---

func TestRescueSchedulerRoundsCountOnlyRealDispatches(t *testing.T) {
	withZeroRescueJitter(t)
	S := time.Unix(1_700_000_000, 0)
	scheduler := newRescueScheduler(time.Time{})
	scheduler.setWindow(30*time.Second, true)
	scheduler.begin(S)

	// 决策（还要等 500ms）不是一轮派发。
	decision := scheduler.next(rescueScheduleInput{Now: S})
	if !decision.Dispatch || decision.Wait != rescueBaseWait {
		t.Fatalf("decision = %+v, want the 500ms base wait", decision)
	}
	if scheduler.rounds != 0 {
		t.Fatalf("a waiting round counted as a dispatch: rounds = %d", scheduler.rounds)
	}
	// 真的发出上游请求才 +1。
	scheduler.noteDispatch()
	if scheduler.rounds != 1 {
		t.Fatalf("rounds = %d after one real dispatch, want 1", scheduler.rounds)
	}
	// 下一轮退避独立按决策序号推进（1s），而不是重复 500ms。
	next := scheduler.next(rescueScheduleInput{Now: S.Add(rescueBaseWait)})
	if !next.Dispatch || next.Wait != time.Second {
		t.Fatalf("decision = %+v, want the 1s second-round wait", next)
	}
	if scheduler.rounds != 1 {
		t.Fatalf("a decision without a real dispatch must not bump rounds: %d", scheduler.rounds)
	}
	// 档内没有可派发目标：不算一轮，也不推进退避。
	stop := scheduler.next(rescueScheduleInput{Now: S.Add(2 * time.Second), PlanMembersOnly: true, PlanRetryable: false})
	if stop.Dispatch || stop.StopReason != rescueStopNoTarget {
		t.Fatalf("decision = %+v, want a no-target stop", stop)
	}
	if scheduler.rounds != 1 {
		t.Fatalf("a stop without a real dispatch must not bump rounds: %d", scheduler.rounds)
	}
}

// --- B03：统一报错默认档 ---

func TestResolveUpstreamErrorBodyModeDefaultsToUnified(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		readErr error
		want    string
	}{
		{name: "setting read failure", readErr: errors.New("db is down"), want: dbmodel.UpstreamErrorBodyModeUnified},
		{name: "legacy octal value", value: dbmodel.LegacyUpstreamErrorBodyModeOctopusStandard, want: dbmodel.UpstreamErrorBodyModeUnified},
		{name: "unknown value", value: "whatever", want: dbmodel.UpstreamErrorBodyModeUnified},
		{name: "missing value", value: "", want: dbmodel.UpstreamErrorBodyModeUnified},
		{name: "explicit unified", value: "unified", want: dbmodel.UpstreamErrorBodyModeUnified},
		{name: "explicit redacted", value: "redacted_upstream", want: "redacted_upstream"},
		{name: "explicit custom message", value: "custom_message", want: "custom_message"},
		{name: "explicit moxia standard", value: dbmodel.UpstreamErrorBodyModeMoxiaStandard, want: dbmodel.UpstreamErrorBodyModeMoxiaStandard},
		{name: "padded explicit redacted", value: " redacted_upstream ", want: "redacted_upstream"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveUpstreamErrorBodyMode(tc.value, tc.readErr); got != tc.want {
				t.Fatalf("resolveUpstreamErrorBodyMode(%q, %v) = %q, want %q", tc.value, tc.readErr, got, tc.want)
			}
		})
	}
}

// TestExplicitLegacyBodyModeKeepsUpstreamStatus 是 B03 的 wire 侧：显式设成旧档时上游状态码
// 照旧透出（兼容），默认档则是统一 503 + request id。
func TestExplicitLegacyBodyModeKeepsUpstreamStatus(t *testing.T) {
	cases := []struct {
		name       string
		mode       string
		wantStatus int
	}{
		{name: "unified default", wantStatus: http.StatusServiceUnavailable},
		{name: "explicit redacted", mode: "redacted_upstream", wantStatus: http.StatusTooManyRequests},
		{name: "explicit custom", mode: "custom_message", wantStatus: http.StatusTooManyRequests},
		{name: "explicit standard", mode: dbmodel.UpstreamErrorBodyModeMoxiaStandard, wantStatus: http.StatusTooManyRequests},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			if tc.mode != "" {
				unifiedRelaySetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, tc.mode)
			}
			// 关掉自动救援，终态立即落地。
			unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "0")
			upstream := newAlwaysFailUpstream(t, http.StatusTooManyRequests, `{"error":{"message":"slow down"}}`)
			newAnthropicRescueChannel(t, upstream.srv.URL)

			srv := newUnifiedRelayServer(t, inbound.InboundTypeAnthropic, "/v1/messages")
			resp, body := postUnifiedRelay(t, srv.URL+"/v1/messages",
				`{"model":"request-model","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"body-mode-`+tc.name+`"}]}`)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%q)", resp.StatusCode, tc.wantStatus, body)
			}
			if tc.wantStatus == http.StatusServiceUnavailable {
				// Anthropic uses error.type, not the OpenAI error.code field.
				var wire struct {
					Type  string `json:"type"`
					Error struct {
						Type    string `json:"type"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal([]byte(body), &wire); err != nil || wire.Type != "error" || wire.Error.Type != "overloaded_error" {
					t.Fatalf("want an Anthropic overloaded_error envelope: err=%v body=%q", err, body)
				}
				if id := resp.Header.Get("request-id"); id == "" || !strings.Contains(wire.Error.Message, "(request id: "+id+")") {
					t.Fatalf("the unified failure must carry its request id, header=%q body=%q", id, body)
				}
			}
		})
	}
}

// --- B06：心跳前先写 request-id 头 ---

func TestStreamingHeartbeatCarriesRequestIDHeader(t *testing.T) {
	setupRescueDeadlineDB(t)
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "0")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 首个业务字节之前先静默一个心跳间隔：下游第一条字节由数据循环心跳写出。
		time.Sleep(1500 * time.Millisecond)
		_, _ = w.Write([]byte(chatContentEvent("HEARTBEAT-FIRST")))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(func() {
		upstream.CloseClientConnections()
		upstream.Close()
	})
	newRescueChannel(t, upstream.URL)

	srv := newUnifiedRelayServer(t, inbound.InboundTypeOpenAIChat, "/v1/chat/completions")
	resp, reader := openRelayStream(t, srv.URL+"/v1/chat/completions",
		`{"model":"request-model","stream":true,"messages":[{"role":"user","content":"heartbeat-headers"}]}`)

	if got := resp.Header.Get("request-id"); got == "" {
		t.Fatalf("the first streaming heartbeat must be preceded by the request-id header, headers=%v", resp.Header)
	}
	if got, want := resp.Header.Get("x-request-id"), resp.Header.Get("request-id"); got != want {
		t.Fatalf("both protocol headers must carry the same id: request-id=%q x-request-id=%q", want, got)
	}
	first, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read the first downstream line: %v", err)
	}
	if strings.TrimSpace(first) != ":" {
		t.Fatalf("the first downstream byte must be the comment heartbeat, got %q", first)
	}
	if body := readAllWithTimeout(t, reader, 20*time.Second); !strings.Contains(body, "HEARTBEAT-FIRST") {
		t.Fatalf("the recovered content must still arrive, body=%q", body)
	}
}

// --- B06：已提交流上的错误帧按入站协议 ---

func TestCommittedInbandErrorUsesInboundProtocol(t *testing.T) {
	cases := []struct {
		name     string
		inbound  inbound.InboundType
		jsonFact bool
		want     []string
		notWant  []string
	}{
		{
			name: "chat", inbound: inbound.InboundTypeOpenAIChat,
			want:    []string{`"code":"service_unavailable"`, `"type":"server_error"`, "data: [DONE]"},
			notWant: []string{"event: error", "event: response.failed"},
		},
		{
			name: "responses", inbound: inbound.InboundTypeOpenAIResponse,
			want:    []string{"event: response.failed", `"status":"failed"`, "data: [DONE]"},
			notWant: []string{"event: error"},
		},
		{
			name: "anthropic", inbound: inbound.InboundTypeAnthropic,
			want:    []string{"event: error", `"type":"overloaded_error"`},
			notWant: []string{"data: [DONE]", `"type":"upstream_error"`},
		},
		{
			// Gemini 原生流只认原生错误形状（上游自己也是这个），绝不能写成 Chat 信封。
			name: "gemini native", inbound: inbound.InboundTypeGemini,
			want:    []string{"data: {", `"code":503`, `"status":"UNAVAILABLE"`, `"message":"boom"`},
			notWant: []string{"event: error", "data: [DONE]", `"type":"upstream_error"`},
		},
		{
			// 非流式的 JSON body 已经被换行保活提交：只能追加 JSON 错误体（含 request id），
			// 事实来自 gin 上下文（竞速的 racer 各持一份 relayRequest 副本，B04）。
			name: "non-stream json body", inbound: inbound.InboundTypeOpenAIChat, jsonFact: true,
			want:    []string{`"code":"service_unavailable"`, `"request_id":"`},
			notWant: []string{"data:", "event:", "[DONE]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
			requestID := formatRelayRequestID(ensureRelayRequestLogID(c))
			_, _ = c.Writer.Write([]byte(":\n\n")) // 模拟已提交的响应头
			h := &relayHandlerPhases{c: c, inboundType: tc.inbound, requestModel: "public-model", req: &relayRequest{c: c}}
			if tc.jsonFact {
				c.Set(nonStreamJSONKeepaliveContextKey, true)
			}
			if ok := h.writeCommittedInbandError(publicFailureStatus, "server_error", publicFailureCode, "boom"); !ok {
				t.Fatalf("the terminal frame must report a real successful write")
			}
			body := rec.Body.String()
			for _, want := range tc.want {
				// 竞速/JSON 保活两个分支的 request_id 用同一个持久日志 ID。
				if want == `"request_id":"` {
					want += requestID
				}
				if !strings.Contains(body, want) {
					t.Fatalf("body is missing %q: %q", want, body)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(body, notWant) {
					t.Fatalf("body must not contain %q: %q", notWant, body)
				}
			}
		})
	}
}

// --- B04：非流强制聚合路径的终态错误体 ---

func TestNonStreamForcedAggregationFailureWritesJSONError(t *testing.T) {
	cases := []struct {
		name        string
		keepalive   string
		wantStatus  int
		wantJSONErr bool
	}{
		// 已经写出换行保活：头已提交成 200，终态必须是带 request id 的 JSON 错误体。
		{name: "committed by keepalive", keepalive: "1", wantStatus: http.StatusOK, wantJSONErr: true},
		// 一个字节都没提前写：仍然是真实的 503。
		{name: "no pre-written byte", keepalive: "0", wantStatus: http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupRescueDeadlineDB(t)
			unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, tc.keepalive)
			unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "2")
			withAutoRescueCap(t, 2*time.Second)
			withZeroRescueJitter(t)

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// 上游被强制流式（Anthropic 渠道），回 200 + SSE 却一个事件都不给就结束。
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				time.Sleep(1300 * time.Millisecond)
			}))
			t.Cleanup(func() {
				upstream.CloseClientConnections()
				upstream.Close()
			})
			newAnthropicRescueChannel(t, upstream.URL)

			srv := newUnifiedRelayServer(t, inbound.InboundTypeAnthropic, "/v1/messages")
			resp, body := postUnifiedRelay(t, srv.URL+"/v1/messages",
				`{"model":"request-model","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"forced-aggregate-fail"}]}`)

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%q)", resp.StatusCode, tc.wantStatus, body)
			}
			if !tc.wantJSONErr {
				if strings.Contains(body, "data:") || strings.Contains(body, "event:") {
					t.Fatalf("a non-stream body must never carry SSE frames, got %q", body)
				}
				return
			}
			// 头已提交：body 仍是「前导空白 + 一个合法 JSON 错误对象」，且带同一个 request id。
			trimmed := strings.TrimLeft(body, "\n\r\t ")
			var parsed struct {
				Error struct {
					Code      string `json:"code"`
					RequestID string `json:"request_id"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
				t.Fatalf("the committed JSON body must be one valid error object, got %q: %v", body, err)
			}
			if parsed.Error.Code == "" {
				t.Fatalf("the committed JSON error body must carry a public code, got %q", body)
			}
			if strings.Contains(trimmed, "data:") || strings.Contains(trimmed, "event:") {
				t.Fatalf("no SSE frame may be spliced into the JSON body, got %q", body)
			}
			header := resp.Header.Get("request-id")
			if header == "" || parsed.Error.RequestID != header {
				t.Fatalf("the JSON error must carry the same request id as the header: header=%q body=%q", header, body)
			}
		})
	}
}

// --- A12 + B05：首拍同步写出、写失败反馈 ---

func TestRescueFirstHeartbeatIsWrittenBeforeTheNextDispatch(t *testing.T) {
	setupRescueDeadlineDB(t)
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "8")
	withAutoRescueCap(t, 8*time.Second)
	withZeroRescueJitter(t)

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			// 首个可救失败：要求 2s 后再来，留出「首拍 vs 下一发」的观察窗口。
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(chatContentEvent("AFTER-HEARTBEAT")))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(func() {
		upstream.CloseClientConnections()
		upstream.Close()
	})
	newRescueChannel(t, upstream.URL)

	srv := newUnifiedRelayServer(t, inbound.InboundTypeOpenAIChat, "/v1/chat/completions")
	startedAt := time.Now()
	resp, reader := openRelayStream(t, srv.URL+"/v1/chat/completions",
		`{"model":"request-model","stream":true,"messages":[{"role":"user","content":"first-beat-sync"}]}`)
	handshake := time.Since(startedAt)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the rescue handshake must commit a real 200, got %d", resp.StatusCode)
	}

	// 首拍是在救援确认的那一刻同步写出的：客户端拿到响应头时，第二次上游派发还没发生。
	if got := hits.Load(); got != 1 {
		t.Fatalf("the response head arrived after %d upstream dispatches; the first beat must be written before the wait", got)
	}
	if handshake > 1500*time.Millisecond {
		t.Fatalf("the rescue handshake took %s; the first heartbeat must be written synchronously, not after the backoff", handshake)
	}
	first, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read the first downstream line: %v", err)
	}
	if strings.TrimSpace(first) != ":" {
		t.Fatalf("the first downstream byte must be the rescue comment heartbeat, got %q", first)
	}
	if body := readAllWithTimeout(t, reader, 20*time.Second); !strings.Contains(body, "AFTER-HEARTBEAT") {
		t.Fatalf("the rescued content must still be delivered, body=%q", body)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected exactly one rescue dispatch, got %d upstream hits", got)
	}
}

// failingResponseWriter 让首拍写失败（模拟客户端已断开）。
type failingResponseWriter struct {
	header http.Header
}

func (w *failingResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *failingResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("connection reset by peer")
}
func (w *failingResponseWriter) WriteHeader(int) {}
func (w *failingResponseWriter) Flush()          {}

func TestRescueFirstHeartbeatWriteFailureIsReported(t *testing.T) {
	setupRescueDeadlineDB(t)
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")

	newStreamingPhases := func(w http.ResponseWriter) *relayHandlerPhases {
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
		stream := true
		return &relayHandlerPhases{
			c:   c,
			req: &relayRequest{c: c, internalRequest: &transformerModel.InternalLLMRequest{Stream: &stream}},
		}
	}

	healthy := newStreamingPhases(httptest.NewRecorder())
	if !healthy.ensureRescueCommitKeepalive() {
		t.Fatal("a writable writer must confirm the first heartbeat")
	}
	healthy.stopInterventionKeepalive()

	broken := newStreamingPhases(&failingResponseWriter{})
	if broken.ensureRescueCommitKeepalive() {
		t.Fatal("a failed first-heartbeat write must be reported back (the client is gone)")
	}
	if broken.stopInterventionKeepalive != nil {
		t.Fatal("a failed first heartbeat must not start the continuation loop")
	}
}

// --- A13 + C13：真实派发轮次与实时页同口径 ---

func TestRescueRoundsMatchRealDispatches(t *testing.T) {
	ctx, _, key, _, _ := tierRelayFixture(t)
	enableAutomaticRescue(t)
	withZeroRescueJitter(t)
	withAutoRescueCap(t, 3*time.Second)
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)
	// resetRequestStateForTest 会把终态保留期置 0；这里要把终态行留在实时视图里，
	// 才能在请求结束后读到救援轮次。
	withFinishedRetentionForTest(t, 45)

	const upstreamModel = "rounds-match-upstream"
	upstream, stamps := rescueSchedulerUpstream(t, -1, http.StatusTooManyRequests, "", tierRequestModel)
	member := rescueSchedulerTierChannel(t, ctx, upstream.URL, "rounds-match", tierRequestModel, upstreamModel, dbmodel.CircuitModeDirect)
	withAccessRouteToChannels(t, ctx, tierRequestModel, upstreamModel, member)

	rec := postRequestLimitGate(t, tierChatRouter(), tierChatPath, key.APIKey, tierChatBody)
	if rec.Code == http.StatusOK {
		t.Fatalf("an always-failing member must not end as 200: %q", rec.Body.String())
	}
	dispatches := len(stamps())
	if dispatches < 2 {
		t.Fatalf("expected the member to be re-dispatched inside the window, got %d dispatches", dispatches)
	}
	states := GetRequestStateSnapshot()
	if len(states) != 1 {
		t.Fatalf("expected exactly one retained request state, got %d", len(states))
	}
	// 首尝不算救援轮：救援轮次必须等于真实的多余派发次数（等待/建迭代器都不算）。
	if got, want := states[0].RescueRounds, dispatches-1; got != want {
		t.Fatalf("rescue rounds = %d, want %d real rescue dispatches", got, want)
	}
}

// --- B07：管理员取消 ≠ 客户端断开 ---

func TestClientGoneVsAdminCancel(t *testing.T) {
	// 没有控制面取消事实时，relayStop 看到的取消就是客户端真的走了：直接退出，不补写终帧。
	client := &relayHandlerPhases{req: &relayRequest{}}
	if !client.clientGoneTerminal() {
		t.Fatal("a real client disconnect must exit the handler without writing a terminal")
	}
	// 管理员在实时页取消、客户端仍在线：必须走统一失败终态，而不是心跳后 EOF。
	flagged := &atomic.Bool{}
	flagged.Store(true)
	admin := &relayHandlerPhases{req: &relayRequest{}, adminCanceled: flagged}
	if admin.clientGoneTerminal() {
		t.Fatal("an operator cancel must reach the unified failure terminal")
	}
	if admin.lastErr != errAdminCanceled {
		t.Fatalf("operator cancel terminal = %v, want errAdminCanceled", admin.lastErr)
	}
	if !admin.rescueExpired {
		t.Fatal("an operator cancel must not fall through to the original-group fallback")
	}
}

func TestAdminCancelGivesOnlineClientUnifiedTerminal(t *testing.T) {
	setupRescueDeadlineDB(t)
	enableAutomaticRescue(t)
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")
	unifiedRelaySetting(t, dbmodel.SettingKeyRelayNoBreakerRetryBudgetSec, "8")
	withAutoRescueCap(t, 8*time.Second)
	withZeroRescueJitter(t)
	resetRequestStateForTest()
	t.Cleanup(resetRequestStateForTest)

	upstream := newAlwaysFailUpstream(t, http.StatusTooManyRequests, `{"error":{"message":"slow down"}}`)
	newRescueChannel(t, upstream.srv.URL)

	srv := newUnifiedRelayServer(t, inbound.InboundTypeOpenAIChat, "/v1/chat/completions")
	resp, reader := openRelayStream(t, srv.URL+"/v1/chat/completions",
		`{"model":"request-model","stream":true,"messages":[{"role":"user","content":"admin-cancel-terminal"}]}`)

	// 救援心跳已经提交 200：客户端仍在线，此时管理员在实时页取消。
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("read the rescue heartbeat line: %v", err)
	}
	states := GetRequestStateSnapshot()
	if len(states) != 1 || states[0].Status != "running" {
		t.Fatalf("unexpected live states: %+v", states)
	}
	if err := CancelRunningRequest(states[0].ID, states[0].StartedAt); err != nil {
		t.Fatalf("cancel the running request: %v", err)
	}
	body := readAllWithTimeout(t, reader, 20*time.Second)
	if strings.TrimSpace(body) == "" {
		t.Fatal("an operator cancel left the online client with heartbeats and EOF; it must get a failure terminal")
	}
	if !strings.Contains(body, `"error"`) {
		t.Fatalf("the operator cancel must be delivered as an in-band error frame, body=%q", body)
	}
	if !strings.Contains(body, publicFailureCode) {
		t.Fatalf("an operator cancel must project the unified public code, body=%q", body)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the committed stream must stay HTTP 200, got %d", resp.StatusCode)
	}
}

// --- 共用小工具 ---

// openRelayStream 打开一条真实下行流（读到响应头就返回），供增量断言使用。
func openRelayStream(t *testing.T, url, body string) (*http.Response, *bufio.Reader) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build relay request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("post relay: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp, bufio.NewReader(resp.Body)
}

// readAllWithTimeout 读完剩余响应体，超时即判失败（避免 handler 不返回时把测试挂死）。
func readAllWithTimeout(t *testing.T, r io.Reader, timeout time.Duration) string {
	t.Helper()
	type result struct {
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		payload, err := io.ReadAll(r)
		done <- result{body: string(payload), err: err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("read relay body: %v", res.err)
		}
		return res.body
	case <-time.After(timeout):
		t.Fatalf("relay did not finish within %s", timeout)
		return ""
	}
}
