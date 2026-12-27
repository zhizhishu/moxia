package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zhizhishu/moxia/internal/db"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/telemetry"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// 日志模式 = 调试 只许「多看」，不许「多做」：发往上游的每一个字节（头名顺序与大小写、
// 头值、路径、body）在调试开 / 关两种情况下必须完全一样。
//
// 做法与 telemetry_outbound_unchanged_test.go 相同：假上游用 telemetry.Listener 记下
// **原始**出站头名顺序 + 大小写。同一组请求先在「普通」下跑两遍（找出本来就每次不同的
// 头，只在比较值时跳过；头序和 body 不跳过任何东西），再在「调试」下跑一遍逐项比对。
// 覆盖：OpenAI chat、Anthropic messages、聊天换家链（503 → 第二家），以及其余几条
// 自己发请求的路径：图片（含换家）、聊天里的图片生成、原样转发（rerank）、视频创建、
// Midjourney 提交、异步图片任务的执行器。

const (
	debugTestChannelKey = "sk-debug-chan-secret-0123456789abcdef"
	debugTestInboundKey = "sk-moxia-inbound-secret-abcdef0123456789"
	debugTestCookie     = "session=cookie-secret-value-42"
	debugTestErrSecret  = "sk-live-upstream-echo-secret-9876543210"
)

type debugShot struct {
	names  []string
	values map[string][]string
	body   string
	path   string
}

type debugUpstream struct {
	mu    sync.Mutex
	shots []debugShot
	url   string
}

