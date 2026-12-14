package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

// 生成中途实时刹停（方案 B1）的 writer 单测：httptest + gin.CreateTestContext，不发真实网络请求。

func replyGuardTestJSON(checkReasoning bool) string {
	return fmt.Sprintf(`{"enabled":true,"scope":"global","reply_guard":{"enabled":true,"check_reasoning":%t,"rules":[{"id":"brand","name":"brand","enabled":true,"keywords":["DeepSeek"]}]}}`, checkReasoning)
}

func replyGuardTestGuard(t *testing.T, checkReasoning bool) *requestaudit.CompiledReplyGuard {
	t.Helper()
	cfg, err := requestaudit.ParseConfig(replyGuardTestJSON(checkReasoning))
	if err != nil {
		t.Fatalf("parse reply guard config: %v", err)
	}
	guard := cfg.ReplyGuard.Compiled()
	if guard == nil {
		t.Fatal("reply guard config did not compile")
	}
	return guard
}

func replyGuardTestWriter(t *testing.T, protocol inbound.InboundType, contentType string, status int, guard *requestaudit.CompiledReplyGuard) (*replyGuardWriter, *gin.Context, *httptest.ResponseRecorder, *atomic.Int32) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/reply-guard", nil)
	if contentType != "" {
		c.Header("Content-Type", contentType)
	}
	if status != 0 {
		c.Status(status)
	}
	var cancels atomic.Int32
	w := newReplyGuardWriter(c, guard, protocol, func() { cancels.Add(1) })
	c.Writer = w
	return w, c, recorder, &cancels
}

func replyGuardWrite(t *testing.T, w *replyGuardWriter, events ...string) {
	t.Helper()
	for _, event := range events {
		if _, err := w.Write([]byte(event)); err != nil {
			t.Fatalf("write SSE event: %v", err)
		}
	}
}

func replyGuardChatEvent(content string) string {
	return fmt.Sprintf("data: {\"id\":\"chatcmpl-guard\",\"object\":\"chat.completion.chunk\",\"created\":7,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", content)
}

func replyGuardChatReasoningEvent(content string) string {
	return fmt.Sprintf("data: {\"id\":\"chatcmpl-guard\",\"created\":7,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":%q}}]}\n\n", content)
}

const (
	replyGuardResponsesCreated = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"m\",\"created_at\":9}}\n\n"
	replyGuardAnthropicStart   = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"output_tokens\":3}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
	replyGuardAnthropicPing    = "event: ping\ndata: {\"type\":\"ping\"}\n\n"
)

func replyGuardResponsesDelta(delta string) string {
	return fmt.Sprintf("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":%q}\n\n", delta)
}

func replyGuardAnthropicTextDelta(text string) string {
	return fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", text)
}

func replyGuardMustContain(t *testing.T, output string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}

func replyGuardMustNotContain(t *testing.T, output string, banned ...string) {
	t.Helper()
	for _, word := range banned {
		if strings.Contains(output, word) {
			t.Fatalf("output leaks %q:\n%s", word, output)
		}
	}
}

func TestReplyGuardChatStreamStopsAcrossChunks(t *testing.T) {
	guard := replyGuardTestGuard(t, false)
	w, _, recorder, cancels := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, guard)
	replyGuardWrite(t, w, replyGuardChatEvent("Hello "), replyGuardChatEvent("Deep"), replyGuardChatEvent("Seek"))
	if got := cancels.Load(); got != 1 {
		t.Fatalf("cancel during Write = %d, want 1 (before finish)", got)
	}
	out := recorder.Body.String()
	replyGuardMustContain(t, out, "Hello ", `"finish_reason":"content_filter"`, "data: [DONE]\n\n")
	replyGuardMustNotContain(t, out, "DeepSeek", "Seek")
	if strings.Count(out, "[DONE]") != 1 {
		t.Fatalf("want exactly one [DONE]:\n%s", out)
	}
	before := recorder.Body.Len()
	if _, err := w.Write([]byte(replyGuardChatEvent("Seek"))); err != nil {
		t.Fatalf("post-stop write: %v", err)
	}
	if recorder.Body.Len() != before {
		t.Fatal("bytes after stop were not discarded")
	}
	if status, err := w.finish(200, context.Canceled); status != 200 || err != nil {
		t.Fatalf("finish after stop = (%d, %v), want (200, nil)", status, err)
	}
}

