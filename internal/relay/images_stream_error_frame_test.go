package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/price"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
)

// next-1129b 报告 M2 的 Fusion 预审返工：
//
//   - 返工 2：event: 行后只来注释行（": …"）时，暂存的事件名被刷了出去 —— 换家后半个
//     opener 还是漏给了客户端。现在按**完整事件**处理：event: 与它后面的注释行/空行在
//     data 行确认之前都属未完成事件，换家时整组丢弃。
//   - 返工 3：错误识别只认 event:error / 非空 error 字段，漏了「顶层 type:error」与
//     「无事件名的多行错误 JSON」；识别后也只改写那一行，上游再 EOF 仍记成功并计费。
//     现在按**完整 SSE 帧**识别，写出一次安全错误帧后结束该流并按失败记。
//
// 三个用例分别钉：注释行跟着 opener 一起丢弃、顶层 type:error 帧、无事件名的多行错误帧。
// 共用的失败口径（一帧安全错误、不打上游身份、日志记失败、不计费、上游只打一次）见
// assertImagesUpstreamErrorFrameEndsAsFailure。

// 用例 5（返工 2）：event: 行后面跟着一行注释（": …"）再沉默。
//
// 注释行、空行与 event: 行都属于**同一个还没被 data 行确认的事件**：只要还没见到 data，
// 整组就扣在本地；换候选时整组丢弃。旧写法只扣 event: 那一行，注释行到的时候把已扣的
// event: 一起刷了出去 —— 客户端先收到半个 opener，换家后新候选的 data 就套上了被放弃
// 那一家的事件名。
//
// 另一半是同一个口径的反面：服务候选（换家后赢的那家）自己的 opener 不能被同一套扣留
// 误伤 —— 它先用「event: + 注释 + 空行」把事件名发出去，data 行在下一帧才到，两帧拼起来
// 就是它自己的完整事件，原样到客户端。
func TestImagesHalfOpenerWithCommentSwitchesWithoutLeakingTheAbandonedEvent(t *testing.T) {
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
		// 未闭合的 opener + 一行上游注释：一个字节的 data 都没有。
		_, _ = w.Write([]byte("event: img-candidate-one-opener\n: abandoned-candidate-comment\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	})
	healthy, healthyHits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// 服务候选自己的完整事件：opener（event: + 注释 + 空行）先发，data 行在下一帧。
		// 这两帧合起来就是它的事件名 + 载荷，一个字节都不能被扣住。
		_, _ = w.Write([]byte("event: image_generation.completed\n" +
			": served-candidate-comment\n\n" +
			`data: {"type":"image_generation.completed","data":[{"url":"https://upstream.example/img-from-comment-case.png"}]}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})

	createPathTestChannel(t, ctx, "img-half-opener-comment", outbound.OutboundTypeOpenAIChat, halfOpener.URL, "img-half-opener-comment-model", func(ch *dbmodel.Channel) {
		ch.Priority = 1
	})
	createPathTestChannel(t, ctx, "img-half-opener-comment-spare", outbound.OutboundTypeOpenAIChat, healthy.URL, "img-half-opener-comment-model", func(ch *dbmodel.Channel) {
		ch.Priority = 2
	})

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"img-half-opener-comment-model","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	ImagesHandler("/images/generations", c)

	body := rec.Body.String()
	if !strings.Contains(body, "img-from-comment-case.png") {
		t.Fatalf("the switched candidate must serve the request, got %q", body)
	}
	if strings.Contains(body, "img-candidate-one-opener") {
		t.Fatalf("the abandoned candidate's half opener must never reach the client, got %q", body)
	}
	if strings.Contains(body, "abandoned-candidate-comment") {
		t.Fatalf("a comment that arrived after event: belongs to the same unfinished event and must be dropped with it, got %q", body)
	}
	if !strings.Contains(body, "event: image_generation.completed") {
		t.Fatalf("the served candidate's own opener must be preserved, got %q", body)
	}
	if !strings.Contains(body, "served-candidate-comment") {
		t.Fatalf("the served candidate's own opener must arrive together with its comment line, got %q", body)
	}
	if got := atomic.LoadInt32(halfOpenerHits); got != 1 {
		t.Fatalf("the half-opener candidate must be dispatched exactly once, got %d", got)
	}
	if got := atomic.LoadInt32(healthyHits); got != 1 {
		t.Fatalf("the spare candidate must be dispatched exactly once, got %d", got)
	}
}

// assertImagesUpstreamErrorFrameEndsAsFailure 是「上游错误帧 → 一帧安全错误 + 结束流 +
// 按失败记」的公共断言（用例 6/7 共用）。
//
// 四个口径同时钉住（返工 3）：
//   - 客户端只收到**一帧**安全错误：没有第二帧，也没有被上游错误帧带出来的原文与身份；
//   - 这次请求按失败记：relay 日志里有 error（旧口径在上游 EOF 之后记成功）；
//   - 不计费：余额一分没扣；
//   - 上游只被打了一次（错误帧是上游的答复，不换家重试）。
func assertImagesUpstreamErrorFrameEndsAsFailure(t *testing.T, upstreamKey, upstreamURL string, hits *int32, rec *httptest.ResponseRecorder, balanceBefore float64, userID int) {
	t.Helper()
	body := rec.Body.String()
	if strings.Count(body, imagesSafeErrorFrameMarker) != 1 {
		t.Fatalf("the client must get exactly one in-band safe error frame, got %q", body)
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
	if strings.Contains(body, "error_code") {
		t.Fatalf("the terminal failure must not write the plain JSON error body into the SSE stream, got %q", body)
	}
	if got := atomic.LoadInt32(hits); got != 1 {
		t.Fatalf("an upstream error frame is the upstream's answer: it must be dispatched exactly once, got %d", got)
	}

	logs, err := op.RelayLogList(context.Background(), nil, nil, 1, 10, nil)
	if err != nil {
		t.Fatalf("list relay logs: %v", err)
	}
	if len(logs) == 0 || strings.TrimSpace(logs[0].Error) == "" {
		t.Fatalf("the request must be recorded as a failure, got %+v", logs)
	}
	after, err := op.UserGet(userID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if after.Balance != balanceBefore {
		t.Fatalf("an upstream error frame must not be billed: balance %v -> %v", balanceBefore, after.Balance)
	}
}

// 用例 6（返工 3）：顶层 type:error 的帧（连 error 字段都没有）也是上游错误。
//
// 旧口径只认 event:error 与「非空 error 字段」：这一帧被当普通数据透传，上游 EOF 之后
// 这条流记成功、照常按张计费。
func TestImagesUpstreamTypedErrorFrameEndsTheStreamAsFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	const modelName = "img-typed-error-model"
	const upstreamKey = "sk-path-test"
	var upstreamURL string
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`data: {"type":"error","message":"quota exhausted for ` + upstreamKey + ` at ` + upstreamURL + `"}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})
	upstreamURL = upstream.URL
	createPathTestChannel(t, ctx, "img-typed-error", outbound.OutboundTypeOpenAIChat, upstreamURL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.5})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-typed-error-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	c.Set("user_id", user.ID)
	ImagesHandler("/images/generations", c)

	assertImagesUpstreamErrorFrameEndsAsFailure(t, upstreamKey, upstreamURL, hits, rec, 10, user.ID)
}

// 用例 7（返工 3）：没有事件名、被拆成多行 data 的 JSON 错误帧。
//
// SSE 的一条 data 行只是一段：整帧载荷要按规范把多条 data 行用 "\n" 连起来才是完整 JSON。
// 逐行判定的旧写法两行都解析不了，于是既没识别成错误，又把上游错误原文透给了客户端。
func TestImagesUpstreamMultiLineErrorFrameEndsTheStreamAsFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := setupRelayErrorDB(t)
	t.Cleanup(func() { _ = op.RelayLogClear(context.Background(), nil) })
	if err := op.SettingSetString(dbmodel.SettingKeyRouteModeOverride, "fill_first"); err != nil {
		t.Fatal(err)
	}
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	const modelName = "img-multiline-error-model"
	const upstreamKey = "sk-path-test"
	var upstreamURL string
	upstream, hits := newFirstTokenUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int32) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// 一帧错误 JSON 被拆成两行 data，且没有 event: 名。
		_, _ = w.Write([]byte("data: {\"error\":\n" +
			`data: {"message":"upstream rejected the key ` + upstreamKey + ` for ` + upstreamURL + `/v1","type":"invalid_request_error"}}` + "\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})
	upstreamURL = upstream.URL
	createPathTestChannel(t, ctx, "img-multiline-error", outbound.OutboundTypeOpenAIChat, upstreamURL, modelName, nil)
	price.SetLLMPrice(modelName, dbmodel.LLMPrice{PerCall: 0.5})
	t.Cleanup(func() { price.SetLLMPrice(modelName, dbmodel.LLMPrice{}) })
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: "img-multiline-error-user", Password: "test-password-123",
		Role: dbmodel.UserRoleUser, Status: dbmodel.UserStatusActive, Balance: 10,
	}, ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	rec, c := newPathTestGin(http.MethodPost, "/v1/images/generations",
		`{"model":"`+modelName+`","prompt":"a cat","stream":true,"n":1,"response_format":"url"}`)
	c.Set("user_id", user.ID)
	ImagesHandler("/images/generations", c)

	assertImagesUpstreamErrorFrameEndsAsFailure(t, upstreamKey, upstreamURL, hits, rec, 10, user.ID)
}

