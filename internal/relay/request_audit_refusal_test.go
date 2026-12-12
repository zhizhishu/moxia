package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/zhizhishu/moxia/internal/relay/requestaudit"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
)

// request_audit_refusal_test.go — 拦截响应口径（方案 A）的帧形状回归：
// 三种聊天协议 × {非流式, 流式} 的友好拒答、http_400 旧口径、已提交心跳后的补写、
// 媒体入口的 plain 错误口径，以及 nil plan / 空文案的默认值。
// 这些测试只碰 gin 的测试上下文，不发任何请求。

const (
	refusalMessage = "测试拦截文案"
	refusalModel   = "client-visible-model"
)

// refusalNewContext 造一对测试上下文（gin 测试模式 + httptest recorder）。
func refusalNewContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	return c, rec
}

// refusalJSON 解一份 JSON 对象（非流式响应体）。
func refusalJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("body is not a JSON object: %v (%s)", err, raw)
	}
	return body
}

// refusalObject / refusalList / refusalString 读嵌套字段，形状不对就当场 Fatal（不 panic）。
func refusalObject(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s is not an object: %v", what, value)
	}
	return object
}

func refusalList(t *testing.T, value any, what string) []any {
	t.Helper()
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("%s is not an array: %v", what, value)
	}
	return list
}

func refusalString(t *testing.T, value any, what string) string {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		t.Fatalf("%s is not a string: %v", what, value)
	}
	return text
}

type refusalEvent struct {
	event string
	data  string
}

// refusalSSE 把 SSE 正文拆成 (event, data) 序列；只有 data 的帧（chat）event 为空。
func refusalSSE(t *testing.T, body string) []refusalEvent {
	t.Helper()
	var events []refusalEvent
	for _, block := range strings.Split(body, "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		var event refusalEvent
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				event.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				event.data = strings.TrimPrefix(line, "data: ")
			default:
				t.Fatalf("unexpected SSE line %q in frame %q", line, block)
			}
		}
		events = append(events, event)
	}
	return events
}