func TestReplyGuardResponsesStreamStopsAcrossChunks(t *testing.T) {
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIResponse, "text/event-stream", 200, replyGuardTestGuard(t, false))
	replyGuardWrite(t, w, replyGuardResponsesCreated, replyGuardResponsesDelta("Hello "), replyGuardResponsesDelta("Deep"), replyGuardResponsesDelta("Seek"))
	out := recorder.Body.String()
	replyGuardMustContain(t, out, "event: response.output_text.done", "event: response.incomplete", `"reason":"content_filter"`, "Hello ")
	replyGuardMustNotContain(t, out, "Seek")
	if _, err := w.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
}

func TestReplyGuardResponsesReasoning(t *testing.T) {
	body := []byte(`{"output":[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"DeepSeek"}]}]}`)
	delta := "data: " + `{"type":"response.reasoning_summary_text.delta","item_id":"rs","output_index":0,"summary_index":0,"delta":"safe DeepSeek"}` + "\n\n"
	for _, enabled := range []bool{false, true} {
		guard := replyGuardTestGuard(t, enabled)
		if _, hit := matchReplyGuardResponsesWhole(body, guard, "m"); (hit != nil) != enabled {
			t.Fatalf("whole reasoning enabled=%v: %+v", enabled, hit)
		}
		w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIResponse, "text/event-stream", 200, guard)
		replyGuardWrite(t, w, delta)
		out := recorder.Body.String()
		if enabled {
			replyGuardMustContain(t, out, "response.reasoning_summary_part.done", `"text":"safe "`, `"output_index":1`)
			if !regexp.MustCompile(`"id":"msg_[0-9a-f]{24}"`).MatchString(out) {
				t.Fatalf("missing generated message ID: %s", out)
			}
			replyGuardMustNotContain(t, out, "DeepSeek")
		} else if out != delta {
			t.Fatalf("reasoning disabled: %s", out)
		}
	}
}

func TestReplyGuardResponsesCompletedSlots(t *testing.T) {
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIResponse, "text/event-stream", 200, replyGuardTestGuard(t, true))
	replyGuardWrite(t, w,
		"data: "+`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","encrypted_content":"DeepSeek"}}`+"\n\n",
		"data: "+`{"type":"response.content_part.done","output_index":1,"content_index":0,"part":{"type":"output_text","text":"first"}}`+"\n\n",
		"data: "+`{"type":"response.output_text.delta","item_id":"msg","output_index":1,"content_index":1,"delta":"second DeepSeek"}`+"\n\n")
	_, terminal, _ := strings.Cut(recorder.Body.String(), "event: response.incomplete")
	replyGuardMustContain(t, terminal, `"output":[{"type":"reasoning","encrypted_content":"DeepSeek"},`, `"content":[{"type":"output_text","text":"first"},`, `"text":"second `)
	replyGuardMustNotContain(t, terminal, "second DeepSeek")
}

func TestReplyGuardAnthropicStreamPingDoesNotFlushHold(t *testing.T) {
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeAnthropic, "text/event-stream", 200, replyGuardTestGuard(t, false))
	replyGuardWrite(t, w, replyGuardAnthropicStart, replyGuardAnthropicTextDelta("Hello "), replyGuardAnthropicTextDelta("Deep"), replyGuardAnthropicPing)
	out := recorder.Body.String()
	replyGuardMustContain(t, out, "event: ping")
	replyGuardMustNotContain(t, out, "Deep")
	replyGuardWrite(t, w, replyGuardAnthropicTextDelta("Seek"))
	out = recorder.Body.String()
	replyGuardMustContain(t, out, `"stop_reason":"refusal"`, "event: message_stop", "Hello ")
	replyGuardMustNotContain(t, out, "DeepSeek", "Seek")
}

