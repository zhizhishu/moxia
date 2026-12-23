package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	tmodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func TestHostedImageResponsesCandidateSweep(t *testing.T) {
	const toolsJSON = `[{"type":"image_generation","model":"tool-model","size":"1024x1024","partial_images":0,"watermark":false,"future":{"nested":true}}]`
	for _, tc := range []struct {
		name        string
		choice      string
		hasResponse bool
	}{
		{"bare", `{"type":"image_generation"}`, true},
		{"auto", `"auto"`, true},
		{"unsupported", `"auto"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, profileID, _ := rpcNeutralSetup(t)
			rpcDisableRescue(t)
			// 本用例锁的是「同协议 hosted image 候选隔离」与 skip 审计，不是公开错误档位；
			// 统一档位（默认）会把这条本地 503 投影成 service_unavailable，另一种契约。
			setIdleSetting(t, dbmodel.SettingKeyUpstreamErrorBodyMode, "redacted_upstream")
			balancer.ResetRuntimeTelemetry()
			if err := op.RelayLogClear(ctx, nil); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = op.RelayLogClear(ctx, nil) })
			main := "hosted-main-" + tc.name
			rule := rpcRule(t, ctx, profileID, main, dbmodel.GroupModeSpreadTiered)
			var wrong, right atomic.Int32
			reject := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				wrong.Add(1)
				http.Error(w, "unexpected upstream", http.StatusBadRequest)
			}))
			t.Cleanup(reject.Close)
			wrongChannels := []dbmodel.Channel{
				hostedRouteChannel(t, ctx, "first-chat", outbound.OutboundTypeOpenAIChat, reject.URL),
				hostedRouteChannel(t, ctx, "second-gemini", outbound.OutboundTypeGemini, reject.URL),
			}
			for i, ch := range wrongChannels {
				rpcTarget(t, ctx, rule.ID, ch.ID, 3-i)
			}
			if tc.hasResponse {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					right.Add(1)
					if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
						t.Errorf("upstream = %s %s", r.Method, r.URL.Path)
					}
					var got map[string]any
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
						t.Error(err)
					}
					for key, raw := range map[string]string{"tools": toolsJSON, "tool_choice": tc.choice} {
						var want any
						if err := json.Unmarshal([]byte(raw), &want); err != nil || !reflect.DeepEqual(got[key], want) {
							t.Errorf("%s = %#v, want %s (fixture %v)", key, got[key], raw, err)
						}
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture\",\"object\":\"response\",\"model\":\"upstream-model\",\"status\":\"completed\",\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}\n\n")
				}))
				t.Cleanup(up.Close)
				ch := hostedRouteChannel(t, ctx, "third-responses", outbound.OutboundTypeOpenAIResponse, up.URL)
				rpcTarget(t, ctx, rule.ID, ch.ID, 1)
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			wire := fmt.Sprintf(`{"model":%q,"input":"draw","tools":%s,"tool_choice":%s,"stream":false}`, main, toolsJSON, tc.choice)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(wire))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set("api_key_id", 0)
			c.Set("user_id", 0)
			c.Set("request_ip", "127.0.0.1")
			Handler(inbound.InboundTypeOpenAIResponse, c)
			if wrong.Load() != 0 {
				t.Fatalf("incompatible channels received %d requests", wrong.Load())
			}
			if tc.hasResponse {
				if right.Load() != 1 || rec.Code != http.StatusOK {
					t.Fatalf("Responses hits=%d; reply=%d %s", right.Load(), rec.Code, rec.Body)
				}
			} else {
				var reply struct{ Error struct{ Code string } }
				if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != http.StatusServiceUnavailable ||
					reply.Error.Code != "moxia_responses_hosted_image_unsupported" {
					t.Fatalf("unexpected route error %d %s (%v)", rec.Code, rec.Body, err)
				}
			}
			logs, err := op.RelayLogList(ctx, nil, nil, 1, 10, nil)
			if err != nil || len(logs) != 1 {
				t.Fatalf("relay log count=%d err=%v", len(logs), err)
			}
			for _, ch := range wrongChannels {
				var skips int
				for _, a := range logs[0].Attempts {
					if a.ChannelID == ch.ID && a.Status == dbmodel.AttemptSkipped &&
						a.ChannelKeyID == 0 && a.Msg == responsesHostedImageUnsupportedReason {
						skips++
					}
				}
				health := balancer.SnapshotKeyRuntime(ch.ID, ch.Keys[0].ID, "upstream-model")
				stored, err := op.ChannelGet(ch.ID, ctx)
				if err != nil || len(stored.Keys) != 1 || stored.Keys[0].LastUseTimeStamp != 0 ||
					health.ConsecutiveFailures != 0 || health.RequestFailed != 0 || skips != 1 {
					t.Fatalf("channel %s: skips=%d health=%+v err=%v", ch.Name, skips, health, err)
				}
			}
		})
	}
}

func hostedRouteChannel(t *testing.T, ctx context.Context, name string, kind outbound.OutboundType, endpoint string) dbmodel.Channel {
	t.Helper()
	ch := dbmodel.Channel{
		Name: name, Type: kind, Enabled: true, Model: "upstream-model",
		BaseUrls: []dbmodel.BaseUrl{{URL: endpoint}}, Keys: []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "fixture"}},
	}
	if err := op.ChannelCreate(&ch, ctx); err != nil {
		t.Fatal(err)
	}
	balancer.ResetChannel(ch.ID)
	return ch
}

// Positive controls traverse the same Responses handler and a Chat-type channel,
// rather than only checking that the new predicate is false.
func TestHostedImageIsolationLeavesExistingRoutesIntact(t *testing.T) {
	for _, tc := range []struct{ name, tools, path, reply string }{
		{"gpt-image-2", `[{"type":"image_generation"}]`, "/v1/images/generations",
			`{"created":1,"data":[{"b64_json":"aW1n"}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`},
		{"function-main", `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`, "/v1/chat/completions",
			`{"id":"chatcmpl_fixture","object":"chat.completion","model":"function-main","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupRelayKeyRetryDB(t)
			var hits atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.URL.Path != tc.path {
					t.Errorf("upstream path = %s, want %s", r.URL.Path, tc.path)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.reply)
			}))
			t.Cleanup(up.Close)
			createImageBridgeGroup(t, ctx, up.URL, tc.name, tc.name, outbound.OutboundTypeOpenAIChat)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := fmt.Sprintf(`{"model":%q,"input":"draw","tools":%s,"stream":false}`, tc.name, tc.tools)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set("api_key_id", 0)
			c.Set("user_id", 0)
			c.Set("request_ip", "127.0.0.1")
			Handler(inbound.InboundTypeOpenAIResponse, c)
			if hits.Load() != 1 || rec.Code != http.StatusOK {
				t.Fatalf("upstream hits=%d reply=%d %s", hits.Load(), rec.Code, rec.Body)
			}
		})
	}
}