// startDebugUpstream 起一个记原始头序的假上游；fail=true 时一律回 503 + 带密钥的错误原文。
func startDebugUpstream(t *testing.T, fail bool) *debugUpstream {
	t.Helper()
	up := &debugUpstream{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		ConnContext: telemetry.ConnContext,
		Handler: telemetry.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			names, _ := telemetry.RawHeaderNames(r)
			up.mu.Lock()
			up.shots = append(up.shots, debugShot{names: names, values: r.Header.Clone(), body: string(b), path: r.URL.RequestURI()})
			up.mu.Unlock()
			if fail {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Set-Cookie", "upstream-session=should-not-be-stored")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"overloaded, key ` + debugTestErrSecret + ` busy","type":"overloaded_error"}}`))
				return
			}
			if strings.HasPrefix(r.URL.Path, "/v1/messages") {
				if strings.Contains(string(b), `"stream":true`) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-debug\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n"))
					_, _ = w.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
					_, _ = w.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n"))
					_, _ = w.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
					_, _ = w.Write([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n"))
					_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-debug","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasPrefix(r.URL.Path, "/v1/images/"):
				// 内联 b64（不给 URL）：聊天→图片桥收到 URL 会去下载，测试里不许出网。
				_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="}]}`))
				return
			case strings.HasPrefix(r.URL.Path, "/v1/videos"):
				_, _ = w.Write([]byte(`{"id":"vid_debug_1","object":"video","status":"queued"}`))
				return
			case strings.HasPrefix(r.URL.Path, "/mj/"):
				_, _ = w.Write([]byte(`{"code":1,"description":"submitted","result":"1730000000000001"}`))
				return
			case strings.HasPrefix(r.URL.Path, "/v1/rerank"):
				_, _ = w.Write([]byte(`{"id":"rr-1","results":[{"index":0,"relevance_score":0.9}],"usage":{"total_tokens":3}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-debug","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		})),
	}
	go func() { _ = srv.Serve(telemetry.Listener{Listener: ln}) }()
	t.Cleanup(func() { _ = srv.Close() })
	up.url = "http://" + ln.Addr().String()
	return up
}

func (u *debugUpstream) all() []debugShot {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]debugShot(nil), u.shots...)
}

type debugScenario struct {
	name        string
	inbound     inbound.InboundType
	channelType outbound.OutboundType
	model       string
	path        string
	body        string
	failFirst   bool
	// handler 为空时走聊天主入口 Handler(inbound, c)。
	handler func(c *gin.Context)
	// asyncImage：不走 HTTP 入口，直接按执行器的顺序跑 NewImageTaskLog → ImageTaskRunUpstream → Finish。
	asyncImage bool
	// noRoutes：这条路径本身不选路（异步任务执行器直接用提交时定下的渠道）。
	noRoutes bool
	// secretHeaders：入站额外带的凭据头（名 → 值），调试详情里必须是「[已隐藏]」。
	secretHeaders map[string]string
	// upstreamPath：上游必须收到的路径前缀（证明真的走了这条路径，而不是别的入口）。
	upstreamPath string
}

func setLogModeForTest(t *testing.T, mode string) {
	t.Helper()
	if err := op.SettingSetString(dbmodel.SettingKeyLogMode, mode); err != nil {
		t.Fatalf("set log mode: %v", err)
	}
	op.LogModeOnSettingChanged(dbmodel.SettingKeyLogMode)
}

// runDebugScenario 在一个全新的库里跑一次请求，返回上游收到的全部调用与这条日志的完整详情。
func runDebugScenario(t *testing.T, sc debugScenario, mode string) ([]debugShot, *dbmodel.RelayLog) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	prevLevel := log.GetLevel()
	t.Cleanup(func() { log.SetLevel(prevLevel) })
	ctx := setupRelayErrorDB(t)
	// Each runDebugScenario opens a fresh temp SQLite DB; pin the persisted deployment
	// fingerprint seed so normal-1, normal-2, and debug compare the same deployment identity.
	res := db.GetDB().Model(&dbmodel.Setting{}).
		Where(dbmodel.SettingKeyIs(dbmodel.SettingKeyFingerprintInstanceID)).
		Update("Value", "log-debug-mode-test-instance-seed")
	if res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("pin fingerprint instance seed: rows=%d err=%v", res.RowsAffected, res.Error)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("reload cache with pinned fingerprint seed: %v", err)
	}
	_ = op.RelayLogClear(context.Background(), nil)
	setLogModeForTest(t, mode)

	ok := startDebugUpstream(t, false)
	ups := []*debugUpstream{}
	mkChannel := func(name, url string, priority int) {
		ch := dbmodel.Channel{
			Name:     name,
			Type:     sc.channelType,
			Enabled:  true,
			Model:    sc.model,
			Priority: priority,
			BaseUrls: []dbmodel.BaseUrl{{URL: url}},
			Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: debugTestChannelKey}},
		}
		if err := op.ChannelCreate(&ch, ctx); err != nil {
			t.Fatalf("create channel: %v", err)
		}
		balancer.ResetChannel(ch.ID)
	}
	if sc.failFirst {
		bad := startDebugUpstream(t, true)
		ups = append(ups, bad)
		mkChannel("debug-bad", bad.url, 1)
		mkChannel("debug-good", ok.url, 2)
	} else {
		mkChannel("debug-good", ok.url, 1)
	}
	ups = append(ups, ok)

	if sc.asyncImage {
		runDebugAsyncImageTask(t, ctx, ok.url)
		return collectDebugRun(t, ctx, ups)
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, sc.path, strings.NewReader(sc.body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+debugTestInboundKey)
	req.Header.Set("X-Api-Key", debugTestInboundKey)
	req.Header.Set("Cookie", debugTestCookie)
	req.Header.Set("User-Agent", "debug-test-client/1.0")
	for k, v := range sc.secretHeaders {
		req.Header.Set(k, v)
	}
	c.Request = req
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("request_ip", "127.0.0.1")
	if sc.handler != nil {
		sc.handler(c)
	} else {
		Handler(sc.inbound, c)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("%s/%s: status %d body %s", sc.name, mode, rec.Code, rec.Body.String())
	}
	return collectDebugRun(t, ctx, ups)
}

// runDebugAsyncImageTask 按执行器（internal/task/image_task_poll.go）的顺序跑一条异步图片任务。
func runDebugAsyncImageTask(t *testing.T, ctx context.Context, upstreamURL string) {
	t.Helper()
	channels, err := op.ChannelList(ctx)
	if err != nil || len(channels) == 0 {
		t.Fatalf("list channels: %v (n=%d)", err, len(channels))
	}
	ch := channels[0]
	task := dbmodel.ImageTask{
		TaskID:       "imgtask-debug-1",
		CreatedAt:    1,
		ChannelID:    ch.ID,
		ChannelKeyID: ch.Keys[0].ID,
		Model:        "img-debug",
		RequestModel: "img-debug",
		Endpoint:     dbmodel.ImageTaskEndpointGenerations,
		RequestBody:  `{"model":"img-debug","prompt":"a fox <b>&&</b>"}`,
	}
	taskLog := NewImageTaskLog(task)
	taskLog.SetChannel(&ch)
	taskLog.BeginUpstream()
	status, body, failReason, runErr := ImageTaskRunUpstream(ctx, &ch, debugTestChannelKey, task.Endpoint, task.Model, []byte(task.RequestBody), taskLog)
	taskLog.EndUpstream()
	if runErr != nil || failReason != "" || status != http.StatusOK {
		t.Fatalf("async image upstream: status=%d fail=%q err=%v", status, failReason, runErr)
	}
	result, _ := ImageTaskResultPayload(body)
	taskLog.Finish(true, status, result, "")
}

func collectDebugRun(t *testing.T, ctx context.Context, ups []*debugUpstream) ([]debugShot, *dbmodel.RelayLog) {
	t.Helper()
	var shots []debugShot
	for _, u := range ups {
		shots = append(shots, u.all()...)
	}
	logs, err := op.RelayLogList(ctx, nil, nil, 1, 5, nil)
	if err != nil || len(logs) == 0 {
		t.Fatalf("list logs: %v (n=%d)", err, len(logs))
	}
	if logs[0].DebugInfo != nil {
		t.Fatalf("list payload must omit debug_info")
	}
	full, err := op.RelayLogGetByID(ctx, logs[0].ID, nil)
	if err != nil {
		t.Fatalf("get log: %v", err)
	}
	return shots, full
}

func debugScenarios() []debugScenario {
	return []debugScenario{
		{
			name: "openai chat", upstreamPath: "/v1/chat/completions", inbound: inbound.InboundTypeOpenAIChat, channelType: outbound.OutboundTypeOpenAIChat,
			model: "gpt-debug", path: "/v1/chat/completions",
			body: `{"model":"gpt-debug","messages":[{"role":"user","content":"hi <b>&&</b>"}]}`,
		},
		{
			name: "anthropic messages", upstreamPath: "/v1/messages", inbound: inbound.InboundTypeAnthropic, channelType: outbound.OutboundTypeAnthropic,
			model: "claude-debug", path: "/v1/messages",
			body: `{"model":"claude-debug","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "failover chain", upstreamPath: "/v1/chat/completions", inbound: inbound.InboundTypeOpenAIChat, channelType: outbound.OutboundTypeOpenAIChat,
			model: "gpt-debug", path: "/v1/chat/completions", failFirst: true,
			body: `{"model":"gpt-debug","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "images generations", upstreamPath: "/v1/images/generations", channelType: outbound.OutboundTypeOpenAIChat,
			model: "img-debug", path: "/v1/images/generations",
			body:    `{"model":"img-debug","prompt":"a fox <b>&&</b>","size":"1024x1024"}`,
			handler: func(c *gin.Context) { ImagesHandler("/images/generations", c) },
		},
		{
			name: "images failover", upstreamPath: "/v1/images/generations", channelType: outbound.OutboundTypeOpenAIChat,
			model: "img-debug", path: "/v1/images/generations", failFirst: true,
			body:    `{"model":"img-debug","prompt":"a fox"}`,
			handler: func(c *gin.Context) { ImagesHandler("/images/generations", c) },
		},
		{
			name: "chat image bridge", upstreamPath: "/v1/images/generations", inbound: inbound.InboundTypeOpenAIChat, channelType: outbound.OutboundTypeOpenAIChat,
			model: "gpt-debug", path: "/v1/chat/completions",
			body: `{"model":"gpt-debug","modalities":["image"],"messages":[{"role":"user","content":"draw a fox <b>&&</b>"}]}`,
		},
		{
			name: "raw passthrough rerank", upstreamPath: "/v1/rerank", channelType: outbound.OutboundTypeOpenAIChat,
			model: "rerank-debug", path: "/v1/rerank",
			body:    `{"model":"rerank-debug","query":"hi <b>&&</b>","documents":["a","b"]}`,
			handler: func(c *gin.Context) { RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c) },
		},
		{
			name: "raw passthrough failover", upstreamPath: "/v1/rerank", channelType: outbound.OutboundTypeOpenAIChat,
			model: "rerank-debug", path: "/v1/rerank", failFirst: true,
			body:    `{"model":"rerank-debug","query":"hi","documents":["a"]}`,
			handler: func(c *gin.Context) { RawProtocolHandler(RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c) },
		},
		{
			name: "videos create", upstreamPath: "/v1/videos", channelType: outbound.OutboundTypeOpenAIChat,
			model: "video-debug", path: "/v1/videos",
			body:    `{"model":"video-debug","prompt":"a sunset <b>&&</b>"}`,
			handler: VideosHandler,
		},
		{
			name: "midjourney imagine", upstreamPath: "/mj/submit/imagine", channelType: outbound.OutboundTypeOpenAIChat,
			model: "mj_imagine", path: "/mj/submit/imagine",
			body:          `{"prompt":"a cat <b>&&</b>"}`,
			handler:       func(c *gin.Context) { MidjourneySubmitHandler(c, MidjourneyModeImagine) },
			secretHeaders: map[string]string{"mj-api-secret": debugTestInboundKey},
		},
		{
			name: "async image task", upstreamPath: "/v1/images/generations", channelType: outbound.OutboundTypeOpenAIChat,
			model: "img-debug", asyncImage: true, noRoutes: true,
		},
	}
}

func TestLogDebugModeOutboundIsByteIdentical(t *testing.T) {
	for _, sc := range debugScenarios() {
		t.Run(sc.name, func(t *testing.T) {
			var off1, off2, on []debugShot
			var offLog, onLog *dbmodel.RelayLog
			t.Run("normal-1", func(t *testing.T) { off1, offLog = runDebugScenario(t, sc, dbmodel.LogModeNormal) })
			t.Run("normal-2", func(t *testing.T) { off2, _ = runDebugScenario(t, sc, dbmodel.LogModeNormal) })
			t.Run("debug", func(t *testing.T) { on, onLog = runDebugScenario(t, sc, dbmodel.LogModeDebug) })
			if t.Failed() {
				return
			}
			wantCalls := 1
			if sc.failFirst {
				wantCalls = 2
			}
			if len(off1) != wantCalls || len(off2) != wantCalls || len(on) != wantCalls {
				t.Fatalf("upstream call count: normal=%d/%d debug=%d, want %d", len(off1), len(off2), len(on), wantCalls)
			}
			for i := range on {
				if !strings.HasPrefix(on[i].path, sc.upstreamPath) {
					t.Fatalf("call %d went to %q, want %s* (wrong path exercised)", i, on[i].path, sc.upstreamPath)
				}
			}
			for i := range off1 {
				a1, a2, b := off1[i], off2[i], on[i]
				if !reflect.DeepEqual(a1.names, a2.names) {
					t.Fatalf("call %d: baseline header order not deterministic: %v vs %v", i, a1.names, a2.names)
				}
				if !reflect.DeepEqual(a1.names, b.names) {
					t.Fatalf("call %d: header order/case changed by debug mode:\n normal %v\n debug  %v", i, a1.names, b.names)
				}
				if a1.body != b.body || a1.path != b.path {
					t.Fatalf("call %d: body/path changed by debug mode:\n normal %s %q\n debug  %s %q", i, a1.path, a1.body, b.path, b.body)
				}
				if len(a1.values) != len(b.values) {
					t.Fatalf("call %d: header set changed: normal %d debug %d", i, len(a1.values), len(b.values))
				}
				keys := make([]string, 0, len(a1.values))
				for k := range a1.values {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if !reflect.DeepEqual(a1.values[k], a2.values[k]) {
						continue // 本来每次就不同（随机 id 等），只比头名和顺序
					}
					if !reflect.DeepEqual(a1.values[k], b.values[k]) {
						t.Fatalf("call %d: header %s changed by debug mode: normal %q debug %q", i, k, a1.values[k], b.values[k])
					}
				}
			}

			// 普通模式只存真实 HTTP 失败，不存完整头或成功调用。
			if sc.failFirst {
				info := offLog.DebugInfo
				if info == nil || len(info.Calls) != 1 || info.Calls[0].Status != http.StatusServiceUnavailable ||
					!strings.Contains(info.Calls[0].ErrorBody, "overloaded") || len(info.InboundHeaders)+len(info.Routes)+len(info.Calls[0].RequestHeaders)+len(info.Calls[0].ResponseHeaders) != 0 {
					t.Fatal("normal mode must retain only the failed HTTP call and its safe error document")
				}
			} else if offLog.DebugInfo != nil {
				t.Fatal("successful calls must not activate normal-mode capture")
			}
			info := onLog.DebugInfo
			if info == nil {
				t.Fatal("debug mode must store debug_info")
			}
			if len(info.Calls) != wantCalls || info.Timing.UpstreamCalls != wantCalls {
				t.Fatalf("debug calls = %d (timing %d), want %d", len(info.Calls), info.Timing.UpstreamCalls, wantCalls)
			}
			if sc.noRoutes {
				if len(info.Routes) != 0 {
					t.Fatalf("path without routing must not invent a routing record: %+v", info.Routes)
				}
			} else if len(info.Routes) == 0 || info.Routes[0].Stage != "primary" || info.Routes[0].Mode != "fill_first" || info.Routes[0].Trace == "" {
				t.Fatalf("routing decision missing or wrong: %+v", info.Routes)
			}
			last := info.Calls[len(info.Calls)-1]
			if last.Status != http.StatusOK || len(last.RequestHeaders) == 0 || len(last.ResponseHeaders) == 0 || last.URL == "" {
				t.Fatalf("last call not fully captured: %+v", last)
			}
			if last.ChannelKeyID == 0 || last.ChannelID == 0 {
				t.Fatalf("call must name its channel and key id: %+v", last)
			}
			if sc.failFirst {
				rawFail, _ := json.Marshal(info)
				// 站长口径：管理员专用 debug_info 原样保留上游错误体，不替管理员打码。
				if !strings.Contains(info.Calls[0].ErrorBody, debugTestErrSecret) {
					t.Fatalf("admin debug_info must keep the raw upstream error body: %q", info.Calls[0].ErrorBody)
				}
				// A session cookie issued by the upstream is itself a credential.
				if strings.Contains(string(rawFail), "should-not-be-stored") {
					t.Fatalf("debug_info must not retain upstream session cookies")
				}
				first := info.Calls[0]
				if first.Status != http.StatusServiceUnavailable || first.ChannelName != "debug-bad" {
					t.Fatalf("failover chain first call wrong: %+v", first)
				}
				if !strings.Contains(first.ErrorBody, "overloaded") {
					t.Fatalf("upstream raw error body not captured: %q", first.ErrorBody)
				}
				if last.ChannelName != "debug-good" {
					t.Fatalf("failover chain second call wrong: %+v", last)
				}
			}
			if info.Timing.TotalMs < 0 || info.Timing.BeforeSendMs < 0 || info.Timing.HeaderWaitMs < 0 {
				t.Fatalf("timing breakdown missing: %+v", info.Timing)
			}

			raw, err := json.Marshal(info)
			if err != nil || strings.Contains(string(raw), debugTestChannelKey) {
				t.Fatal("serialized diagnostics must not contain the outbound channel credential")
			}
			if !sc.asyncImage {
				found := false
				for _, h := range info.InboundHeaders {
					if strings.EqualFold(h.Name, "Authorization") && strings.Contains(h.Value, debugTestInboundKey) {
						found = true
					}
				}
				if !found {
					t.Fatalf("pack-1128: inbound Authorization must be stored verbatim")
				}
			}
			for _, call := range info.Calls {
				callAuth := false
				for _, h := range call.RequestHeaders {
					if debugCredentialHeader(h.Name) {
						if h.Value != dbmodel.RelayLogDebugHeaderHiddenTag {
							t.Fatalf("outbound credential header %s was not fully masked", h.Name)
						}
						callAuth = true
					}
				}
				if !callAuth {
					t.Fatalf("outbound attempt missing its masked authentication header")
				}
			}
			if len(raw) > dbmodel.RelayLogDebugMaxTotalBytes {
				t.Fatalf("debug_info exceeds cap: %d bytes", len(raw))
			}

			// 非管理员视角（Redact）不许看到调试详情。
			if op.RelayLogRedact(*onLog).DebugInfo != nil {
				t.Fatal("redacted log must drop debug_info")
			}
		})
	}
}

func TestInboundDebugHeadersKeepAuthorizedCopy(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer sk-abc")
	h.Set("Proxy-Authorization", "Basic xyz")
	h.Set("X-Api-Key", "k1")
	h.Set("Cookie", "a=b")
	h.Set("X-Auth-Token", "t")
	h.Set("Anthropic-Version", "2023-06-01")
	h.Set("X-Long", strings.Repeat("x", 4096))
	got := map[string]string{}
	for _, item := range debugHeaders(h) {
		got[item.Name] = item.Value
	}
	// pack-1128（用户 11-28 拍板）：凭据类头原样落库，不再隐藏。
	for name, want := range map[string]string{
		"Authorization": "Bearer sk-abc", "Proxy-Authorization": "Basic xyz",
		"X-Api-Key": "k1", "Cookie": "a=b", "X-Auth-Token": "t",
	} {
		if got[name] != want {
			t.Fatalf("pack-1128: %s must be stored verbatim, got %q", name, got[name])
		}
	}
	if got["Anthropic-Version"] != "2023-06-01" {
		t.Fatalf("ordinary header must be kept, got %q", got["Anthropic-Version"])
	}
	if len(got["X-Long"]) > dbmodel.RelayLogDebugMaxHeaderValue {
		t.Fatalf("header value not capped: %d", len(got["X-Long"]))
	}
	// 只读：原头不许被改动。
	if h.Get("Authorization") != "Bearer sk-abc" {
		t.Fatal("debugHeaders must not mutate the source header")
	}
}

func TestCapDebugInfoStaysUnderTotalLimit(t *testing.T) {
	const errorBytes = 17 * 1024
	big := strings.Repeat("v", dbmodel.RelayLogDebugMaxHeaderValue)
	headers := make([]dbmodel.RelayLogDebugHeader, dbmodel.RelayLogDebugMaxHeaders)
	for i := range headers {
		headers[i] = dbmodel.RelayLogDebugHeader{Name: fmt.Sprintf("X-H-%02d", i), Value: big}
	}
	info := &dbmodel.RelayLogDebugInfo{InboundHeaders: headers}
	for i := 0; i < dbmodel.RelayLogDebugMaxCalls; i++ {
		info.Calls = append(info.Calls, dbmodel.RelayLogDebugCall{
			ChannelID: i, RequestHeaders: headers, ResponseHeaders: headers,
			ErrorBody: strings.Repeat("e", errorBytes),
		})
	}
	capDebugInfo(info)
	if len(info.Calls) != dbmodel.RelayLogDebugMaxCalls {
		t.Fatal("metadata trimming dropped error documents")
	}
	for i := range info.Calls {
		if len(info.Calls[i].ErrorBody) != errorBytes {
			t.Fatal("metadata trimming clipped the upstream document")
		}
		info.Calls[i].ErrorBody = "" // Measure the independently bounded metadata.
	}
	raw, _ := json.Marshal(info)
	if len(raw) > dbmodel.RelayLogDebugMaxTotalBytes {
		t.Fatalf("capped debug_info still %d bytes (cap %d)", len(raw), dbmodel.RelayLogDebugMaxTotalBytes)
	}
	if !info.Truncated {
		t.Fatal("capping must set Truncated")
	}
	if len(info.Calls) == 0 {
		t.Fatal("capping must keep at least the latest call")
	}
}

// 普通模式使用失败专用采集，不记录成功调用。
func TestDebugCaptureOffByDefault(t *testing.T) {
	setupRelayErrorDB(t)
	m := NewRelayMetrics(0, 0, "", "m", nil)
	m.enableDebugCapture(http.Header{"Authorization": {"Bearer x"}})
	if m.debug == nil || !m.debug.failuresOnly {
		t.Fatal("normal mode may attach only a failure-only observer")
	}
	ra := &relayAttempt{relayRequest: &relayRequest{metrics: m}}
	if call := ra.debugBeginCall(); call == nil || !call.minimal {
		t.Fatal("normal mode must not create rich debug calls")
	}
	if m.buildDebugInfo(0) != nil {
		t.Fatal("no debug info may be built when debug mode is off")
	}
}

func TestOutboundHeaderCaptureMasksBeforeTruncation(t *testing.T) {
	const configured = "fixture-configured-only"
	const selected = "fixture-attempt-only"
	proxy := "http://user:fixture-proxy-only@invalid.example"
	channel := &dbmodel.Channel{
		Keys:         []dbmodel.ChannelKey{{ChannelKey: configured}},
		CustomHeader: []dbmodel.CustomHeader{{HeaderKey: "X-Provider-Token", HeaderValue: "Bearer fixture-custom"}},
		ChannelProxy: &proxy,
	}
	h := http.Header{
		"aUtHoRiZaTiOn":       {"Bearer fixture-wire-only"},
		"pRoXy-Authorization": {"Basic fixture-proxy-wire"},
		"x-api-key":           {"fixture-one", "fixture-two"},
		"x-GoOg-ApI-kEy":      {"fixture-google"},
		"MJ-API-SECRET":       {"fixture-mj"},
		"X-Boundary":          {strings.Repeat("x", dbmodel.RelayLogDebugMaxHeaderValue-2) + configured},
		"X-Embedded":          {"tag " + selected + " tag"},
		"X-Custom-Copy":       {"prefix:fixture-custom"},
		"X-Proxy-Copy":        {"tag:fixture-proxy-only"},
		"X-Auth-Copy":         {"tag:fixture-wire-only"},
		"X-Multi-Copy":        {"tag:fixture-two"},
		"Anthropic-Version":   {"2023-06-01"},
	}
	original := h.Clone()
	d := &debugRecorder{start: time.Now()}
	d.target(channel, 1, selected)
	call := d.beginTarget()
	req := &http.Request{Header: h}
	call.end(req, nil, nil)
	info := d.build(time.Second, time.Time{})
	if info == nil || len(info.Calls) != 1 || len(info.Calls[0].RequestHeaders) != len(h) {
		t.Fatal("missing persisted header observations")
	}
	for _, header := range info.Calls[0].RequestHeaders {
		if header.Name == "Anthropic-Version" {
			if header.Value != "2023-06-01" {
				t.Fatal("ordinary header changed")
			}
		} else if header.Value != dbmodel.RelayLogDebugHeaderHiddenTag {
			t.Errorf("%s must be entirely masked before byte truncation", header.Name)
		}
	}
	if !reflect.DeepEqual(original, h) {
		t.Fatal("debug capture changed live request headers")
	}
}