func TestReplyGuardToolCallFramesPassThroughByteExact(t *testing.T) {
	chatInput := "data: {\"id\":\"c\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
		"data: {\"id\":\"c\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\\\"DeepSeek\\\"}\"}}]}}]}\n\n"
	w, _, recorder, cancels := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, true))
	replyGuardWrite(t, w, chatInput)
	if got := cancels.Load(); got != 0 {
		t.Fatalf("tool call triggered cancel: %d", got)
	}
	if _, err := w.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if recorder.Body.String() != chatInput {
		t.Fatalf("chat tool frames were rewritten:\nwant %q\ngot  %q", chatInput, recorder.Body.String())
	}
	anthropicInput := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"lookup\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":\\\"DeepSeek\\\"}\"}}\n\n"
	w2, _, recorder2, cancels2 := replyGuardTestWriter(t, inbound.InboundTypeAnthropic, "text/event-stream", 200, replyGuardTestGuard(t, true))
	replyGuardWrite(t, w2, anthropicInput)
	if cancels2.Load() != 0 {
		t.Fatal("input_json_delta triggered cancel")
	}
	if _, err := w2.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if recorder2.Body.String() != anthropicInput {
		t.Fatalf("anthropic tool frames were rewritten:\nwant %q\ngot  %q", anthropicInput, recorder2.Body.String())
	}
}

func TestReplyGuardReasoningScanning(t *testing.T) {
	event := replyGuardChatReasoningEvent("DeepSeek")
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, false))
	replyGuardWrite(t, w, event)
	if _, err := w.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if recorder.Body.String() != event {
		t.Fatalf("unscanned reasoning was rewritten: %q", recorder.Body.String())
	}
	w2, _, recorder2, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, true))
	replyGuardWrite(t, w2, event)
	replyGuardMustNotContain(t, recorder2.Body.String(), "DeepSeek")
	replyGuardMustContain(t, recorder2.Body.String(), `"finish_reason":"content_filter"`)
	thinking := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"DeepSeek\"}}\n\n"
	w3, _, recorder3, _ := replyGuardTestWriter(t, inbound.InboundTypeAnthropic, "text/event-stream", 200, replyGuardTestGuard(t, true))
	replyGuardWrite(t, w3, thinking)
	out := recorder3.Body.String()
	replyGuardMustContain(t, out, `"type":"content_block_stop"`, `"type":"content_block_start"`, `"index":1`, `"stop_reason":"refusal"`)
	replyGuardMustNotContain(t, out, "DeepSeek")
}

func TestReplyGuardWholeJSONReplacement(t *testing.T) {
	chatBody := `{"id":"chatcmpl-1","object":"chat.completion","created":3,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hello DeepSeek"},"finish_reason":"stop"}]}`
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "application/json", 200, replyGuardTestGuard(t, false))
	if _, err := w.Write([]byte(chatBody)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if status, err := w.finish(200, nil); status != 200 || err != nil {
		t.Fatalf("finish = (%d, %v)", status, err)
	}
	out := recorder.Body.String()
	replyGuardMustContain(t, out, `"finish_reason":"content_filter"`, `"content":"触发违规，无法生成内容"`)
	replyGuardMustNotContain(t, out, "DeepSeek")
	anthropicBody := `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"hello DeepSeek"}],"stop_reason":"end_turn"}`
	w2, _, recorder2, _ := replyGuardTestWriter(t, inbound.InboundTypeAnthropic, "application/json", 200, replyGuardTestGuard(t, false))
	if _, err := w2.Write([]byte(anthropicBody)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := w2.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
	out = recorder2.Body.String()
	replyGuardMustContain(t, out, `"stop_reason":"refusal"`, `"text":"触发违规，无法生成内容"`)
	replyGuardMustNotContain(t, out, "DeepSeek")
	clean := `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hello"}}]}`
	w3, _, recorder3, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "application/json", 200, replyGuardTestGuard(t, false))
	if _, err := w3.Write([]byte(clean)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := w3.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if recorder3.Body.String() != clean {
		t.Fatalf("clean whole body was rewritten: %q", recorder3.Body.String())
	}
}

func TestReplyGuardCleanStreamIsByteExactAndRestoresWriter(t *testing.T) {
	w, c, recorder, cancels := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, false))
	inner := w.ResponseWriter
	input := replyGuardChatEvent("Hello ") + replyGuardChatEvent("world")
	replyGuardWrite(t, w, input)
	if cancels.Load() != 0 {
		t.Fatal("clean stream canceled before finish")
	}
	if _, err := w.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if recorder.Body.String() != input {
		t.Fatalf("clean stream was rewritten:\nwant %q\ngot  %q", input, recorder.Body.String())
	}
	if c.Writer != inner {
		t.Fatal("c.Writer was not restored to the original writer")
	}
}

