package modeltest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
)

// 腾讯 relay_audit.py 口径的降级：探针为了把默认开思考的上游压回正文，会显式注入
// reasoning_effort="none" / reasoning.effort="none" / thinking.type="disabled"；
// 个别中转不认这些参数并直接 400。规则是「带关推理参数，遇 400 去掉重试一次」：
//   - 只有真的注入过、状态恰为 400、且文案在说这几个参数不认识时才重试；
//   - 只重试一次，第二次以它自己的结果为准；
//   - 重试过就在 sender 上留痕（LastThinkingOffRejected），供检测报告说明降级；
//   - 无关 400、非 400（422/429/5xx）、本来没注入（Claude 型号）、200 都不重试。
// 假处理器只替换「最后一跳怎么送进 relay 链路」（sendWithRelayHandler 的 handle），
// 请求体构造、重试判定、标志记账仍是生产代码。
// 本文件静态编写，未在本机运行（环境约束禁止 go test）。

// relayThinkingRetryReply 是假 relay 处理器对一次请求的答复脚本。
type relayThinkingRetryReply struct {
	status  int
	message string                                // status>=400 时写进 {"error":{"message":…}}
	parsed  *transformermodel.InternalLLMResponse // status<400 时作为最终内部响应返回
}

// relayThinkingRetryFixture 记录假处理器每次收到的入站请求体，并按脚本逐条作答；
// 请求次数超出脚本就直接失败（把「只重试一次」钉死）。
type relayThinkingRetryFixture struct {
	t       *testing.T
	replies []relayThinkingRetryReply
	bodies  []map[string]json.RawMessage
}

func newRelayThinkingRetryFixture(t *testing.T, replies ...relayThinkingRetryReply) *relayThinkingRetryFixture {
	t.Helper()
	return &relayThinkingRetryFixture{t: t, replies: replies}
}

// reset 让同一个 sender 的下一轮 Send 从头消费新脚本（夹具自身复用）。
func (f *relayThinkingRetryFixture) reset(replies ...relayThinkingRetryReply) {
	f.replies = replies
	f.bodies = nil
}

func (f *relayThinkingRetryFixture) handle(c *gin.Context) *transformermodel.InternalLLMResponse {
	f.t.Helper()
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		f.t.Fatalf("读取入站请求体失败: %v", err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		f.t.Fatalf("入站请求体不是 JSON 对象: %v（body=%s）", err, raw)
	}
	f.bodies = append(f.bodies, body)
	index := len(f.bodies) - 1
	if index >= len(f.replies) {
		f.t.Fatalf("第 %d 次请求没有脚本回应（关思考拒收只许重发一次）", index+1)
	}
	reply := f.replies[index]
	if reply.status >= 400 {
		c.JSON(reply.status, gin.H{"error": gin.H{"message": reply.message}})
		return nil
	}
	c.Status(reply.status)
	return reply.parsed
}

func (f *relayThinkingRetryFixture) send(s *RelaySender) (int, *transformermodel.InternalLLMResponse, error) {
	f.t.Helper()
	return s.sendWithRelayHandler(context.Background(), modelverify.Ask{Prompt: "回复 OK"}, f.handle)
}

func (f *relayThinkingRetryFixture) bodyAt(index int) map[string]json.RawMessage {
	f.t.Helper()
	if index >= len(f.bodies) {
		f.t.Fatalf("只收到 %d 次请求，取不到第 %d 次", len(f.bodies), index+1)
	}
	return f.bodies[index]
}

func (f *relayThinkingRetryFixture) wantRequests(want int, why string) {
	f.t.Helper()
	if len(f.bodies) != want {
		f.t.Fatalf("共发出 %d 次请求，want %d（%s）", len(f.bodies), want, why)
	}
}

