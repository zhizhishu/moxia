package modeltest

import (
	"github.com/gin-gonic/gin"

	"github.com/zhizhishu/moxia/internal/relay"
)

// Creative（鹈鹕出图）检测的两件事，单独放在这里：
//
//  1. 档位开关（从 relay_sender.go 挪出来，那个文件已经顶在 archguard 的历史行数上限上）；
//  2. 首字超时豁免标记——Creative 的题目是「画一张画」，一张复杂 SVG/HTML 推演几分钟很
//     正常。relay 的全局 first_token_time_out_default（生产 120s）问的是「真实用户等第一个
//     字能忍多久」，拿它掐创作检测只会得到假红（渠道没坏，只是画得慢）。所以 creativeEffort
//     非空时给这条进程内测试请求打标，让 relay 的测试入口不注入全局首字死线，整体交给
//     creative_audit 自己的档位总超时（240s / 360s）兜底。
//
// 🔴 红线：标记只在 creativeEffort 非空时写入。普通探针、普通渠道测试与所有真实用户转发
// 请求的 creativeEffort 都是空，永远走不到这里——全局首字超时对正常流量 100% 原样生效。

// SetCreativeThinkingDefaults is the compatibility switch for creative callers.
func (s *RelaySender) SetCreativeThinkingDefaults(v bool) {
	if v {
		s.SetCreativeThinkingEffort("high")
	} else {
		s.creativeEffort = ""
		s.lastCreativeEffective.Store("")
	}
}

// SetCreativeThinkingEffort configures the sender before its first request.
// An omitted selection uses high. Public request validation rejects invalid values.
func (s *RelaySender) SetCreativeThinkingEffort(level string) {
	switch level {
	case "off", "low", "medium", "high", "xhigh", "max":
		s.creativeEffort = level
	default:
		s.creativeEffort = "high"
	}
	s.lastCreativeEffective.Store("")
}

// LastCreativeEffectiveEffort describes the projected request, not a promise
// that the model honored it. Ordinary probes leave this value empty.
func (s *RelaySender) LastCreativeEffectiveEffort() string {
	level, _ := s.lastCreativeEffective.Load().(string)
	return level
}

// markCreativeFirstTokenBypass 给 Creative 检测这一跳打上「不做首字超时判定」的标记。
// 只在 creativeEffort 非空（= 调用方显式设了创作档）时生效；nil context 与普通探针都是空操作。
func (s *RelaySender) markCreativeFirstTokenBypass(c *gin.Context) {
	if s == nil || c == nil || s.creativeEffort == "" {
		return
	}
	relay.BindCreativeAttempt(c)
	relay.MarkDisableInternalTestFirstTokenTimeout(c)
}
