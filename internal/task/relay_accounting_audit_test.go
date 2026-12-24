package task

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/price"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/server/middleware"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestRelayAccountingAudit(t *testing.T) {
	const chatPath = "/v1/chat/completions"
	const imagePath = "/v1/images/generations"
	const delay = 25 * time.Millisecond
	for _, scenario := range []struct {
		name, path, request, upstream string
		code, calls                   int
		cost                          float64
		input, output, cached         int64
	}{
		{"success", chatPath, auditChatBody, auditChatResponse, 200, 1, 0.00235, 11, 7, 3},
		{"failure", chatPath, auditChatBody, "", http.StatusServiceUnavailable, 1, 0, 0, 0, 0},
		{"rescue", chatPath, auditChatBody, auditChatResponse, 200, 2, 0.00235, 11, 7, 3},
		{"race", chatPath, auditChatBody, auditChatResponse, 200, 2, 0.00235, 11, 7, 3},
		{"image", imagePath, `"prompt":"cat"`, auditImageResponse, 200, 1, 0.25, 11, 7, 0},
		{"raw", "/v1/rerank", `"query":"cat","documents":["cat"]`, auditRawResponse, 200, 1, 0.00235, 11, 7, 3},
		{"async", imagePath + "/async", `"prompt":"cat"`, auditImageResponse, 202, 1, 0.25, 11, 7, 0},
		{"video", "/v1/videos", `"prompt":"cat"`, `{"id":"accounting-video","status":"queued"}`, 200, 1, 0.25, 0, 0, 0},
		{"midjourney", "/mj/submit/imagine", `"prompt":"cat"`, `{"code":1,"description":"accepted","result":"accounting-mj"}`, 200, 1, 0.25, 0, 0, 0},
		{"realtime", "/v1/realtime", "", auditRealtimeResponse, 101, 1, 0.00235, 11, 7, 3},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			ctx := setupImageTaskPollTestDB(t)
			balancer.ResetRuntimeTelemetry()
			t.Cleanup(balancer.ResetRuntimeTelemetry)
			middleware.ResetRequestLimits()
			t.Cleanup(middleware.ResetRequestLimits)
			auditMust(t, op.RelayLogClear(ctx, nil))
			auditMust(t, op.SettingSetString(model.SettingKeyRelayLogKeepEnabled, "true"))
			// failure 审计单次上游失败的计费；rescue 则必须实际重派并统计两次尝试。
			previousRescue, err := op.SettingGetString(model.SettingKeyRelayInterventionEnabled)
			auditMust(t, err)
			t.Cleanup(func() {
				auditMust(t, op.SettingSetString(model.SettingKeyRelayInterventionEnabled, previousRescue))
			})
			rescue := "true"
			if scenario.name == "failure" {
				rescue = "false"
			}
			auditMust(t, op.SettingSetString(model.SettingKeyRelayInterventionEnabled, rescue))
			auditMust(t, op.SettingSetString(model.SettingKeyRelayNoBreakerRetryBudgetSec, "5"))
			auditMust(t, op.SettingSetString(model.SettingKeyAsyncImageEnabled, "true"))
			auditMust(t, op.SettingSetString(model.SettingKeyStatsTimezone, "UTC"))
			auditMust(t, op.SettingSetString(model.SettingKeyUserRequestLimit, `{"enabled":true,"window_minutes":1,"max_requests":0,"max_success":1}`))

			user := createImageTaskPollTestUser(t, ctx, 10)
			key := model.APIKey{UserID: user.ID, Name: "accounting-audit", APIKey: "sk-moxia-accounting-audit-fixture", Enabled: true}
			auditMust(t, op.APIKeyCreate(&key, ctx))
			plan := model.AccessPlan{Slug: "accounting-audit", DisplayName: "Accounting audit", Enabled: true}
			auditMust(t, op.AccessPlanCreate(&plan, ctx))
			auditMust(t, op.UserAccessPlanSet(user.ID, []int{plan.ID}, plan.ID, ctx))
			auditMust(t, op.APIKeyAccessPlanSet(key.ID, []int{plan.ID}, plan.ID, ctx))

			modelName := "accounting-audit-" + scenario.name
			if scenario.name == "midjourney" {
				modelName = "mj_imagine"
			}
			prices := model.LLMPrice{Input: 100, Output: 200, CacheRead: 50}
			switch scenario.name {
			case "image", "async", "video", "midjourney":
				prices.PerCall = 0.25
			}
			var originalPrice model.LLMPrice
			if previous := price.GetLLMPrice(modelName); previous != nil {
				originalPrice = *previous
			}
			price.SetLLMPrice(modelName, prices)
			t.Cleanup(func() { price.SetLLMPrice(modelName, originalPrice) })

			var calls atomic.Int32
			var upstreamElapsedMS atomic.Int64
			hedgeArrived := make(chan struct{}, 1)
			channel := model.Channel{
				Name: modelName, Model: modelName, Type: outbound.OutboundTypeOpenAIChat, Enabled: true, Priority: 1,
				Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "key-primary"}},
			}
			if scenario.name == "rescue" || scenario.name == "race" {
				channel.Keys = append(channel.Keys, model.ChannelKey{Enabled: scenario.name == "race", ChannelKey: "key-secondary"})
				channel.RaceMode = scenario.name == "race"
				channel.DisableCircuitBreaker = scenario.name == "rescue"
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if scenario.name == "realtime" {
					serveAccountingAuditRealtime(t, w, r, scenario.upstream, delay, &calls, &upstreamElapsedMS)
					return
				}
				if (scenario.name == "video" || scenario.name == "midjourney") &&
					(r.Method != http.MethodPost || r.URL.Path != scenario.path) {
					t.Errorf("unexpected fixture request: %s %s", r.Method, r.URL.Path)
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Errorf("read fake upstream request: %v", err)
					return
				}
				hit := calls.Add(1)
				secondary := r.Header.Get("Authorization") == "Bearer key-secondary"
				if scenario.name == "race" {
					if secondary {
						hedgeArrived <- struct{}{}
						select {
						case <-r.Context().Done():
						case <-time.After(4 * time.Second):
							t.Error("race did not cancel the losing request")
						}
						return
					}
					select {
					case <-hedgeArrived:
					case <-time.After(4 * time.Second):
						t.Error("race did not send the second key")
						w.WriteHeader(http.StatusBadGateway)
						return
					}
				}
				started := time.Now()
				time.Sleep(delay)
				if scenario.name == "rescue" && hit == 1 {
					// Commit the switch just as the admin endpoint does. A cache-only
					// change doesn't authorize the replacement at the next dispatch.
					off, on := false, true
					if _, err := op.ChannelUpdate(&model.ChannelUpdateRequest{
						ID: channel.ID,
						KeysToUpdate: []model.ChannelKeyUpdateRequest{
							{ID: channel.Keys[0].ID, Enabled: &off},
							{ID: channel.Keys[1].ID, Enabled: &on},
						},
					}, ctx); err != nil {
						t.Errorf("switch channel keys: %v", err)
					}
				}
				if scenario.name == "failure" || (scenario.name == "rescue" && hit == 1) {
					upstreamElapsedMS.Add(time.Since(started).Milliseconds())
					http.Error(w, `{"error":{"type":"server_error","message":"fixture upstream unavailable"}}`, http.StatusInternalServerError)
					return
				}
				if scenario.name == "rescue" && !secondary {
					t.Error("automatic rescue did not use the new key")
				}
				w.Header().Set("Content-Type", "application/json")
				upstreamElapsedMS.Add(time.Since(started).Milliseconds())
				_, _ = io.WriteString(w, scenario.upstream)
			}))
			t.Cleanup(upstream.Close)
			channel.BaseUrls = []model.BaseUrl{{URL: upstream.URL}}
			auditMust(t, op.ChannelCreate(&channel, ctx))
			// 用户档位的硬边界：Key 显式持有这一档且请求显式按这一档选路（X-Octopus-Plan），
			// 档内没有这条模型的路由规则就是 404——夹具必须把场景渠道作为这一档的路由目标
			// 钉进去，请求才走得到上游。与 internal/relay/request_limit_endpoint_buckets_test.go
			// 的 bindPlanRouteChannel 同一口径：只补夹具，断言一个都不改。
			if _, err := op.AccessPlanUpdateRouteTargets(plan.ID, []model.AccessRouteTarget{{
				AccessPlanID:  plan.ID,
				RequestModel:  modelName,
				ChannelID:     channel.ID,
				UpstreamModel: modelName,
				Priority:      1,
				Weight:        1,
				Enabled:       true,
			}}, ctx); err != nil {
				t.Fatalf("bind scenario channel into plan: %v", err)
			}

			var admission modelAccessAdmission
			router := gin.New()
			method := http.MethodPost
			if scenario.name == "realtime" {
				method = http.MethodGet
			}
			realtimeSaved := make(chan struct{})
			router.Handle(method, scenario.path, middleware.APIKeyAuth(), func(c *gin.Context) {
				slot, ok := middleware.RequestLimitAdmissionOf(c)
				admission = modelAccessAdmission{planID: slot.PlanID, admitted: ok}
				switch scenario.name {
				case "image":
					relay.ImagesHandler("/images/generations", c)
				case "raw":
					relay.RawProtocolHandler(relay.RawProtocolOptions{Endpoint: "/rerank", Name: "rerank"}, c)
				case "async":
					relay.ImagesAsyncSubmit(model.ImageTaskEndpointGenerations, c)
				case "video":
					relay.VideosHandler(c)
				case "midjourney":
					relay.MidjourneySubmitHandler(c, relay.MidjourneyModeImagine)
				case "realtime":
					defer close(realtimeSaved)
					relay.GrokRealtimeHandler(c)
				default:
					relay.Handler(inbound.InboundTypeOpenAIChat, c)
				}
			})
			router.POST("/v1/responses", middleware.APIKeyAuth(), func(c *gin.Context) {
				c.Status(http.StatusTeapot)
			})
			request := func(path, body string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+key.APIKey)
				req.Header.Set("X-Octopus-Plan", plan.Slug)
				router.ServeHTTP(rec, req)
				return rec
			}

			before := takeAccountingAuditSnapshot(channel.ID, key.ID)
			var rec *httptest.ResponseRecorder
			if scenario.name == "realtime" {
				gateway := httptest.NewServer(router)
				t.Cleanup(gateway.Close)
				runAccountingAuditRealtime(t, gateway.URL, modelName, key.APIKey, plan.Slug, realtimeSaved)
			} else {
				body := fmt.Sprintf(`{"model":%q,%s}`, modelName, scenario.request)
				if scenario.name == "midjourney" {
					body = "{" + scenario.request + "}"
				}
				rec = request(scenario.path, body)
				if rec.Code != scenario.code {
					t.Fatalf("response=%d, want %d: %s", rec.Code, scenario.code, rec.Body)
				}
			}
			if !admission.admitted || admission.planID != plan.ID {
				t.Fatalf("request limit admission=%+v, want actual plan %d", admission, plan.ID)
			}
			if scenario.name == "async" {
				if calls.Load() != 0 {
					t.Fatal("async submission sent upstream before the worker ran")
				}
				var receipt struct {
					ID string `json:"task_id"`
				}
				auditMust(t, json.Unmarshal(rec.Body.Bytes(), &receipt))
				var err error
				task, err := op.ImageTaskGetForOwner(ctx, receipt.ID, key.ID, user.ID)
				auditMust(t, err)
				executeOneImageTask(ctx, *task)
				task, err = op.ImageTaskGetForOwner(ctx, receipt.ID, key.ID, user.ID)
				auditMust(t, err)
				if task.Status != model.ImageTaskStatusCompleted {
					t.Fatalf("worker task status=%s: %s", task.Status, task.ErrorMessage)
				}
			}
			if got := int(calls.Load()); got != scenario.calls {
				t.Fatalf("upstream calls=%d, want %d", got, scenario.calls)
			}

			after := takeAccountingAuditSnapshot(channel.ID, key.ID)
			logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
			auditMust(t, err)
			if len(logs) != 1 || logs[0].UserID != user.ID || logs[0].APIKeyID != key.ID {
				t.Fatalf("expected one request log for the caller, got %d", len(logs))
			}
			entry, err := op.RelayLogGetByID(ctx, logs[0].ID, nil)
			auditMust(t, err)
			if entry.UseTime < int(delay.Milliseconds()) {
				t.Fatalf("request time %dms omits the fake upstream delay", entry.UseTime)
			}
			want := model.StatsUsage{
				RequestSuccess: 1, WaitTime: int64(entry.UseTime), TotalCost: scenario.cost,
				InputToken: scenario.input, OutputToken: scenario.output, CacheHitToken: scenario.cached, CacheInputToken: scenario.input,
			}
			if scenario.name == "failure" {
				want.RequestSuccess, want.RequestFailed = 0, 1
				id := fmt.Sprint(entry.ID)
				if entry.ID <= 0 || rec.Header().Get("X-Request-ID") != id {
					t.Errorf("public request id=%q, want persisted log id %s", rec.Header().Get("X-Request-ID"), id)
				}
				var payload struct {
					Error struct{ Type, Code, Message string }
				}
				auditMust(t, json.Unmarshal(rec.Body.Bytes(), &payload))
				wantMessage := "Service temporarily unavailable, please retry later. (request id: " + id + ")"
				if payload.Error.Type != "server_error" || payload.Error.Code != "service_unavailable" || payload.Error.Message != wantMessage {
					t.Errorf("wrong public failure for request %s: %s", id, rec.Body)
				}
			}
			if entry.AccessPlanID != plan.ID {
				t.Errorf("relay log plan=%d, want authorized plan %d", entry.AccessPlanID, plan.ID)
			}
			for _, item := range []struct {
				label         string
				before, after model.StatsMetrics
			}{
				{"global.total", before.total, after.total},
				{"global.daily", before.daily, after.daily},
				{"global.hourly", before.hourly, after.hourly},
				{"api-key", before.key, after.key},
			} {
				checkAuditUsage(t, item.label, auditStatsDelta(item.before, item.after), want)
			}
			// The channel tracks completed upstream attempts. The request and
			// user aggregates track the entire request, including rescue waits.
			wantChannel := want
			wantChannel.WaitTime = 0
			var countedAttempts int
			for _, attempt := range entry.Attempts {
				if attempt.ChannelID == channel.ID && attempt.Msg != model.AttemptMsgRacedOut &&
					(attempt.Status == model.AttemptSuccess || attempt.Status == model.AttemptFailed) {
					countedAttempts++
					wantChannel.WaitTime += int64(attempt.Duration)
				}
			}
			wantAttempts := 1
			if scenario.name == "rescue" {
				wantAttempts = 2
				wantChannel.RequestFailed = 1
			}
			if countedAttempts != wantAttempts {
				t.Errorf("channel had %d completed attempts, want %d", countedAttempts, wantAttempts)
			}
			elapsed := upstreamElapsedMS.Load()
			if elapsed < int64(wantAttempts)*delay.Milliseconds() {
				t.Fatalf("fake upstream recorded %dms, want at least %dms", elapsed, int64(wantAttempts)*delay.Milliseconds())
			}
			if wantChannel.WaitTime < elapsed {
				t.Errorf("completed attempt time=%dms, want at least the measured upstream time %dms", wantChannel.WaitTime, elapsed)
			}
			channelDelta := auditStatsDelta(before.channel, after.channel)
			switch {
			case wantChannel.WaitTime >= elapsed && channelDelta.WaitTime != wantChannel.WaitTime:
				t.Errorf("channel.wait_time delta=%dms, want %dms from completed attempts", channelDelta.WaitTime, wantChannel.WaitTime)
			case channelDelta.WaitTime < elapsed || channelDelta.WaitTime > int64(entry.UseTime):
				t.Errorf("channel.wait_time delta=%dms, want within measured upstream time %dms and end-to-end time %dms",
					channelDelta.WaitTime, elapsed, entry.UseTime)
			}
			channelDelta.WaitTime, wantChannel.WaitTime = 0, 0
			checkAuditUsage(t, "channel", channelDelta, wantChannel)

			day := time.Unix(entry.Time, 0).UTC().Format(time.DateOnly)
			rng, err := op.ParseStatsRange(day, day)
			auditMust(t, err)
			for _, group := range []struct {
				by string
				id int
			}{{op.StatsByUser, user.ID}, {op.StatsByAPIKey, key.ID}, {op.StatsByPlan, plan.ID}, {op.StatsByChannel, channel.ID}} {
				report, err := op.StatsBreakdownGet(ctx, rng, group.by, 0)
				auditMust(t, err)
				var usage model.StatsUsage
				for _, item := range report.Items {
					if item.ID == group.id {
						usage = item.StatsUsage
					}
				}
				checkAuditUsage(t, "dashboard."+group.by, usage, want)
			}
			afterUser, err := op.UserGet(user.ID)
			auditMust(t, err)
			checkAuditCost(t, "user.balance", user.Balance-afterUser.Balance, scenario.cost)
			userUsage, err := op.UserUsage(user.ID, op.UserUsageRangeAll, ctx)
			auditMust(t, err)
			checkAuditUserUsage(t, "user.usage", userUsage, want)
			apiKeyUsage, err := op.APIKeyUsage(key.ID, op.UserUsageRangeAll, afterUser, ctx)
			auditMust(t, err)
			checkAuditUserUsage(t, "api-key.usage", apiKeyUsage, want)
			stored, err := op.ChannelGet(channel.ID, ctx)
			auditMust(t, err)
			winner := 0
			if scenario.name == "rescue" {
				winner = 1
			}
			for i, upstreamKey := range stored.Keys {
				var expectedCost float64
				if i == winner {
					expectedCost = scenario.cost
				}
				checkAuditCost(t, upstreamKey.ChannelKey+".cost", upstreamKey.TotalCost, expectedCost)
				runtime := balancer.SnapshotKeyRuntime(channel.ID, upstreamKey.ID, modelName)
				wantStatus := http.StatusOK
				wantSuccess, wantFailure := int64(1), int64(0)
				minLatency := float64(elapsed)
				switch {
				case scenario.name == "race" && i != winner:
					wantStatus, wantSuccess, minLatency = 0, 0, 0
				case scenario.name == "rescue" && i != winner:
					// This fixture disables the breaker to force timed automatic rescue.
					wantStatus, wantSuccess, minLatency = http.StatusInternalServerError, 0, 0
				case scenario.name == "rescue":
					minLatency = float64(delay.Milliseconds())
				case scenario.name == "failure":
					wantStatus, wantSuccess, wantFailure = http.StatusInternalServerError, 0, 1
				case scenario.name == "realtime":
					wantStatus = http.StatusSwitchingProtocols
				}
				if upstreamKey.StatusCode != wantStatus || (upstreamKey.LastUseTimeStamp != 0) != (wantStatus != 0) {
					t.Errorf("%s status=%d last_use=%d, want status=%d last_use_written=%t",
						upstreamKey.ChannelKey, upstreamKey.StatusCode, upstreamKey.LastUseTimeStamp, wantStatus, wantStatus != 0)
				}
				if runtime.RequestSuccess != wantSuccess || runtime.RequestFailed != wantFailure || runtime.LatencyEWMAms < minLatency {
					t.Errorf("%s routing success=%d fail=%d latency=%.1fms, want %d/%d/at least %.1fms",
						upstreamKey.ChannelKey, runtime.RequestSuccess, runtime.RequestFailed, runtime.LatencyEWMAms, wantSuccess, wantFailure, minLatency)
				}
			}
			probe := request("/v1/responses", `{"model":"accounting-admission-only"}`)
			wantProbe := http.StatusTooManyRequests
			if scenario.name == "failure" {
				wantProbe = http.StatusTeapot
			}
			if probe.Code != wantProbe {
				t.Errorf("user×plan success-slot probe=%d, want %d: %s", probe.Code, wantProbe, probe.Body)
			}
		})
	}
}

