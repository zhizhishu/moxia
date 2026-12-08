package relay

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// D-IMG-P1-5 / P2-6：同步生图按**可举证的实际交付**计费（证据制）。
// S1 截断/非法 JSON、S2 假 b64/假 url、S3 混合形态逐项计数、S4 元数据/帮助链接、
// S5 超限帧不再累积、S6 合法但无图（不得退回请求 n）都在下面钉住。

func TestImagesSSEFrameImageCountClassifiesFullFrames(t *testing.T) {
	cases := []struct {
		name    string
		event   string
		payload string
		images  int
		full    bool
	}{
		{"completed single", "image_generation.completed", `{"type":"image_generation.completed","data":[{"url":"https://img/a.png"}]}`, 1, true},
		{"completed two", "", `{"type":"image_generation.completed","data":[{"url":"https://img/a.png"},{"url":"https://img/b.png"}]}`, 2, true},
		{"mixed url and b64 items", "", `{"type":"image_generation.completed","data":[{"url":"https://img/a.png"},{"b64_json":"aW1n"}]}`, 2, true},
		{"url and b64 on one image", "", `{"type":"image_generation.completed","data":[{"url":"https://img/a.png","b64_json":"aW1n"}]}`, 1, true},
		{"top level b64", "image_generation.completed", `{"type":"image_generation.completed","b64_json":"aW1n"}`, 1, true},
		{"partial preview", "image_generation.partial_image", `{"type":"image_generation.partial_image","b64_json":"aW1n"}`, 0, false},
		{"partial without event name", "", `{"type":"image_edit.partial_image","b64_json":"aW1n"}`, 0, false},
		{"no completed marker", "", `{"url":"https://img/a.png"}`, 0, false},
		{"plain data envelope without marker", "", `{"data":[{"url":"https://img/a.png"}]}`, 1, true},
		{"plain envelope mixed items", "", `{"data":[{"url":"https://img/a.png"},{"b64_json":"aW1n"}]}`, 2, true},
		{"plain help url event", "", `{"url":"https://help.example/x"}`, 0, false},
		{"incomplete marker", "image_generation.incomplete", `{"type":"image_generation.incomplete","data":[{"url":"https://img/a.png"}]}`, 0, false},
		{"invalid json frame", "", `{"b64_json":"AAAA`, 0, false},
		{"fake base64", "image_generation.completed", `{"type":"image_generation.completed","data":[{"b64_json":"!!!"}]}`, 0, false},
		{"not an url", "image_generation.completed", `{"type":"image_generation.completed","data":[{"url":"not-a-url"}]}`, 0, false},
		{"data uri is not a url", "image_generation.completed", `{"type":"image_generation.completed","data":[{"url":"data:image/png;base64,aW1n"}]}`, 0, false},
		{"error frame", "", `{"error":{"message":"boom","type":"server_error"}}`, 0, false},
		{"done marker", "", `[DONE]`, 0, false},
		{"heartbeat only", "", ``, 0, false},
		{"completed without images", "", `{"type":"image_generation.completed"}`, 0, false},
		{"help link is not an image", "", `{"type":"image_generation.completed","links":[{"url":"https://help.example/x"}]}`, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			images, full := ImagesSSEFrameImageCount(tc.event, []byte(tc.payload))
			if images != tc.images || full != tc.full {
				t.Fatalf("got (%d,%t), want (%d,%t)", images, full, tc.images, tc.full)
			}
		})
	}
}

