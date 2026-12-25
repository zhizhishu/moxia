package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/logimage"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

func benchPNG(n int) []byte {
	b := make([]byte, n)
	for i := 8; i < n; i++ {
		b[i] = byte(i*31 + 7)
	}
	copy(b, "\x89PNG\r\n\x1a\n")
	return b
}

func waitArchiveBenchIdle(b *testing.B) {
	b.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := logimage.WaitAttachmentIdle(ctx); err != nil {
		b.Fatalf("wait attachment idle: %v", err)
	}
	logimage.WaitIdle()
}

func runFourPostBenchmark(b *testing.B, enabled bool) {
	b.Helper()
	gin.SetMode(gin.TestMode)
	if err := db.InitDB("sqlite", filepath.Join(b.TempDir(), "octopus.db"), false); err != nil {
		b.Fatalf("init db: %v", err)
	}
	dir := b.TempDir()
	b.Cleanup(logimage.SetDir(dir))
	b.Cleanup(func() {
		waitArchiveBenchIdle(b)
		_ = op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, "false")
		_ = db.Close()
	})
	if err := op.InitCache(); err != nil {
		b.Fatalf("init cache: %v", err)
	}
	waitArchiveBenchIdle(b)
	logimage.ResetAttachmentStatsForTest()
	if err := op.SettingSetString(dbmodel.SettingKeyRelayLogKeepEnabled, "true"); err != nil {
		b.Fatal(err)
	}
	val := "false"
	if enabled {
		val = "true"
	}
	if err := op.SettingSetString(dbmodel.SettingKeyArchiveAsyncEnabled, val); err != nil {
		b.Fatal(err)
	}

	modelName := "bench-4post"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)
		has := func(needle string) bool {
			for _, m := range req.Messages {
				if m["role"] == "tool" {
					if s, _ := m["content"].(string); strings.Contains(s, needle) {
						return true
					}
				}
			}
			return false
		}
		hasA, hasB, hasC := has("A-result-42"), has("B-result-84"), has("C-result-126")
		var message map[string]any
		finish := "tool_calls"
		switch {
		case !hasA && !hasB && !hasC:
			message = map[string]any{"role": "assistant", "tool_calls": []map[string]any{{
				"id": "call_a", "type": "function",
				"function": map[string]any{"name": "step_a", "arguments": `{"seed":"A"}`},
			}}}
		case hasA && !hasB && !hasC:
			message = map[string]any{"role": "assistant", "tool_calls": []map[string]any{{
				"id": "call_b", "type": "function",
				"function": map[string]any{"name": "step_b", "arguments": `{"from_a":"A-result-42"}`},
			}}}
		case hasA && hasB && !hasC:
			message = map[string]any{"role": "assistant", "tool_calls": []map[string]any{{
				"id": "call_c", "type": "function",
				"function": map[string]any{"name": "step_c", "arguments": `{"from_b":"B-result-84"}`},
			}}}
		case hasA && hasB && hasC:
			message = map[string]any{"role": "assistant", "content": "final C-result-126"}
			finish = "stop"
		default:
			http.Error(w, "broken chain", http.StatusInternalServerError)
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"id": "c1", "object": "chat.completion", "created": 1, "model": modelName,
			"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	b.Cleanup(upstream.Close)

	channel := dbmodel.Channel{
		Name: "bench-channel", Type: outbound.OutboundTypeOpenAIChat, Enabled: true,
		BaseUrls: []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:     []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "bench-key"}},
		Model:    modelName, Priority: 1,
	}
	if err := op.ChannelCreate(&channel, context.Background()); err != nil {
		b.Fatalf("create channel: %v", err)
	}
	img := benchPNG(1024)
	imgB64 := base64.StdEncoding.EncodeToString(img)

	beforeStats := logimage.AttachmentStatsSnapshot()
	var firstSum, terminalSum, toolSum time.Duration
	var rounds, finalAnswers int
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		messages := []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": "start"},
				{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + imgB64}},
			},
		}}
		iterRounds := 0
		finalContent := ""
		for round := 0; round < 4; round++ {
			body, _ := json.Marshal(map[string]any{"model": modelName, "messages": messages})
			w := &archiveTimingWriter{}
			c, _ := gin.CreateTestContext(w)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			c.Request = req
			c.Set("api_key_id", 0)
			c.Set("user_id", 0)
			c.Set("request_ip", "127.0.0.1")
			start := time.Now()
			Handler(inbound.InboundTypeOpenAIChat, c)
			end := time.Now()
			rounds++
			iterRounds++
			if w.firstByte().IsZero() {
				firstSum += end.Sub(start)
			} else {
				firstSum += w.firstByte().Sub(start)
			}
			terminalSum += end.Sub(start)
			if c.Writer.Status() != http.StatusOK {
				b.Fatalf("round %d status=%d body=%s", round, c.Writer.Status(), w.body.String())
			}
			var resp struct {
				Choices []struct {
					Message struct {
						Content   string `json:"content"`
						ToolCalls []struct {
							ID       string `json:"id"`
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"message"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(w.body.Bytes(), &resp); err != nil || len(resp.Choices) == 0 {
				b.Fatalf("decode response: %v", err)
			}
			msg := resp.Choices[0].Message
			if len(msg.ToolCalls) == 0 {
				finalContent = msg.Content
				break
			}
			call := msg.ToolCalls[0]
			toolStart := time.Now()
			var result string
			switch call.Function.Name {
			case "step_a":
				if !strings.Contains(call.Function.Arguments, "A") {
					b.Fatalf("step_a args = %s", call.Function.Arguments)
				}
				result = "A-result-42"
			case "step_b":
				if !strings.Contains(call.Function.Arguments, "A-result-42") {
					b.Fatalf("step_b did not depend on A result: %s", call.Function.Arguments)
				}
				result = "B-result-84"
			case "step_c":
				if !strings.Contains(call.Function.Arguments, "B-result-84") {
					b.Fatalf("step_c did not depend on B result: %s", call.Function.Arguments)
				}
				result = "C-result-126"
			default:
				b.Fatalf("unexpected tool %s", call.Function.Name)
			}
			toolSum += time.Since(toolStart)
			messages = append(messages,
				map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id": call.ID, "type": "function",
						"function": map[string]any{"name": call.Function.Name, "arguments": call.Function.Arguments},
					}},
				},
				map[string]any{"role": "tool", "tool_call_id": call.ID, "content": result},
			)
		}
		if iterRounds != 4 || finalContent != "final C-result-126" {
			b.Fatalf("4-post dependent chain incomplete: rounds=%d final=%q", iterRounds, finalContent)
		}
		finalAnswers++
		if enabled {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := logimage.WaitAttachmentIdle(ctx); err != nil {
				cancel()
				b.Fatalf("archive drain: %v", err)
			}
			cancel()
		} else {
			logimage.WaitIdle()
		}
	}
	b.StopTimer()
	if rounds > 0 {
		b.ReportMetric(float64(firstSum)/float64(rounds)/1e6, "first-byte-ms")
		b.ReportMetric(float64(terminalSum)/float64(rounds)/1e6, "round-terminal-ms")
	}
	if rounds > b.N {
		b.ReportMetric(float64(toolSum)/float64(rounds-b.N)/1e3, "local-tool-us")
	}
	if b.N > 0 {
		b.ReportMetric(float64(rounds)/float64(b.N), "rounds/post")
		b.ReportMetric(float64(finalAnswers)/float64(b.N), "effective-events/post")
	}
	afterStats := logimage.AttachmentStatsSnapshot()
	if enabled {
		saved := afterStats.Saved - beforeStats.Saved
		afterArchive := ArchiveCaptureStatsSnapshot()
		b.ReportMetric(float64(afterArchive.SaveLatencyLastNanos)/1e3, "archive-latency-us")
		b.ReportMetric(float64(afterStats.DroppedTotal-beforeStats.DroppedTotal), "archive-drops")
		b.ReportMetric(float64(saved), "archive-saved")
	}
}

func BenchmarkArchiveFourPostDependentTools(b *testing.B) {
	b.Run("off", func(b *testing.B) { runFourPostBenchmark(b, false) })
	b.Run("on", func(b *testing.B) { runFourPostBenchmark(b, true) })
}
