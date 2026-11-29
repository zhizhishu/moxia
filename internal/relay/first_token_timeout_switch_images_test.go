package relay

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
	"github.com/gin-gonic/gin"
)

// next-1129b 第 2 件：图片端点接入统一裁判（SWE-2 中危）。
//
// 判定与主链一字不差（relay.go attempt 失败分支 → judgeFailureEvidence），差别只在
// 「committed 分界」这颗子弹是从哪来的：
//   - 流式：proxySSE 把第一行**真上游内容**写下去时才上报 recordDownstreamCommit；
//     注入的 keepalive 注释 (":\n\n") 会写下游、会让 c.Writer.Written()==true，但它不是
//     内容，不构成提交——这正是改动前图片路径「只吐过心跳就被判成已提交、于是永远换不成
//     候选」的那处口径错位；
//   - 非流式：响应体真写出字节即提交（这条路径没有心跳）。
//
// 三个用例钉三件事：
//   1. 首字超时未提交 + 还有别的候选 → 换过去并成功（且心跳确实注入过，证明不是靠
//      "没写过字节"侥幸通过）；
//   2. 首字超时未提交 + 没有别的候选 → 在当前渠道再试一次并成功（主链同口径：主链由
//      300s 自动救援重打同一候选，图片链没有救援循环，所以补一轮）；
//   3. 已吐字（已提交）后断流 → 不换渠道，保住已经发给客户端的内容。

// writeImagesFirstTokenStall 模拟「上游收下图片请求、回了响应头、然后在首字死线之前一直
// 不出内容也不挂断」——首字超时的现场。
func writeImagesFirstTokenStall(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	<-r.Context().Done()
}

// writeImagesSSECompleted 写一段正常的 Images SSE 流：一个带图片地址的完成事件，然后收流。
func writeImagesSSECompleted(w http.ResponseWriter, imageURL string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`data: {"type":"image_generation.completed","data":[{"url":"` + imageURL + `"}]}` + "\n\n"))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// 用例 1：首字超时未提交 + 还有别的候选 → 换候选，两家上游各只打 1 次。
func TestImagesFirstTokenTimeoutSwitchesToNextCandidate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	// 固定优先填充：候选顺序 = 渠道优先级，测试才能确定「先打谁」。
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRelayFirstTokenTimeoutSwitchChannel, "true")
	// 首字死线 3s、心跳 1s：死线之前必定注入过至少一次心跳（tick 1 ~1s、tick 2 ~2s），
	// 也就是「下游确实写过字节」，但一行真内容都没有。
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "3")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")

	stalled, stalledHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		writeImagesFirstTokenStall(w, r)
	})
	healthy, healthyHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		writeImagesSSECompleted(w, "https://upstream.example/img-from-b.png")
	})

	createPathTestChannel(t, ctx, "img-ftt-stalled", outbound.OutboundTypeOpenAIChat, stalled.URL, "img-ftt-model", func(ch *dbmodel.Channel) {
		ch.Priority = 1
	})
	createPathTestChannel(t, ctx, "img-ftt-healthy", outbound.OutboundTypeOpenAIChat, healthy.URL, "img-ftt-model", func(ch *dbmodel.Channel) {
		ch.Priority = 2
	})

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"img-ftt-model","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	ImagesHandler("/images/generations", c)

	if rec.Code != http.StatusOK {
		t.Fatalf("the healthy candidate must serve the request, got %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "img-from-b.png") {
		t.Fatalf("the switched candidate's image must reach the caller, got %q", body)
	}
	// 可证伪点：心跳已经写进下游（旧口径 c.Writer.Written()==true → 判成已提交、不再换候选），
	// 但这不构成提交，所以照样换。
	if !strings.Contains(body, string(streamKeepaliveComment)) {
		t.Fatalf("the pre-content keepalive comment must have been flushed before the deadline, got %q", body)
	}
	if got := atomic.LoadInt32(stalledHits); got != 1 {
		t.Fatalf("the stalled upstream must be dispatched exactly once, got %d", got)
	}
	if got := atomic.LoadInt32(healthyHits); got != 1 {
		t.Fatalf("the healthy upstream must be dispatched exactly once, got %d", got)
	}
}

// 用例 2：首字超时未提交 + 没有别的候选 → 在当前渠道重试（不是直接把错误甩给客户端）。
func TestImagesFirstTokenTimeoutWithoutAnotherCandidateRetriesSameChannel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRelayFirstTokenTimeoutSwitchChannel, "true")
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "3")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "1")

	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, hit int32) {
		if hit == 1 {
			writeImagesFirstTokenStall(w, r)
			return
		}
		writeImagesSSECompleted(w, "https://upstream.example/img-same-channel.png")
	})
	createPathTestChannel(t, ctx, "img-ftt-single", outbound.OutboundTypeOpenAIChat, upstream.URL, "img-ftt-single-model", nil)

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"img-ftt-single-model","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	ImagesHandler("/images/generations", c)

	if rec.Code != http.StatusOK {
		t.Fatalf("a single-candidate first-token timeout must be retried, not failed, got %d body %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "img-same-channel.png") {
		t.Fatalf("the same-channel retry must deliver the image, got %q", body)
	}
	if got := atomic.LoadInt32(hits); got != 2 {
		t.Fatalf("the only candidate must be dispatched twice (stall + same-channel retry), got %d", got)
	}
}

// 用例 3：已经吐字（已提交）后断流 → 绝不换渠道。
func TestImagesCommittedStreamDoesNotSwitchChannels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyRelayFirstTokenTimeoutSwitchChannel, "true")
	// 内容会到，所以首字死线离远；切流的是上游空闲钟。
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "1")
	// 关掉心跳，让下游正文只由真内容构成（断言干净）。
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	stalled, stalledHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`data: {"type":"image_generation.partial","b64_json":"PARTIAL-IMAGE-BYTES"}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // 已吐字然后沉默，连接不断
	})
	healthy, healthyHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		writeImagesSSECompleted(w, "https://upstream.example/img-must-not-be-used.png")
	})

	createPathTestChannel(t, ctx, "img-committed-stalled", outbound.OutboundTypeOpenAIChat, stalled.URL, "img-committed-model", func(ch *dbmodel.Channel) {
		ch.Priority = 1
	})
	createPathTestChannel(t, ctx, "img-committed-spare", outbound.OutboundTypeOpenAIChat, healthy.URL, "img-committed-model", func(ch *dbmodel.Channel) {
		ch.Priority = 2
	})

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"img-committed-model","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	ImagesHandler("/images/generations", c)

	body := rec.Body.String()
	if !strings.Contains(body, "PARTIAL-IMAGE-BYTES") {
		t.Fatalf("content already handed to the caller must be preserved, got %q", body)
	}
	if got := atomic.LoadInt32(healthyHits); got != 0 {
		t.Fatalf("a committed image stream must never switch channels, but the spare was dispatched %d time(s)", got)
	}
	if got := atomic.LoadInt32(stalledHits); got != 1 {
		t.Fatalf("the committed channel must be dispatched exactly once, got %d", got)
	}
}
