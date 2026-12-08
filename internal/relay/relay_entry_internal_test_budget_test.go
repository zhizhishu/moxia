package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Creative（鹈鹕）检测的首字超时豁免：标记只放宽「进程内 Creative 渠道测试」这一条路。
//
// 红线：全局 first_token_time_out_default（生产 120s）对普通渠道测试与所有真实用户转发
// 必须 100% 原样生效。所以这里既钉「带标记 = 首字死线归零」，也钉「不带标记 = 分组快照
// 逐字段不变」，并用真链路端到端跑一遍两种情形。
//
// 本文件静态编写，未在本机运行（环境约束禁止 go test）。

// internalTestBudgetGin 造一个带（可选）死线的 gin context：只用来喂分组口径函数。
func internalTestBudgetGin(t *testing.T, timeout time.Duration) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	if timeout > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		t.Cleanup(cancel)
		req = req.WithContext(ctx)
	}
	c.Request = req
	return c
}

// 真实用户转发 / 普通内部测试：没有标记，分组快照一个字段都不许变。
func TestInternalTestGroupTimingsLeaveOrdinaryTrafficAlone(t *testing.T) {
	group := applyGroupGlobalDefaultsResolved(dbmodel.Group{}, "", 120, 600)
	if group.FirstTokenTimeOut != 120 || group.TotalTimeOut != 600 {
		t.Fatalf("precondition: global defaults not injected: %+v", group)
	}
	// 真实用户转发：调用方死线再长也不许抬高/清掉全局首字死线。
	c := internalTestBudgetGin(t, 240*time.Second)
	got := internalTestGroupTimings(c, group)
	if got.FirstTokenTimeOut != 120 || got.TotalTimeOut != 600 {
		t.Fatalf("normal traffic must keep the global first-token deadline: %+v", got)
	}
	if InternalTestDisablesFirstTokenTimeout(c) {
		t.Fatal("a plain request must never be marked")
	}
}

// 别的内部测试标记（批量采样压日志）不能顺带触发首字豁免——两个标记互不相干。
func TestInternalTestGroupTimingsIgnoreOtherInternalTestMarks(t *testing.T) {
	group := applyGroupGlobalDefaultsResolved(dbmodel.Group{}, "", 120, 600)
	c := internalTestBudgetGin(t, 240*time.Second)
	MarkSuppressInternalTestRelayLog(c)
	got := internalTestGroupTimings(c, group)
	if got.FirstTokenTimeOut != 120 || got.TotalTimeOut != 600 {
		t.Fatalf("an unrelated internal-test mark must not relax the first-token deadline: %+v", got)
	}
}

// 带标记（Creative）：首字死线归零（全局默认被退回），整次上限不得早于调用方死线。
func TestCreativeInternalTestGroupTimings(t *testing.T) {
	t.Run("first-token deadline is dropped, wide global ceiling is kept", func(t *testing.T) {
		group := applyGroupGlobalDefaultsResolved(dbmodel.Group{}, "", 120, 600)
		c := internalTestBudgetGin(t, 360*time.Second)
		MarkDisableInternalTestFirstTokenTimeout(c)
		got := internalTestGroupTimings(c, group)
		if got.FirstTokenTimeOut != 0 {
			t.Fatalf("creative internal test must not carry a first-token deadline, got %d", got.FirstTokenTimeOut)
		}
		if got.TotalTimeOut != 600 {
			t.Fatalf("a ceiling wider than the caller deadline must be left alone, got %d", got.TotalTimeOut)
		}
	})
	t.Run("a shorter ceiling is raised to the caller deadline", func(t *testing.T) {
		group := applyGroupGlobalDefaultsResolved(dbmodel.Group{}, "", 120, 120)
		c := internalTestBudgetGin(t, 360*time.Second)
		MarkDisableInternalTestFirstTokenTimeout(c)
		got := internalTestGroupTimings(c, group)
		// 360s 的档位不能被 120s 的整次上限先掐断；向上取整允许比死线晚不到 1s。
		if got.TotalTimeOut < 359 || got.TotalTimeOut > 361 {
			t.Fatalf("ceiling = %d, want ≈360（不早于调用方死线）", got.TotalTimeOut)
		}
	})
	t.Run("a disabled ceiling stays disabled", func(t *testing.T) {
		group := dbmodel.Group{TotalTimeOut: 0}
		c := internalTestBudgetGin(t, 240*time.Second)
		MarkDisableInternalTestFirstTokenTimeout(c)
		got := internalTestGroupTimings(c, group)
		if got.TotalTimeOut != 0 {
			t.Fatalf("0 = ceiling off must not be turned into a deadline, got %d", got.TotalTimeOut)
		}
	})
	t.Run("no caller deadline leaves the configured ceiling alone", func(t *testing.T) {
		group := dbmodel.Group{TotalTimeOut: 90}
		c := internalTestBudgetGin(t, 0)
		MarkDisableInternalTestFirstTokenTimeout(c)
		got := internalTestGroupTimings(c, group)
		if got.TotalTimeOut != 90 {
			t.Fatalf("without a caller deadline the configured ceiling must stand, got %d", got.TotalTimeOut)
		}
		if got.FirstTokenTimeOut != 0 {
			t.Fatalf("first-token deadline must still be dropped, got %d", got.FirstTokenTimeOut)
		}
	})
}