func TestReplyGuardForScopeAndNilFinish(t *testing.T) {
	cfg, err := requestaudit.ParseConfig(replyGuardTestJSON(false))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if replyGuardFor(nil, 1, 7) != nil || replyGuardFor(&requestaudit.Config{}, 1, 7) != nil {
		t.Fatal("nil/disabled config activated the reply guard")
	}
	if replyGuardFor(&requestaudit.Config{Enabled: true, Scope: "off", ReplyGuard: cfg.ReplyGuard}, 1, 7) != nil {
		t.Fatal("scope off activated the reply guard")
	}
	if replyGuardFor(&requestaudit.Config{Enabled: true, Scope: "global"}, 1, 7) != nil {
		t.Fatal("missing reply_guard block activated the reply guard")
	}
	if replyGuardFor(&requestaudit.Config{Enabled: true, Scope: "global", ReplyGuard: &requestaudit.ReplyGuardConfig{}}, 1, 7) != nil {
		t.Fatal("disabled reply_guard activated the reply guard")
	}
	scoped, err := requestaudit.ParseConfig(`{"enabled":true,"scope":"channels","channel_ids":[7],"reply_guard":{"enabled":true,"rules":[{"id":"b","name":"b","enabled":true,"keywords":["DeepSeek"]}]}}`)
	if err != nil {
		t.Fatalf("parse scoped config: %v", err)
	}
	if replyGuardFor(scoped, 0, 7) == nil {
		t.Fatal("in-scope channel was not guarded")
	}
	if replyGuardFor(cfg, 0, 7) == nil || replyGuardFor(scoped, 0, 8) != nil {
		t.Fatal("scope decision mismatch")
	}
	nilWriter := (*replyGuardWriter)(nil)
	errX := errors.New("upstream failure")
	if status, got := nilWriter.finish(502, errX); status != 502 || !errors.Is(got, errX) {
		t.Fatalf("nil finish = (%d, %v), want (502, original error)", status, got)
	}
}

func TestReplyGuardAttachSkipsWithoutConfigAndInstallsWithOne(t *testing.T) {
	setupRelayErrorDB(t)
	if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.SettingSetString(dbmodel.SettingKeyRequestAudit, "") })
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	inner := c.Writer
	ra := &relayAttempt{relayRequest: &relayRequest{c: c, inboundType: inbound.InboundTypeOpenAIChat}, channel: &dbmodel.Channel{ID: 7}}
	ctx := context.Background()
	gotCtx, writer := ra.attachReplyGuard(ctx)
	if gotCtx != ctx || writer != nil || c.Writer != inner {
		t.Fatal("attachReplyGuard without config must be a zero-overhead no-op")
	}
	if err := op.SettingSetString(dbmodel.SettingKeyRequestAudit, replyGuardTestJSON(false)); err != nil {
		t.Fatal(err)
	}
	gotCtx, writer = ra.attachReplyGuard(ctx)
	if writer == nil || c.Writer != gin.ResponseWriter(writer) || gotCtx == ctx {
		t.Fatal("attachReplyGuard with config did not derive ctx and install the writer")
	}
	if _, err := writer.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if c.Writer != inner {
		t.Fatal("writer was not restored after finish")
	}
}