// TestRefusalFriendlyNonStream 钉三种协议的非流式友好拒答：HTTP 200、本协议的完整
// 消息体、finish/stop 原因是内容过滤、usage 全零、文案来自设置。
func TestRefusalFriendlyNonStream(t *testing.T) {
	for _, tc := range []struct {
		name        string
		inboundType inbound.InboundType
		check       func(t *testing.T, body map[string]any)
	}{
		{"chat", inbound.InboundTypeOpenAIChat, func(t *testing.T, body map[string]any) {
			if got := refusalString(t, body["object"], "object"); got != "chat.completion" {
				t.Errorf("object = %q, want chat.completion", got)
			}
			choice := refusalObject(t, refusalList(t, body["choices"], "choices")[0], "choices[0]")
			message := refusalObject(t, choice["message"], "choices[0].message")
			if message["role"] != "assistant" || message["content"] != refusalMessage {
				t.Errorf("message = %v, want the assistant refusal text", message)
			}
			if choice["finish_reason"] != "content_filter" {
				t.Errorf("finish_reason = %v, want content_filter", choice["finish_reason"])
			}
			usage := refusalObject(t, body["usage"], "usage")
			if usage["prompt_tokens"] != float64(0) || usage["completion_tokens"] != float64(0) || usage["total_tokens"] != float64(0) {
				t.Errorf("usage = %v, want zero usage", usage)
			}
		}},
		{"responses", inbound.InboundTypeOpenAIResponse, func(t *testing.T, body map[string]any) {
			if body["object"] != "response" || body["status"] != "incomplete" {
				t.Errorf("object/status = %v/%v, want response/incomplete", body["object"], body["status"])
			}
			details := refusalObject(t, body["incomplete_details"], "incomplete_details")
			if details["reason"] != "content_filter" {
				t.Errorf("incomplete reason = %v, want content_filter", details["reason"])
			}
			if body["output_text"] != refusalMessage {
				t.Errorf("output_text = %v, want the refusal text", body["output_text"])
			}
			item := refusalObject(t, refusalList(t, body["output"], "output")[0], "output[0]")
			part := refusalObject(t, refusalList(t, item["content"], "output[0].content")[0], "output[0].content[0]")
			if item["type"] != "message" || item["role"] != "assistant" || part["type"] != "output_text" || part["text"] != refusalMessage {
				t.Errorf("output item = %v, want one assistant output_text carrying the refusal", item)
			}
			if _, ok := part["annotations"].([]any); !ok {
				t.Errorf("annotations = %v, want an explicit empty array", part["annotations"])
			}
		}},
		{"anthropic", inbound.InboundTypeAnthropic, func(t *testing.T, body map[string]any) {
			if body["type"] != "message" || body["role"] != "assistant" || body["stop_reason"] != "refusal" {
				t.Errorf("type/role/stop_reason = %v/%v/%v, want message/assistant/refusal", body["type"], body["role"], body["stop_reason"])
			}
			block := refusalObject(t, refusalList(t, body["content"], "content")[0], "content[0]")
			if block["type"] != "text" || block["text"] != refusalMessage {
				t.Errorf("content[0] = %v, want one text block carrying the refusal", block)
			}
			usage := refusalObject(t, body["usage"], "usage")
			if usage["input_tokens"] != float64(0) || usage["output_tokens"] != float64(0) {
				t.Errorf("usage = %v, want zero usage", usage)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := refusalNewContext(t)
			writeRequestAuditBlockedWithOptions(c, tc.inboundType, refusalModel, false,
				requestAuditBlockOptions{message: refusalMessage})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (friendly refusal)", rec.Code)
			}
			if contentType := rec.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
				t.Errorf("Content-Type = %q, want JSON", contentType)
			}
			body := refusalJSON(t, rec.Body.String())
			if body["model"] != refusalModel {
				t.Errorf("model = %v, want the client-facing request model", body["model"])
			}
			tc.check(t, body)
		})
	}
}