const (
	auditChatBody         = `"messages":[{"role":"user","content":"hello"}]`
	auditChatResponse     = `{"id":"chatcmpl-accounting","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18,"prompt_tokens_details":{"cached_tokens":3}}}`
	auditImageResponse    = `{"created":1700000000,"data":[{"url":"https://images.example/fixture.png"}],"usage":{"input_tokens":11,"output_tokens":7}}`
	auditRawResponse      = `{"results":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18,"prompt_tokens_details":{"cached_tokens":3}}}`
	auditRealtimeResponse = `{"type":"response.done","response":{"id":"accounting-round","status":"completed","usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18,"input_token_details":{"cached_tokens":3}}}}`
)

func serveAccountingAuditRealtime(t *testing.T, w http.ResponseWriter, r *http.Request, response string,
	delay time.Duration, calls *atomic.Int32, elapsedMS *atomic.Int64) {
	t.Helper()
	if r.URL.Path != "/v1/realtime" {
		t.Errorf("unexpected fixture WS path: %s", r.URL.Path)
	}
	upgrader := websocket.Upgrader{}
	socket, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		t.Errorf("upgrade fixture WS: %v", err)
		return
	}
	defer socket.Close()
	_ = socket.SetReadDeadline(time.Now().Add(5 * time.Second))
	var frame struct {
		Type string `json:"type"`
	}
	if err := socket.ReadJSON(&frame); err != nil || frame.Type != "response.create" {
		t.Errorf("fixture WS received %q, err=%v", frame.Type, err)
		return
	}
	calls.Add(1)
	started := time.Now()
	time.Sleep(delay)
	elapsedMS.Add(time.Since(started).Milliseconds())
	if err := socket.WriteMessage(websocket.TextMessage, []byte(response)); err != nil {
		t.Errorf("fixture WS reply: %v", err)
		return
	}
	if _, _, err := socket.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
		t.Errorf("fixture WS close: %v", err)
	}
}

