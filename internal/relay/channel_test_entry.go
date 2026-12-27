package relay

import (
	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/moxia/internal/model"
	transformerModel "github.com/zhizhishu/moxia/internal/transformer/model"
)

// 渠道测试/模型检测的内部入口（用户 2026-11-26 拍板，学 new-api
// controller/channel-test.go 的 testChannel）。
//
// 与正常转发的关系：入口不同，链路同一。HandlerForChannelTest（在 relay.go）
// 直接以参数指定被测渠道——不是请求头、不是请求体字段、不是 gin context 里
// 偷渡的标记，外部调用者无法伪造，relay 的 HTTP 入口永远拿不到它。检测请求
// 与一次真实转发在字节层面无法区分（指纹/形状/cloak/闸门/attempts/转发日志
// 全链一致），差异全部是「不碰用户侧」：不鉴权、不选路、不占额度、默认不注入
// 提示词。渠道 RPM 照计（fix-1127 用户拍板「层层约束」：测试花的是渠道真实名额）。
//
// 唯一例外是红队实验：进程内发送器可以显式标记一个「模拟方案」
// （MarkInternalTestSimulatedPlan），让这次检测按那个方案读提示词规则并按
// (方案, 渠道) 判脱敏。标记只在 HandlerForChannelTest 这条内测入口生效
// （internalTestChannel != nil），公共 HTTP 入口与真实用户流量永远读不到它。
//
// 身份：合成上下文不带任何 API Key/用户（api_key_id/user_id 全零值）。统计与
// last_used 的 op 层函数对零 id 本来就是空操作；日志行以
// request_source=model_test 标记（见 metrics.buildRelayLog）。

// ChannelTestReceipt is opt-in and internal only. The HTTP status and a partial
// response are not evidence of terminal success: Save settles that exactly once.
type ChannelTestReceipt struct {
	Settled  bool
	Success  bool
	Stream   bool
	Attempts []dbmodel.ChannelAttempt
	Failure  string
}

const testReceiptContextKey = "moxia_internal_channel_test_receipt"

func ObserveChannelTest(c *gin.Context) *ChannelTestReceipt {
	receipt := new(ChannelTestReceipt)
	c.Set(testReceiptContextKey, receipt)
	return receipt
}

func channelTestReceipt(c *gin.Context) *ChannelTestReceipt {
	value, _ := c.Get(testReceiptContextKey)
	receipt, _ := value.(*ChannelTestReceipt)
	return receipt
}

func (m *RelayMetrics) settleChannelTest(success bool, err error, attempts []dbmodel.ChannelAttempt) {
	r := m.testReceipt
	if r == nil || r.Settled {
		return
	}
	r.Settled = true
	r.Success = success
	r.Attempts = append([]dbmodel.ChannelAttempt(nil), attempts...)
	if err != nil {
		r.Failure = auditErrorMessage(err, m.failureSecrets...)
	}
}

// suppressRelayLogContextKey 是 gin context 里「本条内部测试请求不写转发日志行」
// 的键。批量采样和显式汇总模式不逐条留行；单次兼容测试保留 relay 原始日志。
const suppressRelayLogContextKey = "moxia_internal_test_suppress_log"

// MarkSuppressInternalTestRelayLog 标记本条内部测试请求不落转发日志行。
func MarkSuppressInternalTestRelayLog(c *gin.Context) {
	if c != nil {
		c.Set(suppressRelayLogContextKey, true)
	}
}

// simulatedPlanContextKey 是 gin context 里「本次内部测试按这个方案 ID 判范围」的键。
//
// 写入者只有进程内的红队实验发送器（modeltest.RelaySender 在显式设置模拟方案时打标），
// 且只在内测入口被读（handlerImpl 的 internalTestChannel != nil 分支）：HTTP 公共入口
// 读到的恒为 0，与真实用户流量、普通渠道测试、模型检测、hlwy 采样、基线红队跑批完全一致。
const simulatedPlanContextKey = "moxia_internal_test_simulated_plan"

// MarkInternalTestSimulatedPlan 标记本次内部测试按 planID 这个模拟方案判范围。
// 没上下文或 planID <= 0 时是空操作（0 = 不模拟，按无方案处理）。
func MarkInternalTestSimulatedPlan(c *gin.Context, planID int) {
	if c == nil || planID <= 0 {
		return
	}
	c.Set(simulatedPlanContextKey, planID)
}

// InternalTestSimulatedPlanID 报告本次内部测试显式标记的模拟方案 ID。
// 没上下文 / 没标记 / 类型不对 / 非正数一律返回 0。
func InternalTestSimulatedPlanID(c *gin.Context) int {
	if c == nil {
		return 0
	}
	value, ok := c.Get(simulatedPlanContextKey)
	if !ok {
		return 0
	}
	planID, ok := value.(int)
	if !ok || planID <= 0 {
		return 0
	}
	return planID
}