// A3：请求级额外预算（中段 idle 钟 / header 预算）的收口——只有带标记且有界 ctx 才关掉，
// 其余逐字返回配置值（普通用户与普通测试的预算行为必须一位不变）。
func TestInternalTestExtraTimeoutBudget(t *testing.T) {
	const idle, header = 300 * time.Second, 20 * time.Second
	bounded, cancelBounded := context.WithTimeout(context.Background(), 360*time.Second)
	defer cancelBounded()
	unbounded := context.Background()
	plain := internalTestBudgetGin(t, 360*time.Second)
	marked := internalTestBudgetGin(t, 360*time.Second)
	MarkDisableInternalTestFirstTokenTimeout(marked)

	t.Run("unmarked traffic keeps the configured budgets", func(t *testing.T) {
		for _, configured := range []time.Duration{idle, header, 0} {
			if got := internalTestExtraTimeoutBudget(plain, bounded, configured); got != configured {
				t.Fatalf("unmarked: budget = %s, want %s（普通用户/普通测试预算必须原样）", got, configured)
			}
		}
	})
	t.Run("creative with a bounded context drops both extra timers", func(t *testing.T) {
		for _, configured := range []time.Duration{idle, header} {
			if got := internalTestExtraTimeoutBudget(marked, bounded, configured); got != 0 {
				t.Fatalf("creative bounded: budget = %s, want 0（只由 ctx 死线兜底）", got)
			}
		}
	})
	t.Run("creative without a caller deadline keeps the configured budget", func(t *testing.T) {
		for _, configured := range []time.Duration{idle, header} {
			if got := internalTestExtraTimeoutBudget(marked, unbounded, configured); got != configured {
				t.Fatalf("no deadline: budget = %s, want %s（不许变成无限等待）", got, configured)
			}
			if got := internalTestExtraTimeoutBudget(marked, nil, configured); got != configured {
				t.Fatalf("nil ctx: budget = %s, want %s", got, configured)
			}
		}
	})
	t.Run("an already-disabled budget stays disabled", func(t *testing.T) {
		if got := internalTestExtraTimeoutBudget(marked, bounded, 0); got != 0 {
			t.Fatalf("budget = %s, want 0", got)
		}
	})
}

// relayAttemptGin 必须 nil-safe：上游 header 预算的现有用例直接建 attempt、不建
// relayRequest（upstream_header_timeout_test.go），那里取 gin context 不能崩。
func TestRelayAttemptGinNilSafe(t *testing.T) {
	var nilAttempt *relayAttempt
	if got := relayAttemptGin(nilAttempt); got != nil {
		t.Fatal("nil attempt must not expose a gin context")
	}
	if got := relayAttemptGin(&relayAttempt{}); got != nil {
		t.Fatal("an attempt without relayRequest must not expose a gin context")
	}
	c := internalTestBudgetGin(t, 360*time.Second)
	if got := relayAttemptGin(&relayAttempt{relayRequest: &relayRequest{c: c}}); got != c {
		t.Fatal("the attempt's request gin context must be returned")
	}
}