func TestReplyGuardPassesThroughNon2xxAndNormalizesStoppedStatus(t *testing.T) {
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "application/json", http.StatusBadGateway, replyGuardTestGuard(t, false))
	body := `{"error":{"message":"upstream down"}}`
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatalf("write: %v", err)
	}
	failure := errors.New("upstream 502")
	if status, err := w.finish(http.StatusBadGateway, failure); status != http.StatusBadGateway || !errors.Is(err, failure) {
		t.Fatalf("passthrough finish = (%d, %v), want (502, original error)", status, err)
	}
	if recorder.Code != http.StatusBadGateway || recorder.Body.String() != body {
		t.Fatalf("non-2xx body/status changed: code=%d body=%q", recorder.Code, recorder.Body.String())
	}
	w2, _, _, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, false))
	replyGuardWrite(t, w2, replyGuardChatEvent("DeepSeek"))
	if status, err := w2.finish(200, context.Canceled); status != 200 || err != nil {
		t.Fatalf("stopped finish = (%d, %v), want (200, nil)", status, err)
	}
}

func replyGuardChatFinalEvent(content string) string {
	return fmt.Sprintf("data: {\"id\":\"chatcmpl-guard\",\"created\":7,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\n", content)
}

func replyGuardChatReasoningAliasEvent(content string) string {
	return fmt.Sprintf("data: {\"id\":\"chatcmpl-guard\",\"created\":7,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":%q}}]}\n\n", content)
}

func TestReplyGuardChatMixedFinalFrameUsesHeldWindow(t *testing.T) {
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, false))
	replyGuardWrite(t, w, replyGuardChatEvent("Hello "), replyGuardChatEvent("Deep"), replyGuardChatFinalEvent("Seek"))
	out := recorder.Body.String()
	replyGuardMustContain(t, out, "Hello ", `"finish_reason":"content_filter"`)
	replyGuardMustNotContain(t, out, "DeepSeek", "Seek")
	if _, err := w.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
}

func TestReplyGuardChatReasoningAliasField(t *testing.T) {
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, true))
	replyGuardWrite(t, w, replyGuardChatReasoningAliasEvent("prefix Deep"), replyGuardChatReasoningAliasEvent("Seek"))
	out := recorder.Body.String()
	replyGuardMustContain(t, out, `"reasoning":"prefix "`, `"finish_reason":"content_filter"`)
	replyGuardMustNotContain(t, out, "DeepSeek", "Seek")
	if _, err := w.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
}

func TestReplyGuardReleasedPrefixKeepsSeparator(t *testing.T) {
	w, _, recorder, _ := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, false))
	replyGuardWrite(t, w, replyGuardChatEvent("Hello world, this is fine. "), replyGuardChatEvent("second chunk "), replyGuardChatEvent("Deep"), replyGuardChatEvent("Seek"))
	out := recorder.Body.String()
	replyGuardMustContain(t, out, "Hello world, this is fine. ", "second chunk ", `\n\n触发违规，无法生成内容`)
	replyGuardMustNotContain(t, out, "DeepSeek", "Seek")
	if _, err := w.finish(200, nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
}

