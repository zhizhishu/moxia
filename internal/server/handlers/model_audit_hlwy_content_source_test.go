package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"net/http"
	"net/http/httptest"

	"github.com/zhizhishu/moxia/internal/jobs/model_audit"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"testing"

	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
)

// hlwy 问的是「1..355 取第一个整数」，参考项目（hlwy-ai-checker）只读正文。
// 若正文为空、Content 是从 reasoning_content 回落的，那串数字来自思维链，
// 不是一次取值——必须算无效样本，绝不能进 raw_numbers 污染分布。
func TestHlwySampleOnceRejectsReasoningFallback(t *testing.T) {
	newSender := func(fromReasoning bool) *hlwyFakeSender {
		return &hlwyFakeSender{ask: func(context.Context, modelverify.Ask) (modelverify.Response, error) {
			return modelverify.Response{
				Content:              "217",
				ContentFromReasoning: fromReasoning,
				FinishReason:         "length",
				Usage:                modelverify.Usage{Input: 11, Completion: 7},
			}, nil
		}}
	}

	outcome, fatal, usageInput, usageCompletion := hlwySampleOnce(context.Background(), newSender(true), 0, 0, 0)
	if outcome.Result != op.HlwySlotInvalid {
		t.Fatalf("result = %q, want invalid（思维链回落的正文不算一次取值）", outcome.Result)
	}
	if outcome.Number != 0 || outcome.StrictInteger {
		t.Fatalf("无效样本不该产出数字，number=%d strict=%v", outcome.Number, outcome.StrictInteger)
	}
	if !outcome.Truncated {
		t.Fatal("finish_reason=length 仍必须记为截断证据")
	}
	if fatal != "" {
		t.Fatalf("停轮原因 = %q, want empty（无效回答不是上游拒收）", fatal)
	}
	// 用量照常返回：无效样本也是观测。
	if usageInput != 11 || usageCompletion != 7 {
		t.Fatalf("usage = %d/%d, want 11/7", usageInput, usageCompletion)
	}

	// 同一条回答，只是不来自思维链 → 正常采信，证明判定确实由来源标记驱动。
	valid, validFatal, _, _ := hlwySampleOnce(context.Background(), newSender(false), 0, 0, 0)
	if valid.Result != op.HlwySlotValid || valid.Number != 217 || !valid.StrictInteger {
		t.Fatalf("正文直接给出的 217 应采信，outcome=%+v", valid)
	}
	if validFatal != "" {
		t.Fatalf("停轮原因 = %q, want empty", validFatal)
	}
}

func TestHlwyAnthropicVisibleBlocksEndToEnd(t *testing.T) {
	ctx, _ := hlwyHTTPEnv(t)
	for i, tc := range []struct {
		name, blocks, stop string
		valid, truncated   bool
	}{
		{"plain", `[{"type":"text","text":"217"}]`, "end_turn", true, false},
		{"thinking_then_split_text", `[{"type":"thinking","thinking":"313"},{"type":"text","text":"2"},{"type":"text","text":"17"}]`, "end_turn", true, false},
		{"only_thinking", `[{"type":"thinking","thinking":"313"}]`, "max_tokens", false, true},
		{"visible_truncated", `[{"type":"text","text":"217"}]`, "max_tokens", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages" {
					t.Errorf("path=%s", r.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if _, ok := body["temperature"]; ok {
					t.Error("unexpected explicit temperature")
				}
				if stream, _ := body["stream"].(bool); stream {
					var blocks []struct {
						Type     string `json:"type"`
						Text     string `json:"text"`
						Thinking string `json:"thinking"`
					}
					_ = json.Unmarshal([]byte(tc.blocks), &blocks)
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"fixture\",\"content\":[],\"usage\":{\"input_tokens\":11,\"output_tokens\":0}}}\n\n")
					for idx, b := range blocks {
						if b.Type == "thinking" {
							fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":%d,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n", idx)
							fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":%d,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":%q}}\n\n", idx, b.Thinking)
						} else {
							fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":%d,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n", idx)
							fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":%d,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", idx, b.Text)
						}
						fmt.Fprintf(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":%d}\n\n", idx)
					}
					fmt.Fprintf(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":%q},\"usage\":{\"output_tokens\":7}}\n\n", tc.stop)
					fmt.Fprintf(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"id":"msg_fixture","type":"message","role":"assistant","model":"fixture","content":%s,"stop_reason":%q,"usage":{"input_tokens":11,"output_tokens":7}}`, tc.blocks, tc.stop)
			}))
			defer server.Close()
			ch := model.Channel{Name: fmt.Sprintf("hlwy-native-%d", i), Enabled: true, Model: "fixture", Type: outbound.OutboundTypeAnthropic,
				BaseUrls: []model.BaseUrl{{URL: server.URL}}, Keys: []model.ChannelKey{{Enabled: true, ChannelKey: "fixture-only"}}}
			if err := op.ChannelCreate(&ch, ctx); err != nil {
				t.Fatal(err)
			}
			sender, err := model_audit.NewHlwySender(ch, "fixture", op.AuditEndpointForChannel(ch))
			if err != nil {
				t.Fatal(err)
			}
			out, stop, in, output := hlwySampleOnce(ctx, sender, 0, ch.ID, 0)
			if stop != "" || (out.Result == op.HlwySlotValid) != tc.valid || out.Truncated != tc.truncated ||
				(tc.valid && out.Number != 217) || in != 11 || output != 7 {
				t.Fatalf("out=%+v stop=%q usage=%d/%d", out, stop, in, output)
			}
		})
	}
}

func TestHlwyPauseResumeStrictJobControl(t *testing.T) {
	ctx, ch := hlwyHTTPEnv(t)
	job, _ := hlwyHTTPEnqueue(t, ctx, ch)
	engine := gin.New()
	engine.POST("/pause", pauseHlwyJob)
	engine.POST("/resume", resumeHlwyJob)
	for _, bad := range []string{`{}`, `{"job_id":-1}`, `{"job_id":1,"samples":200}`, `{"job_id":1}{}`} {
		if r := hlwyDo(engine, http.MethodPost, "/pause", []byte(bad)); r.Code != http.StatusBadRequest {
			t.Fatalf("accepted %s: %d", bad, r.Code)
		}
	}
	for _, step := range []struct {
		path string
		code int
	}{{"/resume", 409}, {"/pause", 200}, {"/resume", 200}, {"/resume", 409}} {
		r := hlwyDoJSON(t, engine, http.MethodPost, step.path, map[string]any{"job_id": job.ID})
		if r.Code != step.code {
			t.Fatalf("%s=%d want %d: %s", step.path, r.Code, step.code, r.Body.String())
		}
	}
}
