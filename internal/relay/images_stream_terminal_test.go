package relay

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// next-1129b 报告 M2：图片 SSE 的终态与 opener。
//
// 改动前有两个同源缺口：
//   - 下游 HTTP 已经是 200 + text/event-stream（只刷过心跳）时，耗尽候选的终态直接走
//     JSON 错误 writer —— 输出不在任何 SSE 事件里，客户端的流解析器只看到坏帧；
//   - 上游 event: 行在事件确认前就 flush，换候选时前一个渠道的未闭合事件会套到后一条
//     data 上（半个 opener 串家）。
//
// 外加一条基线旧账：图片 SSE 的上游错误事件原本像普通 data 一样原样转发，与
// clientSafeUpstreamMessage 的唯一客户端出口口径冲突。
//
// 四个用例分别钉：仅心跳后耗尽候选、半个 opener 后换家、真内容已发后的失败、
// 上游错误事件打码（客户端只见安全文案，内部日志保留原始诊断）。

// imagesSafeErrorFrameMarker 是带内安全错误帧的判别串（OpenAI error 信封）。
const imagesSafeErrorFrameMarker = `"type":"upstream_error"`

// 用例 1：只刷过心跳、一行真内容都没有，候选耗尽 → 写带内安全错误帧，不写 JSON 错误体。
func TestImagesHeartbeatOnlyExhaustionEndsWithInBandSafeError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRelayFirstTokenTimeoutSwitchChannel, "true")
	// 首字死线 3s、心跳 1s：死线之前必定注入过心跳（下游响应头因此已经开出去），
	// 但一行真内容都没有。
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "3")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")

	stalled, stalledHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		writeImagesFirstTokenStall(w, r)
	})
	channel := createPathTestChannel(t, ctx, "img-heartbeat-only", outbound.OutboundTypeOpenAIChat, stalled.URL, "img-heartbeat-only-model", nil)

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"img-heartbeat-only-model","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	ImagesHandler("/images/generations", c)

	body := rec.Body.String()
	if !strings.Contains(body, string(streamKeepaliveComment)) {
		t.Fatalf("the stream must have been opened by heartbeats before the failure, got %q", body)
	}
	if !strings.Contains(body, `data: {`) || !strings.Contains(body, imagesSafeErrorFrameMarker) {
		t.Fatalf("an opened SSE stream must end with an in-band safe error frame, got %q", body)
	}
	// 旧行为：终态 JSON 错误体直接塞进 SSE 流（octopus 内部信封带 error_code）。
	if strings.Contains(body, "error_code") {
		t.Fatalf("the terminal failure must not write the plain JSON error body into the SSE stream, got %q", body)
	}
	// 安全边界：不带渠道名、不带上游地址。
	if strings.Contains(body, channel.Name) || strings.Contains(body, stalled.URL) {
		t.Fatalf("the in-band error must not leak channel/upstream identity, got %q", body)
	}
	// 一个候选 + 一次同渠道补试（首字超时且没提交），绝不无限重试。
	if got := atomic.LoadInt32(stalledHits); got != 2 {
		t.Fatalf("the only candidate must be dispatched twice (stall + same-channel retry), got %d", got)
	}
}

// 用例 2：上游只发了半个 opener（event: 行，后面没有 data）就沉默 → 换家后下游只能看到
// 新候选自己的事件名，不能套上前一个家的事件名。
func TestImagesHalfOpenerSwitchesWithoutLeakingTheAbandonedEvent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRelayFirstTokenTimeoutSwitchChannel, "true")
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "3")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")

	halfOpener, halfOpenerHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// 只写 event: 外壳，不写 data、不写空行 —— 一个未闭合的 opener。
		_, _ = w.Write([]byte("event: img-candidate-one-opener\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	healthy, healthyHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: image_generation.completed\n" +
			`data: {"type":"image_generation.completed","data":[{"url":"https://upstream.example/img-from-b.png"}]}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})

	createPathTestChannel(t, ctx, "img-half-opener", outbound.OutboundTypeOpenAIChat, halfOpener.URL, "img-half-opener-model", func(ch *dbmodel.Channel) {
		ch.Priority = 1
	})
	createPathTestChannel(t, ctx, "img-half-opener-spare", outbound.OutboundTypeOpenAIChat, healthy.URL, "img-half-opener-model", func(ch *dbmodel.Channel) {
		ch.Priority = 2
	})

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"img-half-opener-model","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	ImagesHandler("/images/generations", c)

	body := rec.Body.String()
	if !strings.Contains(body, "img-from-b.png") {
		t.Fatalf("the switched candidate must serve the request, got %q", body)
	}
	if strings.Contains(body, "img-candidate-one-opener") {
		t.Fatalf("the abandoned candidate's half opener must never reach the client, got %q", body)
	}
	if !strings.Contains(body, "event: image_generation.completed") {
		t.Fatalf("the served candidate's own opener must be preserved, got %q", body)
	}
	if got := atomic.LoadInt32(halfOpenerHits); got != 1 {
		t.Fatalf("the half-opener candidate must be dispatched exactly once, got %d", got)
	}
	if got := atomic.LoadInt32(healthyHits); got != 1 {
		t.Fatalf("the spare candidate must be dispatched exactly once, got %d", got)
	}
}

// 用例 3：真内容已经发给客户端后上游停摆 → 不换家，但流必须以带内安全错误收尾
// （否则客户端只能一直等到超时）。
func TestImagesCommittedFailureEndsWithSafeFrame(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	// 内容马上到，切流的是上游空闲钟；关掉心跳让正文只由真内容 + 终态帧构成。
	setIdleSetting(t, dbmodel.SettingKeyRelayFirstTokenTimeoutSwitchChannel, "true")
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "1")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	stalled, stalledHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`data: {"type":"image_generation.partial_image","b64_json":"PARTIAL-IMAGE-BYTES"}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // 已吐字然后沉默，连接不断
	})
	spare, spareHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		writeImagesSSECompleted(w, "https://upstream.example/img-must-not-be-used.png")
	})

	createPathTestChannel(t, ctx, "img-committed-fail", outbound.OutboundTypeOpenAIChat, stalled.URL, "img-committed-fail-model", func(ch *dbmodel.Channel) {
		ch.Priority = 1
	})
	createPathTestChannel(t, ctx, "img-committed-fail-spare", outbound.OutboundTypeOpenAIChat, spare.URL, "img-committed-fail-model", func(ch *dbmodel.Channel) {
		ch.Priority = 2
	})

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"img-committed-fail-model","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	ImagesHandler("/images/generations", c)

	body := rec.Body.String()
	if !strings.Contains(body, "PARTIAL-IMAGE-BYTES") {
		t.Fatalf("content already handed to the caller must be preserved, got %q", body)
	}
	if !strings.Contains(body, imagesSafeErrorFrameMarker) {
		t.Fatalf("a committed stream that fails must end with an in-band safe error frame, got %q", body)
	}
	if !strings.Contains(body, "upstream stream failed") {
		t.Fatalf("the terminal frame must carry the fixed safe message, got %q", body)
	}
	// 内部错误码不回客户端（那是日志口径）。
	if strings.Contains(body, "moxia_upstream_stream_timeout") {
		t.Fatalf("the internal error code must stay internal, got %q", body)
	}
	if got := atomic.LoadInt32(stalledHits); got != 1 {
		t.Fatalf("a committed stream must be dispatched exactly once, got %d", got)
	}
	if got := atomic.LoadInt32(spareHits); got != 0 {
		t.Fatalf("a committed stream must never switch channels, but the spare was dispatched %d time(s)", got)
	}
}