func runAccountingAuditRealtime(t *testing.T, gatewayURL, modelName, apiKey, planSlug string, saved <-chan struct{}) {
	t.Helper()
	header := http.Header{"Authorization": {"Bearer " + apiKey}, "X-Octopus-Plan": {planSlug}}
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	socket, response, err := dialer.Dial("ws"+strings.TrimPrefix(gatewayURL, "http")+"/v1/realtime?model="+modelName, header)
	if err != nil {
		if response != nil {
			defer response.Body.Close()
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("dial gateway WS: %v HTTP %d: %s", err, response.StatusCode, body)
		}
		t.Fatalf("dial gateway WS: %v", err)
	}
	defer socket.Close()
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("gateway WS upgrade status=%d, want 101", response.StatusCode)
	}
	auditMust(t, socket.SetReadDeadline(time.Now().Add(5*time.Second)))
	auditMust(t, socket.WriteJSON(map[string]string{"type": "response.create"}))
	var frame struct {
		Type string `json:"type"`
	}
	auditMust(t, socket.ReadJSON(&frame))
	if frame.Type != "response.done" {
		t.Fatalf("gateway WS sent %q, want response.done", frame.Type)
	}
	auditMust(t, socket.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second)))
	select {
	case <-saved:
	case <-time.After(5 * time.Second):
		t.Fatal("gateway WS did not finish accounting after close")
	}
}