// TestRefusalFriendlyStream 钉三种协议的流式友好拒答：事件顺序、终态原因、零 usage、
// 协议各自的收尾（chat/responses 的 [DONE]，Anthropic 的 message_stop）。
func TestRefusalFriendlyStream(t *testing.T) {
	for _, tc := range []struct {
		name        string
		inboundType inbound.InboundType
		check       func(t *testing.T, raw string)
	}{
		{"chat", inbound.InboundTypeOpenAIChat, func(t *testing.T, raw string) {
			events := refusalSSE(t, raw)
			if len(events) != 3 || events[2].data != "[DONE]" {
				t.Fatalf("frames = %+v, want two deltas then [DONE]", events)
			}
			if events[0].event != "" || events[1].event != "" {
				t.Errorf("chat frames must not carry event: lines, got %+v", events)
			}
			// finish_reason 是第一片的显式 null、第二片的 content_filter；delta 是 {}。
			if !strings.Contains(events[0].data, `"finish_reason":null`) {
				t.Errorf("first chunk must carry an explicit null finish_reason: %s", events[0].data)
			}
			if !strings.Contains(events[1].data, `"delta":{}`) || !strings.Contains(events[1].data, `"finish_reason":"content_filter"`) {
				t.Errorf("last chunk must carry an empty delta and content_filter: %s", events[1].data)
			}
			first := refusalJSON(t, events[0].data)
			choice := refusalObject(t, refusalList(t, first["choices"], "choices")[0], "choices[0]")
			delta := refusalObject(t, choice["delta"], "choices[0].delta")
			if first["object"] != "chat.completion.chunk" || delta["role"] != "assistant" || delta["content"] != refusalMessage {
				t.Errorf("first chunk = %v, want a chat.completion.chunk assistant delta", first)
			}
		}},
		{"responses", inbound.InboundTypeOpenAIResponse, func(t *testing.T, raw string) {
			wantOrder := []string{
				"response.created", "response.output_item.added", "response.content_part.added",
				"response.output_text.delta", "response.output_text.done", "response.content_part.done",
				"response.output_item.done", "response.incomplete",
			}
			events := refusalSSE(t, raw)
			if len(events) != len(wantOrder)+1 || events[len(events)-1].data != "[DONE]" {
				t.Fatalf("frames = %+v, want %d events then [DONE]", events, len(wantOrder))
			}
			var final map[string]any
			for index, want := range wantOrder {
				if events[index].event != want {
					t.Fatalf("event %d = %q, want %q", index, events[index].event, want)
				}
				payload := refusalJSON(t, events[index].data)
				if payload["type"] != want || payload["sequence_number"] != float64(index) {
					t.Errorf("event %d = type %v / sequence %v, want %q / %d", index, payload["type"], payload["sequence_number"], want, index)
				}
				if index == len(wantOrder)-1 {
					final = payload
				}
			}
			response := refusalObject(t, final["response"], "response.incomplete.response")
			if response["status"] != "incomplete" || response["output_text"] != refusalMessage {
				t.Errorf("incomplete response = %v, want status incomplete with the refusal text", response)
			}
		}},
		{"anthropic", inbound.InboundTypeAnthropic, func(t *testing.T, raw string) {
			wantOrder := []string{
				"message_start", "content_block_start", "content_block_delta",
				"content_block_stop", "message_delta", "message_stop",
			}
			events := refusalSSE(t, raw)
			if len(events) != len(wantOrder) {
				t.Fatalf("frames = %+v, want %d events and no [DONE]", events, len(wantOrder))
			}
			for index, want := range wantOrder {
				if events[index].event != want {
					t.Fatalf("event %d = %q, want %q", index, events[index].event, want)
				}
				if payload := refusalJSON(t, events[index].data); payload["type"] != want {
					t.Errorf("event %d type = %v, want %q", index, payload["type"], want)
				}
			}
			start := refusalJSON(t, events[0].data)
			message := refusalObject(t, start["message"], "message_start.message")
			if len(refusalList(t, message["content"], "message.content")) != 0 || message["stop_reason"] != nil {
				t.Errorf("message_start message = %v, want empty content and a null stop_reason", message)
			}
			delta := refusalObject(t, refusalJSON(t, events[4].data)["delta"], "message_delta.delta")
			if delta["stop_reason"] != "refusal" {
				t.Errorf("message_delta stop_reason = %v, want refusal", delta["stop_reason"])
			}
			if strings.Contains(raw, "[DONE]") {
				t.Error("Anthropic streams must not carry the OpenAI [DONE] sentinel")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := refusalNewContext(t)
			writeRequestAuditBlockedWithOptions(c, tc.inboundType, refusalModel, true,
				requestAuditBlockOptions{message: refusalMessage})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (friendly refusal)", rec.Code)
			}
			if contentType := rec.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
				t.Errorf("Content-Type = %q, want text/event-stream", contentType)
			}
			tc.check(t, rec.Body.String())
		})
	}
}

// TestRefusalHTTP400PerProtocol 钉显式 http_400 的旧口径：三个协议都是 400 +
// request_audit_blocked + 配置文案（没有帧、没有 200）。
func TestRefusalHTTP400PerProtocol(t *testing.T) {
	for _, inboundType := range []inbound.InboundType{
		inbound.InboundTypeOpenAIChat, inbound.InboundTypeOpenAIResponse, inbound.InboundTypeAnthropic,
	} {
		c, rec := refusalNewContext(t)
		writeRequestAuditBlockedWithOptions(c, inboundType, refusalModel, true,
			requestAuditBlockOptions{mode: requestaudit.BlockResponseModeHTTP400, message: refusalMessage})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("inbound %d: status = %d, want 400", inboundType, rec.Code)
		}
		body := refusalObject(t, refusalJSON(t, rec.Body.String())["error"], "error")
		if body["type"] != "invalid_request_error" || body["code"] != requestAuditBlockedCode || body["message"] != refusalMessage {
			t.Errorf("inbound %d: error = %v, want invalid_request_error/request_audit_blocked with the configured text", inboundType, body)
		}
	}
}