// TestRelaySenderThinkingOffRetryRelated400 三个入站分支各自命中关键词时：
// 首包带注入 → 400 → 去掉注入重发一次 → 以第二次的 200 为准，并留下降级标记。
func TestRelaySenderThinkingOffRetryRelated400(t *testing.T) {
	naive := &transformermodel.InternalLLMResponse{ID: "retry-second-attempt"}
	cases := []struct {
		name        string
		inboundType inbound.InboundType
		model       string
		key         string
		injected    string
		message     string
	}{
		{
			name:        "chat",
			inboundType: inbound.InboundTypeOpenAIChat,
			model:       "deepseek-v4-pro",
			key:         "reasoning_effort",
			injected:    `"none"`,
			message:     "Unsupported parameter: 'Reasoning_Effort' is not supported with this model.",
		},
		{
			name:        "responses",
			inboundType: inbound.InboundTypeOpenAIResponse,
			model:       "glm-4.6",
			key:         "reasoning",
			injected:    `{"effort":"none"}`,
			message:     "Unknown Parameter: 'reasoning'.",
		},
		{
			name:        "anthropic",
			inboundType: inbound.InboundTypeAnthropic,
			model:       "deepseek-v4-pro",
			key:         "thinking",
			injected:    `{"type":"disabled"}`,
			message:     "thinking is UNRECOGNIZED for this model.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := relayShapeSender(tc.inboundType)
			s.requestModel = tc.model
			if s.LastThinkingOffRejected() {
				t.Fatal("初始状态不该带降级标记")
			}
			f := newRelayThinkingRetryFixture(t,
				relayThinkingRetryReply{status: http.StatusBadRequest, message: tc.message},
				relayThinkingRetryReply{status: http.StatusOK, parsed: naive},
			)
			status, parsed, err := f.send(s)
			if err != nil {
				t.Fatalf("重发成功时不该报错: %v", err)
			}
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200（以第二次结果为准）", status)
			}
			if parsed != naive {
				t.Fatalf("最终内部响应 = %p, want %p", parsed, naive)
			}
			f.wantRequests(2, "关思考 400 只许重发一次")
			if got := string(f.bodyAt(0)[tc.key]); got != tc.injected {
				t.Fatalf("首包 %s = %s, want %s", tc.key, got, tc.injected)
			}
			second := f.bodyAt(1)
			assertNoThinkingFields(t, "去掉注入后的重发包", second)
			if got := readJSONString(t, second["model"]); got != tc.model {
				t.Fatalf("重发包 model = %q, want %q（只许去掉关思考字段）", got, tc.model)
			}
			if !s.LastThinkingOffRejected() {
				t.Fatal("发生过降级重发，LastThinkingOffRejected 必须为 true")
			}
		})
	}
}

// TestThinkingOffRejected 钉死关键词判据：「泛化拒参措辞」单独出现不算上游在拒绝
// 关思考参数（否则 unsupported model / unknown parameter: foo 这种真实失败会被
// 白重发一次，把一次失败写成两次请求）；只有 reasoning / thinking / effort 命中才重试。
func TestThinkingOffRejected(t *testing.T) {
	cases := []struct {
		name, message string
		want          bool
	}{
		{"unsupported_reasoning_effort", "Unsupported parameter: reasoning_effort", true},
		{"unknown_thinking", "unknown parameter: thinking", true},
		{"unsupported_model", "unsupported model", false},
		{"unknown_foo", "unknown parameter: foo", false},
		{"unrecognized_reasoning", "Unrecognized request argument supplied: reasoning", true},
		{"unrecognized_input", "unrecognized request argument: input", false},
		{"reasoning_only", "reasoning", true},
		{"thinking_only", "thinking", true},
		{"effort_only", "effort", true},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := thinkingOffRejected(tc.message); got != tc.want {
				t.Fatalf("thinkingOffRejected(%q) = %t, want %t", tc.message, got, tc.want)
			}
		})
	}
}

// TestRelaySenderThinkingOffRetryUnrelated400 文案与关思考无关时不许重发：
// 注入了也一样，一次就结束（重发只会把真实失败写成两次请求）。
func TestRelaySenderThinkingOffRetryUnrelated400(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeOpenAIChat)
	s.requestModel = "deepseek-v4-pro"
	f := newRelayThinkingRetryFixture(t,
		relayThinkingRetryReply{status: http.StatusBadRequest, message: "invalid model: demo-vibe-pro"},
	)
	status, parsed, err := f.send(s)
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", status)
	}
	if parsed != nil {
		t.Fatalf("失败时不该有内部响应: %+v", parsed)
	}
	var statusErr *modelverify.UpstreamStatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want UpstreamStatusError(400)", err)
	}
	if !strings.Contains(err.Error(), "invalid model") {
		t.Fatalf("错误文案丢了上游原文: %v", err)
	}
	f.wantRequests(1, "无关 400 不重发")
	if got := string(f.bodyAt(0)["reasoning_effort"]); got != `"none"` {
		t.Fatalf("首包 reasoning_effort = %s, want none", got)
	}
	if s.LastThinkingOffRejected() {
		t.Fatal("没重发过，降级标记必须为 false")
	}
}

// TestRelaySenderThinkingOffRetrySkippedWithoutInjection 本来就没注入（Claude 型号）
// 时，哪怕 400 文案在说 thinking 不认识，也不许重发——没有可去掉的字段。
func TestRelaySenderThinkingOffRetrySkippedWithoutInjection(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeOpenAIChat)
	s.requestModel = "claude-sonnet-4"
	f := newRelayThinkingRetryFixture(t,
		relayThinkingRetryReply{status: http.StatusBadRequest, message: "unsupported thinking"},
	)
	status, _, err := f.send(s)
	if status != http.StatusBadRequest || err == nil {
		t.Fatalf("status = %d err = %v, want 400 且带错误", status, err)
	}
	f.wantRequests(1, "未注入关思考时没有可去掉的字段，不重发")
	assertNoThinkingFields(t, "claude 首包", f.bodyAt(0))
	if s.LastThinkingOffRejected() {
		t.Fatal("未注入就没降级，标记必须为 false")
	}
}