type modelAccessAdmission struct {
	planID   int
	admitted bool
}

type accountingAuditSnapshot struct {
	total, daily, hourly, key, channel model.StatsMetrics
}

func takeAccountingAuditSnapshot(channelID, keyID int) accountingAuditSnapshot {
	snapshot := accountingAuditSnapshot{
		total:   op.StatsTotalGet().StatsMetrics,
		daily:   op.StatsTodayGet().StatsMetrics,
		key:     op.StatsAPIKeyGet(keyID).StatsMetrics,
		channel: op.StatsChannelGet(channelID).StatsMetrics,
	}
	for _, hour := range op.StatsHourlyGet() {
		snapshot.hourly.Add(hour.StatsMetrics)
	}
	return snapshot
}

func auditStatsDelta(before, after model.StatsMetrics) model.StatsUsage {
	return model.StatsUsage{
		RequestSuccess:  after.RequestSuccess - before.RequestSuccess,
		RequestFailed:   after.RequestFailed - before.RequestFailed,
		InputToken:      after.InputToken - before.InputToken,
		OutputToken:     after.OutputToken - before.OutputToken,
		CacheHitToken:   after.CacheHitToken - before.CacheHitToken,
		CacheWriteToken: after.CacheWriteToken - before.CacheWriteToken,
		CacheInputToken: after.CacheInputToken - before.CacheInputToken,
		TotalCost:       (after.InputCost + after.OutputCost) - (before.InputCost + before.OutputCost),
		WaitTime:        after.WaitTime - before.WaitTime,
	}
}

func checkAuditUsage(t *testing.T, label string, got, want model.StatsUsage) {
	t.Helper()
	checkAuditCost(t, label+".cost", got.TotalCost, want.TotalCost)
	got.TotalCost, want.TotalCost = 0, 0
	if got != want {
		t.Errorf("%s delta=%+v, want %+v", label, got, want)
	}
}

func checkAuditCost(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("%s delta=%.9f, want %.9f", label, got, want)
	}
}

func checkAuditUserUsage(t *testing.T, label string, got model.UserUsageResponse, want model.StatsUsage) {
	t.Helper()
	checkAuditCost(t, label+".cost", got.TotalCost, want.TotalCost)
	if got.RequestSuccess != want.RequestSuccess || got.RequestFailed != want.RequestFailed ||
		got.InputTokens != want.InputToken || got.OutputTokens != want.OutputToken {
		t.Errorf("%s delta success=%d failed=%d input=%d output=%d, want %d/%d/%d/%d",
			label, got.RequestSuccess, got.RequestFailed, got.InputTokens, got.OutputTokens,
			want.RequestSuccess, want.RequestFailed, want.InputToken, want.OutputToken)
	}
}

func auditMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