// 用例 4：上游错误事件只把 clientSafeUpstreamMessage 打码后的安全文案发给客户端，
// 管理员日志保留诊断文本，但遮蔽渠道自己的上游凭据。
func TestImagesUpstreamErrorEventIsRedactedForTheClient(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	// 捕获管理员日志，验证同一条诊断的保留与遮蔽。
	core, recorded := observer.New(zapcore.DebugLevel)
	previousLogger := log.Logger
	log.Logger = zap.New(core).Sugar()
	t.Cleanup(func() { log.Logger = previousLogger })

	const upstreamKey = "sk-path-test"
	var upstreamURL string
	upstream, upstreamHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: error\n" +
			`data: {"error":{"message":"upstream rejected the key ` + upstreamKey + ` for ` + upstreamURL + `/v1","type":"invalid_request_error"}}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})
	upstreamURL = upstream.URL
	createPathTestChannel(t, ctx, "img-error-event", outbound.OutboundTypeOpenAIChat, upstreamURL, "img-error-event-model", nil)

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"img-error-event-model","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	ImagesHandler("/images/generations", c)

	body := rec.Body.String()
	if !strings.Contains(body, imagesSafeErrorFrameMarker) {
		t.Fatalf("an upstream error event must reach the client as a safe error frame, got %q", body)
	}
	if strings.Contains(body, upstreamKey) {
		t.Fatalf("the platform's upstream key must never reach the client, got %q", body)
	}
	if strings.Contains(body, upstreamURL) {
		t.Fatalf("the upstream address must never reach the client, got %q", body)
	}
	if !strings.Contains(body, "[已省略]") {
		t.Fatalf("the client message must be the redacted one (with the omission marker), got %q", body)
	}
	if got := atomic.LoadInt32(upstreamHits); got != 1 {
		t.Fatalf("the error event is the upstream's answer: it must be dispatched exactly once, got %d", got)
	}

	// 占位符必须出现在渠道 key 的位置；其它位置的占位符不能让测试误过。
	var found bool
	for _, entry := range recorded.All() {
		message := entry.Message
		if !strings.Contains(message, "images upstream stream error event") {
			continue
		}
		found = true
		if strings.Contains(message, upstreamKey) {
			t.Fatal("the internal log must not contain the channel key")
		}
		if !strings.Contains(message, "upstream rejected the key [已省略] for ") {
			t.Fatalf("the internal log must preserve the diagnostic with the channel key masked in place: %s", message)
		}
	}
	if !found {
		t.Fatal("the internal log must record the upstream error event")
	}
}

// Fusion 四轮中危 2：1 MiB 以上的合法大图片事件必须完整下发（上限与读取器同为 32 MiB）。
func TestImagesSSELargeLegitDataEventIsDelivered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	const modelName = "img-large-legit-model"
	// 2 MiB 的合法 base64 载荷：旧 1 MiB 帧上限会误杀，32 MiB 下必须完整透传。
	big := strings.Repeat("a", 2<<20)
	upstream, _ := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"type":"image_generation.completed","data":[{"b64_json":"` + big + `"}]}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})
	createPathTestChannel(t, ctx, "img-large-legit", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.5})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-large-legit-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"a cat","stream":true,"n":1,"response_format":"b64_json"}`)
	c.Set("user_id", user.ID)
	ImagesHandler("/images/generations", c)

	if !strings.Contains(rec.Body.String(), big) {
		t.Fatalf("a legit 2 MiB data event must be delivered in full, body len=%d", len(rec.Body.String()))
	}
}