// newCreativeChannelTestUpstream 模拟「上游很快回响应头，但正文要算一会儿才出来」。
// 全局首字死线是 1s、正文在 1.5s 才写：只有真的跳过首字判定才可能成功。
func newCreativeChannelTestUpstream(t *testing.T, delay time.Duration, content string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"id":"chatcmpl_slow","object":"chat.completion","created":1,` +
			`"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"` +
			content + `"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newChannelTestGin 造一个非流式 chat 请求（Creative 检测的发送形状：要整段回复）。
func newChannelTestGin(t *testing.T, timeout time.Duration) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
		"model":"request-model",
		"stream":false,
		"messages":[{"role":"user","content":"画一只鹈鹕"}]
	}`))
	req.Header.Set("Content-Type", "application/json")
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	c.Request = req.WithContext(ctx)
	c.Set("api_key_id", 0)
	c.Set("user_id", 0)
	c.Set("user_role", string(dbmodel.UserRoleAdmin))
	c.Set("request_ip", "127.0.0.1")
	return rec, c
}

// newCreativeChannelTestChannel 为一次子用例造一个独立渠道：自己的慢上游 + 自己的 DB 行 +
// 干净的断路器/Key 状态（上一个子用例的失败不许污染下一个）。
func newCreativeChannelTestChannel(t *testing.T, name string) dbmodel.Channel {
	t.Helper()
	upstream := newCreativeChannelTestUpstream(t, 1500*time.Millisecond, "PELICAN-OK")
	channel := dbmodel.Channel{
		Name:         name,
		Type:         outbound.OutboundTypeOpenAIChat,
		Enabled:      true,
		BaseUrls:     []dbmodel.BaseUrl{{URL: upstream.URL}},
		Keys:         []dbmodel.ChannelKey{{Enabled: true, ChannelKey: "creative-key"}},
		Model:        "upstream-model",
		ModelMapping: map[string]string{"request-model": "upstream-model"},
		Priority:     1,
	}
	// 渠道测试允许测「关熔断」的渠道（生产内部入口同口径），也让本用例不依赖冷却状态。
	channel.DisableCircuitBreaker = true
	if err := op.ChannelCreate(&channel, context.Background()); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	balancer.ResetChannel(channel.ID)
	t.Cleanup(func() { balancer.ResetChannel(channel.ID) })
	return channel
}

// 端到端：同一条慢上游、同一个全局首字死线，普通渠道测试被掐、Creative 检测不被掐。
func TestCreativeChannelTestBypassesGlobalFirstTokenTimeout(t *testing.T) {
	setupRelayErrorDB(t)
	// 生产值 120s 的等价小值：测试只等 1s。
	setIdleSetting(t, dbmodel.SettingKeyFirstTokenTimeOutDefault, "1")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamDataTimeoutSec, "30")
	setIdleSetting(t, dbmodel.SettingKeyRelayStreamKeepaliveSec, "0")

	t.Run("ordinary channel test keeps the global deadline", func(t *testing.T) {
		channel := newCreativeChannelTestChannel(t, "creative-first-token-ordinary")
		rec, c := newChannelTestGin(t, 30*time.Second)
		HandlerForChannelTest(inbound.InboundTypeOpenAIChat, c, channel)
		// 1s 首字死线把这次尝试判失败：拿不到 200，也拿不到上游那句正文。
		if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "PELICAN-OK") {
			t.Fatalf("the global first-token deadline must still cut an ordinary channel test: %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("creative channel test is bounded only by its own context", func(t *testing.T) {
		channel := newCreativeChannelTestChannel(t, "creative-first-token-bypass")
		rec, c := newChannelTestGin(t, 30*time.Second)
		MarkDisableInternalTestFirstTokenTimeout(c)
		HandlerForChannelTest(inbound.InboundTypeOpenAIChat, c, channel)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "PELICAN-OK") {
			t.Fatalf("a creative channel test must not be cut by the global first-token deadline: %d %s", rec.Code, rec.Body.String())
		}
	})
}