// disableFirstTokenTimeoutContextKey 是 gin context 里「本条内部测试请求不做首字超时判定」
// 的键（用户 11-29 拍板：鹈鹕/Creative 出图可能要几分钟，全局
// first_token_time_out_default 的首字死线会把它当成「上游不说话」掐掉）。
//
// 写入者只有进程内的 Creative 检测发送器（modeltest.RelaySender 在 creativeEffort
// 非空时打标），HTTP 入口与普通渠道测试都不写它。所以真实用户流量与普通测试读到的
// 恒为 false，分组首字超时与全局默认一字不变（红线）。
const disableFirstTokenTimeoutContextKey = "moxia_internal_test_disable_first_token_timeout"

// MarkDisableInternalTestFirstTokenTimeout 标记本条内部测试请求不设首字超时（仅 Creative 检测）。
func MarkDisableInternalTestFirstTokenTimeout(c *gin.Context) {
	if c != nil {
		c.Set(disableFirstTokenTimeoutContextKey, true)
	}
}

// InternalTestDisablesFirstTokenTimeout 报告本条请求是否被显式要求跳过首字超时。
// 非标记请求（普通渠道测试 / 所有真实转发）恒返回 false。
func InternalTestDisablesFirstTokenTimeout(c *gin.Context) bool {
	if c == nil {
		return false
	}
	return c.GetBool(disableFirstTokenTimeoutContextKey)
}

// internalResponseContextKey 是 gin context 里回写最终内部响应的键。
// 只有测试入口的请求会写——它是进程内调用方取结果的回传通道，不是输入标记。
const internalResponseContextKey = "moxia_internal_test_response"

// stashInternalResponse 把最终内部响应回写到 gin context（仅测试入口请求）。
// handlerImpl 里以 defer 挂在收尾，metrics.Save 之后、返回之前执行，内部发送器
// 在 HandlerForChannelTest 返回后读取。
func stashInternalResponse(c *gin.Context, metrics *RelayMetrics) {
	if c == nil || metrics == nil || metrics.InternalResponse == nil {
		return
	}
	c.Set(internalResponseContextKey, metrics.InternalResponse)
}

// internalErrorContextKey 是 gin context 里回写管理员视角失败明细的键。
// 检测链路（RelaySender）读到的是 relay 写给下游客户端的响应体——那是
// clientSafeUpstreamMessage 统一出口打码后的通用文案，管理员看不出上游为什么
// 拒（如 "API budget exhausted"）。转发主链在收尾时把 auditErrorMessage 口径的
// 管理端明细写进这个键，仅测试入口请求。客户端出口不受影响。
const internalErrorContextKey = "moxia_internal_test_error"

// internalErrorStatusContextKey 是 gin context 里回写「最终失败对应的真实上游 HTTP 状态」
// 的键。只从本次 finalErr 的结构化 upstreamError 取值，不从文案猜，也不扫描其它 attempt。
const internalErrorStatusContextKey = "moxia_internal_test_upstream_status"

// stashInternalTestError 把管理端失败明细回写到 gin context（仅测试入口请求）。
// 优先取最后一条失败 attempt 的消息——它走 attemptAuditMessage/auditErrorMessage，
// 上游原话（"upstream said: …"）已经在里面；没有 attempt 明细时回落 finalErr 本身。
func stashInternalTestError(c *gin.Context, finalErr error, attempts []dbmodel.ChannelAttempt, secrets ...string) {
	if c == nil || finalErr == nil {
		return
	}
	if _, _, _, isLocal := localRelayErrorDetails(finalErr); !isLocal {
		if upErr := upstreamErrorOf(finalErr); upErr != nil && upErr.statusCode >= 400 && upErr.statusCode < 600 {
			c.Set(internalErrorStatusContextKey, upErr.statusCode)
		}
	}
	msg := ""
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].Status == dbmodel.AttemptFailed && attempts[i].Msg != "" {
			msg = attempts[i].Msg
			break
		}
	}
	if msg == "" {
		msg = auditErrorMessage(finalErr, secrets...)
	}
	if msg != "" {
		c.Set(internalErrorContextKey, msg)
	}
}

// InternalTestError 供进程内调用方（modeltest 的 relay 发送器）取回管理员视角
// 失败明细；非测试入口或没有明细时返回空串。
func InternalTestError(c *gin.Context) string {
	if c == nil {
		return ""
	}
	v, ok := c.Get(internalErrorContextKey)
	if !ok {
		return ""
	}
	msg, _ := v.(string)
	return msg
}

// InternalTestUpstreamStatus 返回本次内部测试最终失败对应的真实上游 HTTP 状态；
// 本地错误/渠道闸门/取消等没有上游响应时返回 0。
func InternalTestUpstreamStatus(c *gin.Context) int {
	if c == nil {
		return 0
	}
	v, ok := c.Get(internalErrorStatusContextKey)
	if !ok {
		return 0
	}
	status, _ := v.(int)
	if status < 400 || status >= 600 {
		return 0
	}
	return status
}

// InternalTestResponse 供进程内调用方（modeltest 的 relay 发送器）在
// HandlerForChannelTest 返回后取回最终内部响应；非测试入口或没有响应时返回 nil。
func InternalTestResponse(c *gin.Context) *transformerModel.InternalLLMResponse {
	if c == nil {
		return nil
	}
	v, ok := c.Get(internalResponseContextKey)
	if !ok {
		return nil
	}
	resp, ok := v.(*transformerModel.InternalLLMResponse)
	if !ok {
		return nil
	}
	return resp
}
