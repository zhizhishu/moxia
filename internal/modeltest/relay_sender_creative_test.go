package modeltest

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/relay"
	"github.com/zhizhishu/moxia/internal/transformer/inbound"
	transformermodel "github.com/zhizhishu/moxia/internal/transformer/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
)

// Creative 检测的首字超时豁免：只有「设了创作档」的发送器才给 relay 那一跳打
// MarkDisableInternalTestFirstTokenTimeout 标记；普通探针一个字节都不变。
//
// 这是红线的一半：全局 first_token_time_out_default（生产 120s）对普通渠道测试与所有
// 真实用户转发必须 100% 原样生效，所以「普通探针不带标记」与「Creative 带标记」两件事
// 必须同时钉住。
//
// 本文件静态编写，未在本机运行（环境约束禁止 go test）。
func TestRelaySenderMarksFirstTokenBypassOnlyForCreative(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name  string
		setup func(*RelaySender)
		want  bool
	}{
		{name: "creative high", setup: func(s *RelaySender) { s.SetCreativeThinkingEffort("high") }, want: true},
		{name: "creative xhigh", setup: func(s *RelaySender) { s.SetCreativeThinkingEffort("xhigh") }, want: true},
		{name: "creative max", setup: func(s *RelaySender) { s.SetCreativeThinkingEffort("max") }, want: true},
		{name: "creative off is still a creative send", setup: func(s *RelaySender) { s.SetCreativeThinkingEffort("off") }, want: true},
		{name: "creative compatibility switch", setup: func(s *RelaySender) { s.SetCreativeThinkingDefaults(true) }, want: true},
		{name: "ordinary probe", setup: func(*RelaySender) {}, want: false},
		{
			name:  "creative switch turned back off",
			setup: func(s *RelaySender) { s.SetCreativeThinkingDefaults(true); s.SetCreativeThinkingDefaults(false) },
			want:  false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &RelaySender{
				channel:      dbmodel.Channel{Type: outbound.OutboundTypeOpenAIChat},
				requestModel: "drawing-model",
				inboundType:  inbound.InboundTypeOpenAIChat,
			}
			tc.setup(sender)
			var (
				calls int
				seen  []bool
			)
			_, _, err := sender.sendWithRelayHandler(context.Background(), modelverify.Ask{Prompt: "画一只鹈鹕"},
				func(c *gin.Context) *transformermodel.InternalLLMResponse {
					calls++
					seen = append(seen, relay.InternalTestDisablesFirstTokenTimeout(c))
					c.Status(200)
					return &transformermodel.InternalLLMResponse{}
				})
			if err != nil {
				t.Fatalf("fake handler send failed: %v", err)
			}
			if calls != 1 {
				t.Fatalf("creative sends must not retry: calls=%d want 1", calls)
			}
			for i, got := range seen {
				if got != tc.want {
					t.Fatalf("request %d first-token bypass = %v, want %v（creative=%q）", i+1, got, tc.want, sender.creativeEffort)
				}
			}
		})
	}
}

// 标记写入对 nil context 必须是空操作：Send 的正常路径永远有 gin context，但不许出现
// 「少传一个参数就 panic」的地雷。
func TestMarkCreativeFirstTokenBypassNilSafe(t *testing.T) {
	var nilSender *RelaySender
	nilSender.markCreativeFirstTokenBypass(nil)
	sender := &RelaySender{creativeEffort: "high"}
	sender.markCreativeFirstTokenBypass(nil)
	empty := &RelaySender{}
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	empty.markCreativeFirstTokenBypass(c)
	if relay.InternalTestDisablesFirstTokenTimeout(c) {
		t.Fatal("an ordinary sender must never mark the request")
	}
	sender.markCreativeFirstTokenBypass(c)
	if !relay.InternalTestDisablesFirstTokenTimeout(c) {
		t.Fatal("a creative sender must mark the request")
	}
}