// TestRelaySenderThinkingOffRetryInjected200 首包就 200 时只发一次、注入原样保留，
// 且下一轮 Send 会把上一次的降级标记复位（标记描述的是「上一次发送」）。
func TestRelaySenderThinkingOffRetryInjected200(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeOpenAIChat)
	s.requestModel = "deepseek-v4-pro"

	// 第一轮：注入 → 400 命中关键词 → 去掉重发 → 200（标记置真）。
	degraded := &transformermodel.InternalLLMResponse{ID: "first-degraded"}
	f := newRelayThinkingRetryFixture(t,
		relayThinkingRetryReply{status: http.StatusBadRequest, message: "unknown parameter: reasoning_effort"},
		relayThinkingRetryReply{status: http.StatusOK, parsed: degraded},
	)
	if _, _, err := f.send(s); err != nil {
		t.Fatalf("第一轮应当成功: %v", err)
	}
	if !s.LastThinkingOffRejected() {
		t.Fatal("第一轮发生过降级，标记必须为 true")
	}

	// 第二轮：首包即 200，注入仍在；本轮只发一次、标记复位。
	clean := &transformermodel.InternalLLMResponse{ID: "second-clean"}
	f.reset(relayThinkingRetryReply{status: http.StatusOK, parsed: clean})
	status, parsed, err := f.send(s)
	if err != nil || status != http.StatusOK {
		t.Fatalf("第二轮 status = %d err = %v, want 200", status, err)
	}
	if parsed != clean {
		t.Fatalf("第二轮内部响应 = %p, want %p", parsed, clean)
	}
	f.wantRequests(1, "200 不重发")
	if got := string(f.bodyAt(0)["reasoning_effort"]); got != `"none"` {
		t.Fatalf("200 的首包 reasoning_effort = %s, want none（不该平白去掉注入）", got)
	}
	if s.LastThinkingOffRejected() {
		t.Fatal("第二轮没降级，标记必须复位为 false")
	}
}

// TestRelaySenderThinkingOffRetryStopsAfterOneRetry 第二次仍被同类 400 拒收时不再重发：
// 以第二条错误为准，降级标记仍为 true。
func TestRelaySenderThinkingOffRetryStopsAfterOneRetry(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeOpenAIResponse)
	s.requestModel = "deepseek-v4-pro"
	f := newRelayThinkingRetryFixture(t,
		relayThinkingRetryReply{status: http.StatusBadRequest, message: "unsupported parameter reasoning"},
		relayThinkingRetryReply{status: http.StatusBadRequest, message: "unrecognized request argument: input"},
	)
	status, parsed, err := f.send(s)
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", status)
	}
	if parsed != nil {
		t.Fatalf("失败时不该有内部响应: %+v", parsed)
	}
	if err == nil || !strings.Contains(err.Error(), "unrecognized request argument: input") {
		t.Fatalf("必须以第二次的错误为准，got err = %v", err)
	}
	f.wantRequests(2, "只许重发一次")
	assertNoThinkingFields(t, "去掉注入后的重发包", f.bodyAt(1))
	if !s.LastThinkingOffRejected() {
		t.Fatal("发生过降级重发，标记必须为 true")
	}
}

// TestRelaySenderThinkingOffRetryIgnoresNon400 只有 400 才当「参数不认识」：422 即便
// 文案命中关键词也不重发（422 多半是真的语义/内容问题，去掉字段也没用）。
func TestRelaySenderThinkingOffRetryIgnoresNon400(t *testing.T) {
	s := relayShapeSender(inbound.InboundTypeAnthropic)
	s.requestModel = "deepseek-v4-pro"
	f := newRelayThinkingRetryFixture(t,
		relayThinkingRetryReply{status: http.StatusUnprocessableEntity, message: "unsupported thinking configuration"},
	)
	status, _, err := f.send(s)
	if status != http.StatusUnprocessableEntity || err == nil {
		t.Fatalf("status = %d err = %v, want 422 且带错误", status, err)
	}
	f.wantRequests(1, "非 400 不重发")
	if got := string(f.bodyAt(0)["thinking"]); got != `{"type":"disabled"}` {
		t.Fatalf("首包 thinking = %s, want disabled", got)
	}
	if s.LastThinkingOffRejected() {
		t.Fatal("没重发过，降级标记必须为 false")
	}
}