// TestRefusalCommittedStreamAppendsFrames：头已经被心跳提交时，友好档只补帧、不重写
// 状态行，也不吃掉已写的字节。
func TestRefusalCommittedStreamAppendsFrames(t *testing.T) {
	c, rec := refusalNewContext(t)
	setDownstreamSSEHeadersCtx(c)
	c.Writer.WriteHeader(http.StatusOK)
	_, _ = c.Writer.WriteString(": ping\n\n")
	c.Writer.Flush()
	writeRequestAuditBlockedWithOptions(c, inbound.InboundTypeOpenAIChat, refusalModel, true,
		requestAuditBlockOptions{message: refusalMessage})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the already-committed 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, ": ping\n\n") {
		t.Fatalf("body must keep the pre-committed heartbeat first: %q", body)
	}
	events := refusalSSE(t, strings.TrimPrefix(body, ": ping\n\n"))
	if len(events) != 3 || events[2].data != "[DONE]" {
		t.Fatalf("frames after the heartbeat = %+v, want two deltas then [DONE]", events)
	}
	if !strings.Contains(events[0].data, refusalMessage) {
		t.Errorf("first delta = %s, want the refusal text", events[0].data)
	}
}

// TestRefusalCommittedStreamInfersStreamForm：客户端没要流、但响应已经是 SSE（前几轮
// 注入过心跳）时按流式补帧——responses 走完整事件序列而不是一段裸 JSON。
func TestRefusalCommittedStreamInfersStreamForm(t *testing.T) {
	c, rec := refusalNewContext(t)
	setDownstreamSSEHeadersCtx(c)
	c.Writer.WriteHeader(http.StatusOK)
	c.Writer.Flush()
	writeRequestAuditBlockedWithOptions(c, inbound.InboundTypeOpenAIResponse, refusalModel, false,
		requestAuditBlockOptions{message: refusalMessage})
	events := refusalSSE(t, rec.Body.String())
	if len(events) != 9 || events[0].event != "response.created" || events[8].data != "[DONE]" {
		t.Fatalf("frames = %+v, want the 8 responses events then [DONE]", events)
	}
}