func TestImagesJSONDeliveredImageCount(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"two urls", `{"created":1,"data":[{"url":"https://img/a.png"},{"url":"https://img/b.png"}]}`, 2},
		{"one b64", `{"data":[{"b64_json":"aW1n"}]}`, 1},
		{"mixed url and b64 items", `{"data":[{"url":"https://img/a.png"},{"b64_json":"aW1n"}]}`, 2},
		{"url plus b64 on one entry", `{"data":[{"url":"https://img/a.png","b64_json":"aW1n"}]}`, 1},
		{"object shaped data", `{"data":{"url":"https://img/a.png"}}`, 1},
		{"top level image is not enough", `{"url":"https://img/a.png"}`, 0},
		{"plain top-level help url", `{"url":"https://help.example/x"}`, 0},
		{"error wins even when empty string", `{"error":"","data":[{"url":"https://img/a.png"}]}`, 0},
		{"empty error object still an error", `{"error":{},"data":[{"url":"https://img/a.png"}]}`, 0},
		{"pretty printed", "{\n  \"data\": [\n    {\"url\": \"https://img/a.png\"}\n  ]\n}", 1},
		{"empty strings", `{"data":[{"url":"","b64_json":""}]}`, 0},
		{"fake base64", `{"data":[{"b64_json":"!!!"}]}`, 0},
		{"placeholder base64", `{"data":[{"b64_json":"(omitted: 12 bytes of base64 image data)"}]}`, 0},
		{"not an url", `{"data":[{"url":"not-a-url"}]}`, 0},
		{"relative url", `{"data":[{"url":"/img/a.png"}]}`, 0},
		{"empty data array", `{"created":1,"data":[]}`, 0},
		{"no data key", `{"created":1}`, 0},
		{"help link in meta", `{"created":1,"links":[{"url":"https://help.example/x"}]}`, 0},
		{"empty data wins over stray url", `{"data":[],"url":"https://help.example/x"}`, 0},
		{"error envelope with help url", `{"error":{"message":"see https://help.example/x"}}`, 0},
		{"truncated body", `{"data":[{"b64_json":"AAAA`, 0},
		{"truncated after data", `{"data":[{"url":"https://img/a.png"}`, 0},
		{"not json", `<html>proxy error</html>`, 0},
		{"empty body", ``, 0},
		{"escaped quotes in prompt", `{"data":[{"url":"https://img/a.png","revised_prompt":"say \"url\":\"x\""}]}`, 1},
		{"string value named url", `{"note":"url","data":[{"url":"https://img/a.png"}]}`, 1},
		{"non string value", `{"data":[{"url":null}]}`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ImagesJSONDeliveredImageCount([]byte(tc.body)); got != tc.want {
				t.Fatalf("got %d, want %d (%s)", got, tc.want, tc.body)
			}
		})
	}
}