// 完整帧判定的口径本体（返工 3a）：三种错误形状都要认，普通生图事件一个都不能误判。
func TestImagesSSEErrorPayloadFrameShapes(t *testing.T) {
	cases := []struct {
		name       string
		event      string
		payload    string
		wantError  bool
		wantDetail string
	}{
		{"completed event", "", `{"type":"image_generation.completed","data":[{"url":"https://example/img.png"}]}`, false, ""},
		{"partial event", "", `{"type":"image_generation.partial_image","b64_json":"AAAA"}`, false, ""},
		{"null error field", "", `{"type":"image_generation.completed","error":null}`, false, ""},
		{"done marker", "", `[DONE]`, false, ""},
		{"error field object", "", `{"error":{"message":"boom","type":"server_error"}}`, true, "boom"},
		{"error field string", "", `{"error":"boom-text"}`, true, "boom-text"},
		{"named error event", "error", `plain text diagnostic`, true, "plain text diagnostic"},
		{"top level type error", "", `{"type":"error","message":"overloaded"}`, true, "overloaded"},
		{"top level type error with code", "", `{"type":"error","code":"insufficient_quota","message":"quota exhausted"}`, true, "quota exhausted"},
		{
			// 一帧被拆成多行 data：按 SSE 规则 join（"\n"）之后是合法 JSON。
			"multiline joined",
			"",
			"{\"error\":\n{\"message\":\"split-line boom\",\"type\":\"server_error\"}}",
			true,
			"split-line boom",
		},
		{
			// join 之后仍解不开（切在 token 中间）：靠压空白后的信封片段兜底认出来。
			"multiline broken json",
			"",
			"{\"error\":{\"mess\nage\":\"truncated boom\"",
			true,
			"truncated boom",
		},
		{"unrelated text", "", "not a json payload at all", false, ""},
	}
	for _, tc := range cases {
		diagnostic, isError := imagesSSEErrorPayload(tc.event, []byte(tc.payload))
		if isError != tc.wantError {
			t.Fatalf("%s: error = %v, want %v (payload %q)", tc.name, isError, tc.wantError, tc.payload)
		}
		if tc.wantDetail != "" && !strings.Contains(diagnostic, tc.wantDetail) {
			t.Fatalf("%s: diagnostic %q must carry %q", tc.name, diagnostic, tc.wantDetail)
		}
	}
}