func TestHostedImageResponsesIsolationBoundary(t *testing.T) {
	hosted := tmodel.InternalLLMRequest{Model: "main", RawAPIFormat: tmodel.APIFormatOpenAIResponse, Tools: []tmodel.Tool{{Type: "image_generation"}}}
	if isResponsesHostedImageToolRequest(nil) || !isResponsesHostedImageToolRequest(&hosted) {
		t.Fatal("hosted tool classification")
	}
	for _, kind := range []outbound.OutboundType{outbound.OutboundTypeOpenAIChat, outbound.OutboundTypeCustomOpenAIChat,
		outbound.OutboundTypeGemini, outbound.OutboundTypeAnthropic, outbound.OutboundTypeOpenAIResponse} {
		if isResponsesHostedImageCompatibleChannelType(kind) != (kind == outbound.OutboundTypeOpenAIResponse) {
			t.Errorf("incorrect hosted-image route for %v", kind)
		}
	}
	for _, model := range []string{"gpt-image-2", "gemini-nano-banana-3"} {
		hosted.Model = model
		if !hosted.IsDirectImageModelRequest() || isResponsesHostedImageToolRequest(&hosted) {
			t.Fatalf("direct image model %s was restricted", model)
		}
	}
	hosted.Model = "main"
	hosted.Tools = []tmodel.Tool{{Type: "function"}}
	if isResponsesHostedImageToolRequest(&hosted) {
		t.Fatal("ordinary function tool restricted")
	}
	hosted.RawAPIFormat = tmodel.APIFormatGeminiContents
	hosted.Tools = []tmodel.Tool{{Type: "image_generation"}}
	if isResponsesHostedImageToolRequest(&hosted) {
		t.Fatal("non-Responses request restricted")
	}
}