// 只有写到**帧边界**的完整完成帧才算交付：半帧、心跳注释、预览帧、非法 JSON 都不算。
func TestImagesSSEDeliveryRecorderCountsOnlyCompleteFrames(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	counter := newImagesSSEDeliveryRecorder(c.Writer)

	writes := []string{
		":\n\n", // 心跳：不是内容
		`data: {"type":"image_generation.partial_image","b64_json":"aW1n"}` + "\n\n",
		`data: {"type":"image_generation.completed","data":[{"b64_json":"AAAA` + "\n\n", // S1：截断 JSON
		"event: image_generation.completed\n",
		`data: {"type":"image_generation.completed","data":[{"url":"https://img/a.png"},{"b64_json":"aW1n"}]}` + "\n\n",
	}
	for _, chunk := range writes {
		if _, err := counter.Write([]byte(chunk)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if got := counter.DeliveredImages(); got != 2 {
		t.Fatalf("delivered images = %d, want 2 (heartbeat/partial/truncated are not deliveries)", got)
	}
	if got := counter.DeliveredFrames(); got != 1 {
		t.Fatalf("delivered frames = %d, want 1", got)
	}

	// 没有帧边界的一帧（客户端没收到完整事件）不算交付。
	partial := newImagesSSEDeliveryRecorder(c.Writer)
	_, _ = partial.Write([]byte(`data: {"type":"image_generation.completed","data":[{"url":"https://img/a.png"}]}` + "\n"))
	if got := partial.DeliveredImages(); got != 0 {
		t.Fatalf("a frame without its blank line must not count, got %d", got)
	}
}

// 重复投递的同一个 completed 事件（带稳定 id）不能重复收费。
func TestImagesSSEDeliveryRecorderDeduplicatesIdentifiedFrames(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	counter := newImagesSSEDeliveryRecorder(c.Writer)
	frame := `data: {"type":"image_generation.completed","id":"img_1","data":[{"url":"https://img/a.png"}]}` + "\n\n"
	_, _ = counter.Write([]byte(frame))
	_, _ = counter.Write([]byte(frame))
	if got := counter.DeliveredImages(); got != 1 {
		t.Fatalf("delivered images = %d, want 1 (the same identified event must not be billed twice)", got)
	}

	// 没有标识的帧无法去重：两次都算（宁可按实际计，也不偷扣）。
	unknown := newImagesSSEDeliveryRecorder(c.Writer)
	anonymous := `data: {"type":"image_generation.completed","data":[{"url":"https://img/a.png"}]}` + "\n\n"
	_, _ = unknown.Write([]byte(anonymous))
	_, _ = unknown.Write([]byte(anonymous))
	if got := unknown.DeliveredImages(); got != 2 {
		t.Fatalf("delivered images = %d, want 2 (no identity = no dedupe)", got)
	}
}

// 非流式计数缓冲上限独立于 SSE 单帧上限，且可注入小值验证溢出后计 0（不分配 100MB）。
func TestImagesJSONDeliveryScannerLimitIsIndependentOfSSELimit(t *testing.T) {
	body := []byte(`{"data":[{"url":"https://img/a.png"}]}`)

	original := maxSSEEventSize
	t.Cleanup(func() { maxSSEEventSize = original })
	maxSSEEventSize = 8 // 远小于 body：SSE 上限不应影响非流式计数。
	scanner := &imagesJSONDeliveryScanner{}
	scanner.feed(body)
	if got := scanner.count(); got != 1 {
		t.Fatalf("delivered images = %d, want 1 (JSON count limit is independent of maxSSEEventSize)", got)
	}

	tiny := &imagesJSONDeliveryScanner{limit: 8}
	tiny.feed(body)
	if got := tiny.count(); got != 0 {
		t.Fatalf("delivered images = %d, want 0 after the counter buffer overflow", got)
	}
	if !tiny.truncated {
		t.Fatal("overflow must be surfaced as truncated")
	}
}

// 写失败 = 客户端没拿到：只有真正写成功的那部分字节才进计数。
func TestImagesSSEDeliveryRecorderIgnoresUnwrittenBytes(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	limited := &imagesLimitedGinWriter{ResponseWriter: c.Writer, remaining: 40}
	counter := newImagesSSEDeliveryRecorder(limited)
	_, _ = counter.Write([]byte(`data: {"type":"image_generation.completed","data":[{"url":"https://img/a.png"}]}` + "\n\n"))
	if got := counter.DeliveredImages(); got != 0 {
		t.Fatalf("bytes that never reached the client must not be billed, got %d", got)
	}
}

// WriteString 必须走 Write，不能被包住的 writer 绕过计数。
func TestImagesJSONDeliveryRecorderCountsWriteString(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	counter := newImagesJSONDeliveryRecorder(c.Writer)
	if _, err := counter.WriteString(`{"data":[{"url":"https://img/a.png"}]}`); err != nil {
		t.Fatalf("write string: %v", err)
	}
	if got := counter.DeliveredImages(); got != 1 {
		t.Fatalf("delivered images = %d, want 1", got)
	}
}

// S1：非流式只认**完整合法** JSON；截断的响应体一张都不算。
func TestImagesJSONDeliveryRecorderIgnoresTruncatedBody(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	counter := newImagesJSONDeliveryRecorder(c.Writer)
	_, _ = counter.Write([]byte(`{"data":[{"b64_json":"AAAA`))
	if got := counter.DeliveredImages(); got != 0 {
		t.Fatalf("a truncated body must not count, got %d", got)
	}
}

// S5：超过整帧上限的 data 行不再累积（不会无界增长），这一帧按不可举证处理。
func TestImagesSSEDeliveryRecorderStopsAppendingAfterOversize(t *testing.T) {
	original := maxSSEEventSize
	t.Cleanup(func() { maxSSEEventSize = original })
	maxSSEEventSize = 256

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	counter := newImagesSSEDeliveryRecorder(c.Writer)
	_, _ = counter.Write([]byte(`data: {"type":"image_generation.completed","data":[{"url":"https://img/a.png"}]}` + "\n"))
	for i := 0; i < 10; i++ {
		_, _ = counter.Write([]byte(`data: {"type":"image_generation.completed","data":[{"url":"https://img/a.png"}]}` + "\n"))
	}
	if got := len(counter.sse.payload); got > maxSSEEventSize {
		t.Fatalf("oversized frame payload kept growing: %d bytes", got)
	}
	_, _ = counter.Write([]byte("\n"))
	if got := counter.DeliveredImages(); got != 0 {
		t.Fatalf("an oversized frame must not be billed, got %d", got)
	}
}

// 非流式：请求 n=4、上游只回 1 张有效图 → 只收 1 张的钱（P2-6）。
func TestImagesHandlerChargesDeliveredCountNotRequestedN(t *testing.T) {
	if charged := imagesHandlerChargedBalance(t, "img-delivered-nonstream-model",
		`"prompt":"four cats","n":4`, `{"created":1,"data":[{"url":"https://img.example/only.png"}]}`); math.Abs(charged-0.25) > 1e-9 {
		t.Fatalf("charged %v, want 0.25 (one delivered image, not the requested n=4)", charged)
	}
}

// S3：混合形态逐项计数（url 项 + b64 项 = 2 张），按 2 张收费。
func TestImagesHandlerChargesMixedDeliveryItems(t *testing.T) {
	if charged := imagesHandlerChargedBalance(t, "img-delivered-mixed-model",
		`"prompt":"two cats","n":2`, `{"data":[{"url":"https://img.example/a.png"},{"b64_json":"aW1n"}]}`); math.Abs(charged-0.5) > 1e-9 {
		t.Fatalf("charged %v, want 0.5 (two delivered items: url + b64)", charged)
	}
}

// 已知零交付：上游 2xx 但 data 是空数组 → 一张都没交付，按张价一分不收。
func TestImagesHandlerChargesNothingForKnownZeroDelivery(t *testing.T) {
	if charged := imagesHandlerChargedBalance(t, "img-delivered-empty-model",
		`"prompt":"two cats","n":2`, `{"created":1,"data":[]}`); math.Abs(charged) > 1e-9 {
		t.Fatalf("charged %v, want 0 (the upstream delivered no image)", charged)
	}
}

// 已知零交付：上游用 2xx 回了错误信封 → 同样一分不收，不能按请求 n 收费。
func TestImagesHandlerChargesNothingForErrorEnvelopeOn2xx(t *testing.T) {
	if charged := imagesHandlerChargedBalance(t, "img-delivered-error-model",
		`"prompt":"two cats","n":2`, `{"error":{"message":"boom","type":"server_error"}}`); math.Abs(charged) > 1e-9 {
		t.Fatalf("charged %v, want 0 (a 2xx error envelope is not a delivered image)", charged)
	}
}

// S6：合法 JSON 但没有任何图 / 假图（S2）→ 一律 0 张，绝不退回请求 n。
func TestImagesHandlerChargesNothingWithoutProvableImage(t *testing.T) {
	cases := []struct{ name, model, body string }{
		{"no data key", "img-delivered-nodata-model", `{"created":1}`},
		{"fake base64", "img-delivered-fakeb64-model", `{"data":[{"b64_json":"!!!"}]}`},
		{"not an url", "img-delivered-badurl-model", `{"data":[{"url":"not-a-url"}]}`},
		{"help link only", "img-delivered-helplink-model", `{"created":1,"links":[{"url":"https://help.example/x"}]}`},
		{"bare top level url", "img-delivered-bareurl-model", `{"url":"https://help.example/x"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if charged := imagesHandlerChargedBalance(t, tc.model, `"prompt":"two cats","n":2`, tc.body); math.Abs(charged) > 1e-9 {
				t.Fatalf("charged %v, want 0 (no provable image = no per-image charge)", charged)
			}
		})
	}
}

// S1 端到端：上游声明更长的 Content-Length 后断流（半截 JSON 已写下游）→ 0 张、不收费、错误照记。
func TestImagesHandlerTruncatedBodyChargesNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "4096")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"AAAA`))
	}))
	t.Cleanup(upstream.Close)

	const modelName = "img-delivered-truncated-model"
	createPathTestChannel(t, ctx, "img-delivered-truncated", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.25})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-delivered-truncated-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"two cats","n":2}`)
	c.Set("user_id", user.ID)
	ImagesHandler("/images/generations", c)

	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 10 - after.Balance; math.Abs(charged) > 1e-9 {
		t.Fatalf("charged %v, want 0 (a truncated body proves no delivered image); body=%q", charged, rec.Body.String())
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 5, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("relay log missing: %v (n=%d)", err, len(logs))
	}
	if logs[0].Error == "" {
		t.Fatalf("the truncation must still be recorded as an error: %+v", logs[0])
	}
}

// imagesHandlerChargedBalance 起一次非流式同步生图（单渠道、按张价 0.25）并返回实扣金额。
// requestFields 是除 model 以外的 JSON 字段（不带外层大括号）。
func imagesHandlerChargedBalance(t *testing.T, modelName, requestFields, upstreamBody string) float64 {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstreamBody))
	}))
	t.Cleanup(upstream.Close)

	createPathTestChannel(t, ctx, "img-charged-"+modelName, outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.25})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	const startingBalance = 10.0
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-charged-" + modelName, Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: startingBalance,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	body := `{"model":"` + modelName + `",` + requestFields + `}`
	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations", body)
	c.Set("user_id", user.ID)
	ImagesHandler("/images/generations", c)
	if rec.Code != http.StatusOK {
		t.Fatalf("images failed: %d %s", rec.Code, rec.Body.String())
	}
	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	return startingBalance - after.Balance
}

// 流式：上游交付过 2 张完整图后断流 → 按 2 张结算（0.5），失败与错误照记。
func TestImagesCommittedStreamBillsDeliveredFrames(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "1")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	upstream, _ := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`event: image_generation.completed` + "\n" +
			`data: {"type":"image_generation.completed","data":[{"url":"https://img.example/a.png"},{"url":"https://img.example/b.png"}]}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // 交付完两张图后沉默，连接不断
	})

	const modelName = "img-delivered-stream-model"
	createPathTestChannel(t, ctx, "img-delivered-stream", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.25})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-delivered-stream-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"four cats","stream":true,"n":4}`)
	c.Set("user_id", user.ID)
	ImagesHandler("/images/generations", c)

	body := rec.Body.String()
	for _, want := range []string{"https://img.example/a.png", "https://img.example/b.png"} {
		if !strings.Contains(body, want) {
			t.Fatalf("delivered image missing from the client stream: %q in %q", want, body)
		}
	}
	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 10 - after.Balance; math.Abs(charged-0.5) > 1e-9 {
		t.Fatalf("charged %v, want 0.5 (2 delivered images × 0.25, not requested n=4)", charged)
	}

	logs, err := op.RelayLogList(ctx, nil, nil, 1, 5, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("relay log missing: %v (n=%d)", err, len(logs))
	}
	if logs[0].Error == "" {
		t.Fatalf("the interruption must still be recorded as an error: %+v", logs[0])
	}
	if math.Abs(logs[0].Cost-0.5) > 1e-12 {
		t.Fatalf("log cost = %v, want 0.5", logs[0].Cost)
	}
	if logs[0].ImageCount != 2 {
		t.Fatalf("log image count = %d, want 2 delivered", logs[0].ImageCount)
	}
}

// 流式：交付 1 张完整图后再发 partial 帧然后断流 → 仍只按 1 张结算（数量/用量只跟完整交付走）。
func TestImagesCommittedStreamIgnoresPartialFramesAfterDelivery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "1")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	upstream, _ := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`data: {"type":"image_generation.completed","data":[{"url":"https://img.example/full.png"}]}` + "\n\n" +
			`data: {"type":"image_generation.partial_image","b64_json":"aW1n"}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})

	const modelName = "img-partial-after-full-model"
	createPathTestChannel(t, ctx, "img-partial-after-full", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.25})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-partial-after-full-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	_, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"two cats","stream":true,"n":2}`)
	c.Set("user_id", user.ID)
	ImagesHandler("/images/generations", c)

	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if charged := 10 - after.Balance; math.Abs(charged-0.25) > 1e-9 {
		t.Fatalf("charged %v, want 0.25 (only the complete frame counts, partial frame does not)", charged)
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 5, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("relay log missing: %v (n=%d)", err, len(logs))
	}
	if logs[0].ImageCount != 1 {
		t.Fatalf("log image count = %d, want 1 (delivered complete frames only)", logs[0].ImageCount)
	}
}

// 流式：只交付过 partial 预览帧就断流 → 0 张完整图，一分不收。
func TestImagesCommittedStreamWithoutCompleteFrameBillsNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "1")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	upstream, _ := newFirstTokenUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`data: {"type":"image_generation.partial_image","b64_json":"PARTIAL-IMAGE-BYTES"}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})

	const modelName = "img-delivered-partial-stream-model"
	createPathTestChannel(t, ctx, "img-delivered-partial-stream", outbound.OutboundTypeOpenAIChat, upstream.URL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.25})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })

	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-delivered-partial-stream-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"four cats","stream":true,"n":4}`)
	c.Set("user_id", user.ID)
	ImagesHandler("/images/generations", c)

	if !strings.Contains(rec.Body.String(), "PARTIAL-IMAGE-BYTES") {
		t.Fatalf("the preview frame was already delivered and must stay, got %q", rec.Body.String())
	}
	after, err := op.UserGet(user.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if math.Abs(10-after.Balance) > 1e-9 {
		t.Fatalf("charged %v, want 0 (no complete image frame was delivered)", 10-after.Balance)
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 5, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("relay log missing: %v (n=%d)", err, len(logs))
	}
	if logs[0].Error == "" {
		t.Fatalf("the interruption must still be recorded as an error: %+v", logs[0])
	}
	if logs[0].Cost != 0 {
		t.Fatalf("log cost = %v, want 0", logs[0].Cost)
	}
}

// imagesLimitedGinWriter 只放行前 remaining 字节，之后按「客户端已经断了」返回错误。
type imagesLimitedGinWriter struct {
	gin.ResponseWriter
	remaining int
}

func (w *imagesLimitedGinWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, errors.New("client gone")
	}
	if len(p) > w.remaining {
		n := w.remaining
		w.remaining = 0
		written, _ := w.ResponseWriter.Write(p[:n])
		return written, errors.New("client gone")
	}
	w.remaining -= len(p)
	return w.ResponseWriter.Write(p)
}