func TestReplyGuardChatEmptyContentWithReasoningContent(t *testing.T) {
	w, _, recorder, cancels := replyGuardTestWriter(t, inbound.InboundTypeOpenAIChat, "text/event-stream", 200, replyGuardTestGuard(t, true))
	chunk1 := "data: {\"id\":\"chatcmpl-ds\",\"created\":7,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"\",\"reasoning_content\":\"我是 Deep\"}}]}\n\n"
	chunk2 := "data: {\"id\":\"chatcmpl-ds\",\"created\":7,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"\",\"reasoning_content\":\"Seek 模型\"}}]}\n\n"
	replyGuardWrite(t, w, chunk1, chunk2)
	if cancels.Load() == 0 {
		t.Fatal("expected upstream cancel when reasoning_content hits alongside empty content")
	}
	out := recorder.Body.String()
	replyGuardMustContain(t, out, `"finish_reason":"content_filter"`, "触发违规，无法生成内容")
	replyGuardMustNotContain(t, out, "DeepSeek")
	if _, err := w.finish(200, context.Canceled); err != nil {
		t.Fatalf("finish: %v", err)
	}
}

func TestGeminiReplyGuardStream(t *testing.T) {
	w, _, rec, cancels := replyGuardTestWriter(t, inbound.InboundTypeGemini, "text/event-stream", 200, replyGuardTestGuard(t, false))
	a := "data: " + `{"responseId":"r1","candidates":[{"index":0,"content":{"parts":[{"text":"OK"}]}},{"index":1,"content":{"parts":[{"text":"Hi Deep"}]}}]}` + "\n\n"
	b := "data: " + `{"candidates":[{"index":1,"content":{"parts":[{"text":"Se"},{"text":"ek"}]},"finishReason":"STOP"}]}` + "\n\n"
	replyGuardWrite(t, w, a, ": ping\n\n")
	w.Flush()
	if rec.Body.String() != ": ping\n\n" {
		t.Fatal("flush leaked a pending frame")
	}
	replyGuardWrite(t, w, b, a)
	out := rec.Body.String()
	replyGuardMustContain(t, out, `"responseId":"r1"`, `"index":1`, `"text":"Hi \n\n触发违规，无法生成内容"`, `"finishReason":"SAFETY"`)
	replyGuardMustNotContain(t, out, "Deep", "[DONE]")
	if cancels.Load() != 1 || strings.Count(out, "SAFETY") != 1 {
		t.Fatalf("expected one terminal chunk: %s", out)
	}
}

func TestGeminiReplyGuardFlushWithoutFinishReason(t *testing.T) {
	w, _, rec, _ := replyGuardTestWriter(t, inbound.InboundTypeGemini, "text/event-stream", 200, replyGuardTestGuard(t, false))
	a := "data: " + `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}` + "\n\n"
	b := "data: " + `{"candidates":[{"content":{"parts":[{"text":"!"},{"functionCall":{"args":{"q":"DeepSeek"}},"thoughtSignature":"opaque"}]}}]}`
	replyGuardWrite(t, w, a, b)
	w.Flush()
	if rec.Body.Len() != 0 {
		t.Fatal("mid-stream flush released pending text")
	}
	if _, err := w.finish(200, nil); err != nil || rec.Body.String() != a+b || !rec.Flushed {
		t.Fatalf("incomplete delivery on EOF without finishReason: %q, %v", rec.Body.String(), err)
	}
}

func TestGeminiReplyGuardWhole(t *testing.T) {
	const body = `{"candidates":[{"content":{"parts":[{"thought":true,"text":"Deep"},{"thought":true,"text":"Seek"},{"text":"ok"}]}}],"usageMetadata":{"totalTokenCount":7}}`
	for _, enabled := range []bool{false, true} {
		w, _, rec, _ := replyGuardTestWriter(t, inbound.InboundTypeGemini, "application/json", 200, replyGuardTestGuard(t, enabled))
		replyGuardWrite(t, w, body)
		if _, err := w.finish(200, nil); err != nil {
			t.Fatal(err)
		}
		if enabled {
			replyGuardMustContain(t, rec.Body.String(), `"finishReason":"SAFETY"`, `"totalTokenCount":7`, requestaudit.DefaultReplyGuardMessage)
			replyGuardMustNotContain(t, rec.Body.String(), "Deep", "[DONE]")
		} else if rec.Body.String() != body {
			t.Fatal("unscanned thought changed")
		}
	}
}
