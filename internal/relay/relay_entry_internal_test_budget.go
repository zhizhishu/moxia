package relay

import (
	"context"
	"math"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
)

// 内部渠道测试（HandlerForChannelTest）里「鹈鹕/Creative」专用的超时口径。
//
// 为什么需要单独一条：首字超时（first_token_time_out_default，生产 120s，经
// applyGroupGlobalDefaults 注入每一个分组）回答的是「真实用户等第一个字能忍多久」。
// Creative 检测问的却是另一件事——「这张图能不能画完」，一张复杂 SVG/HTML 推演几分钟
// 很正常，用首字死线去掐它得到的是假红（渠道没坏，只是画得慢）。所以只有带了
// MarkDisableInternalTestFirstTokenTimeout 标记的那一条路把首字死线归零，整体交给
// 调用方自己的有界 context（creative_audit 的档位总超时：240s / 360s）。
//
// 红线：这个标记只能由进程内的 Creative 发送器写入。普通渠道测试与所有真实用户请求
// 都没有它，internalTestGroupTimings 原样返回入参分组，分组快照逐字段不变。
//
// 同一份口径的另一半在 internalTestExtraTimeoutBudget：中段 idle 钟（300s）与「等上游响应
// 头预算」这两道请求级 timer 也只在带标记且有界 ctx 时让路给 ctx，其余路径预算一字不变。
func internalTestGroupTimings(c *gin.Context, group dbmodel.Group) dbmodel.Group {
	if !InternalTestDisablesFirstTokenTimeout(c) {
		return group
	}
	// 全局默认已经由 enrichGroupForSmartRouting 的漏斗注入了，这里把它退回去：
	// 标记请求不设首字超时（0 = 各条首字路径都不起表）。
	group.FirstTokenTimeOut = 0
	// 第三道钟（整次请求上限）若配得比调用方的死线还短，会先于 Creative 档位总超时
	// 掐断这张图。只放宽到调用方 ctx 的死线为止，绝不越过它——有界 context 始终是上限。
	group.TotalTimeOut = totalTimeoutNoEarlierThanCallerDeadline(group.TotalTimeOut, c)
	return group
}

// internalTestFirstTokenBypass 报告「本条请求确实是进程内渠道测试入口、而且带了首字豁免
// 标记」——两个条件都满足才算。光是标记存在不够：HTTP 入口（testChannel 恒为 nil）
// 永远拿不到豁免，真实用户流量不受任何影响。
func internalTestFirstTokenBypass(c *gin.Context, testChannel *dbmodel.Channel) bool {
	return testChannel != nil && InternalTestDisablesFirstTokenTimeout(c)
}

// totalTimeoutNoEarlierThanCallerDeadline 把整次请求上限放宽到「不早于调用方 ctx 死线」。
//
//   - 调用方没有死线：不做任何调整（保持配置值，含 0 = 关闭）；
//   - 配置 0（关闭）或配得比 ctx 还宽：保持配置值（本来就比 ctx 晚）；
//   - 配得比 ctx 更短：抬高到 ctx 的剩余秒数（向上取整，最多比死线晚不到 1s）。
func totalTimeoutNoEarlierThanCallerDeadline(configured int, c *gin.Context) int {
	remaining, ok := callerDeadlineRemaining(c)
	if !ok {
		return configured
	}
	seconds := int(math.Ceil(remaining.Seconds()))
	if seconds <= 0 {
		return configured
	}
	if configured <= 0 || configured >= seconds {
		return configured
	}
	return seconds
}

// callerDeadlineRemaining 取本条请求 context 还剩多久（没有死线时 ok=false）。
func callerDeadlineRemaining(c *gin.Context) (time.Duration, bool) {
	if c == nil || c.Request == nil {
		return 0, false
	}
	deadline, ok := c.Request.Context().Deadline()
	if !ok {
		return 0, false
	}
	return time.Until(deadline), true
}

// relayAttemptGin 取出这次尝试所属请求的 gin context。envelope-only 夹具（只建 attempt、
// 不建 relayRequest，见 upstream_header_timeout_test.go）没有它，返回 nil 而不是崩。
func relayAttemptGin(ra *relayAttempt) *gin.Context {
	if ra == nil || ra.relayRequest == nil {
		return nil
	}
	return ra.c
}

// internalTestExtraTimeoutBudget 是请求级额外预算（中段 idle 钟 / 等上游响应头的预算）的
// 唯一收口点：只有携带 Creative 内部测试标记、且本次尝试的 context 已经有死线时，才把这道
// 额外的钟关掉（返回 0）——一张图整体由 ctx 的档位总超时（240s / 360s）兜底，不让 300s 的
// idle 钟或运维配的 header 预算抢先截断一张还在正常推演的图。
//
// 其余情况逐字返回配置值，所以普通用户/普通测试的预算行为一位不变：
//   - 没有标记（普通渠道测试 + 所有真实转发）：原样返回 configured；
//   - 有标记但没有死线（合成/异常输入）：也返回 configured，绝不把请求变成无限等待；
//   - configured 本来 <= 0（该预算已关闭）：原样返回。
//
// 标记只能由进程内的 Creative 发送器写入（MarkDisableInternalTestFirstTokenTimeout），
// HTTP 入口拿不到它，所以这条放宽借不到真实流量。
func internalTestExtraTimeoutBudget(c *gin.Context, ctx context.Context, configured time.Duration) time.Duration {
	if configured <= 0 || ctx == nil || !InternalTestDisablesFirstTokenTimeout(c) {
		return configured
	}
	if _, ok := ctx.Deadline(); !ok {
		return configured
	}
	return 0
}