// TestRefusalCommittedHTTP400UsesInBandError：http_400 档在已提交的流里只能写 in-band
// 错误帧——状态行改不了，也绝不把 JSON 拼进流里。
func TestRefusalCommittedHTTP400UsesInBandError(t *testing.T) {
	c, rec := refusalNewContext(t)
	setDownstreamSSEHeadersCtx(c)
	c.Writer.WriteHeader(http.StatusOK)
	_, _ = c.Writer.WriteString(": ping\n\n")
	c.Writer.Flush()
	writeRequestAuditBlockedWithOptions(c, inbound.InboundTypeOpenAIChat, refusalModel, true,
		requestAuditBlockOptions{mode: requestaudit.BlockResponseModeHTTP400, message: refusalMessage})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the already-committed 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"code":"`+requestAuditBlockedCode+`"`) || !strings.Contains(body, refusalMessage) {
		t.Errorf("in-band error frame missing the audit code/message: %q", body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Errorf("in-band error frame must close the stream: %q", body)
	}
}

// TestRefusalDefaultMessageWhenEmpty：文案留空 = DefaultBlockMessage，方式留空 = 友好档。
func TestRefusalDefaultMessageWhenEmpty(t *testing.T) {
	c, rec := refusalNewContext(t)
	writeRequestAuditBlockedWithOptions(c, inbound.InboundTypeAnthropic, refusalModel, false, requestAuditBlockOptions{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the friendly 200", rec.Code)
	}
	body := refusalJSON(t, rec.Body.String())
	block := refusalObject(t, refusalList(t, body["content"], "content")[0], "content[0]")
	if block["text"] != requestaudit.DefaultBlockMessage {
		t.Errorf("text = %v, want the default block message", block["text"])
	}
}

// TestRefusalPlanOptionsFromConfig：设置 → plan → 响应体的整条链路（归一化后的方式 +
// 自定义文案真的写进了 400 响应）。
func TestRefusalPlanOptionsFromConfig(t *testing.T) {
	cfg, err := requestaudit.ParseConfig(`{"enabled":true,"scope":"global","block_response_mode":" HTTP_400 ","block_message":"` + refusalMessage + `"}`)
	if err != nil {
		t.Fatal(err)
	}
	opts := newRequestAuditPlan(cfg, 0).blockResponseOptions()
	if opts.mode != requestaudit.BlockResponseModeHTTP400 || opts.message != refusalMessage {
		t.Fatalf("options = %+v, want the parsed http_400 mode and custom text", opts)
	}
	c, rec := refusalNewContext(t)
	writeRequestAuditBlockedWithOptions(c, inbound.InboundTypeOpenAIChat, refusalModel, false, opts)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 from the configured mode", rec.Code)
	}
	body := refusalObject(t, refusalJSON(t, rec.Body.String())["error"], "error")
	if body["message"] != refusalMessage {
		t.Errorf("message = %v, want the configured text", body["message"])
	}
}

// TestRefusalNilPlanOptionsDefault：nil plan / 空 cfg 都按默认口径，调用方不必判空。
func TestRefusalNilPlanOptionsDefault(t *testing.T) {
	var plan *requestAuditPlan
	for name, opts := range map[string]requestAuditBlockOptions{
		"nil plan": plan.blockResponseOptions(),
		"empty cfg": (&requestAuditPlan{cfg: &requestaudit.Config{}}).blockResponseOptions(),
	} {
		if opts.mode != requestaudit.BlockResponseModeFriendly || opts.message != requestaudit.DefaultBlockMessage {
			t.Errorf("%s options = %+v, want friendly + default text", name, opts)
		}
	}
}

// TestRefusalPlainWriterAlways400：媒体入口（图片/视频/MJ/raw/异步）不随设置变 200——
// 永远是 400 + request_audit_blocked，文案用配置值；已提交的 SSE 退化成 in-band 错误帧。
func TestRefusalPlainWriterAlways400(t *testing.T) {
	for _, mode := range []string{"", requestaudit.BlockResponseModeFriendly, requestaudit.BlockResponseModeHTTP400} {
		c, rec := refusalNewContext(t)
		plan := &requestAuditPlan{cfg: &requestaudit.Config{BlockResponseMode: mode, BlockMessage: refusalMessage}}
		writeRequestAuditBlockedPlain(c, plan)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("mode %q: status = %d, want 400 for media endpoints", mode, rec.Code)
		}
		body := refusalObject(t, refusalJSON(t, rec.Body.String())["error"], "error")
		if body["code"] != requestAuditBlockedCode || body["message"] != refusalMessage {
			t.Errorf("mode %q: error = %v, want the audit code and configured text", mode, body)
		}
	}
	c, rec := refusalNewContext(t)
	writeRequestAuditBlockedPlain(c, nil)
	body := refusalObject(t, refusalJSON(t, rec.Body.String())["error"], "error")
	if rec.Code != http.StatusBadRequest || body["message"] != requestaudit.DefaultBlockMessage {
		t.Errorf("nil plan: status = %d message = %v, want 400 with the default text", rec.Code, body["message"])
	}

	c, rec = refusalNewContext(t)
	setDownstreamSSEHeadersCtx(c)
	c.Writer.WriteHeader(http.StatusOK)
	_, _ = c.Writer.WriteString(": ping\n\n")
	c.Writer.Flush()
	writeRequestAuditBlockedPlain(c, nil)
	raw := rec.Body.String()
	if !strings.Contains(raw, `"code":"`+requestAuditBlockedCode+`"`) || !strings.Contains(raw, requestaudit.DefaultBlockMessage) {
		t.Errorf("committed SSE must get the in-band audit error frame: %q", raw)
	}
}
