package modeltest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	dbmodel "github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/relay"
	"github.com/zhizhishu/octopus/internal/relay/balancer"
	"github.com/zhizhishu/octopus/internal/transformer/inbound"
	geminiInbound "github.com/zhizhishu/octopus/internal/transformer/inbound/gemini"
	transformermodel "github.com/zhizhishu/octopus/internal/transformer/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
	geminiOutbound "github.com/zhizhishu/octopus/internal/transformer/outbound/gemini"
	openaiOutbound "github.com/zhizhishu/octopus/internal/transformer/outbound/openai"
)

// ErrChannelGateBusy 标记一次发送被**本地渠道闸门**（并发位/RPM 名额）挡下——
// 请求一次都没发到上游。这不是上游拒收：渠道只是此刻满，等到名额空出来
// （RPM 整分钟桶滚动/并发释放）再发就是。调用方用 errors.Is 判定，
// 文案本身就是归因子「渠道限流（本地）」（fix-1127 返工，用户拍板）。
var ErrChannelGateBusy = errors.New("渠道限流（本地）")

// IsChannelGateBusy 判定错误是不是本地闸门忙（含 UpstreamStatusError 包装）。
func IsChannelGateBusy(err error) bool {
	return errors.Is(err, ErrChannelGateBusy)
}

// ChannelGateBusyWait 给出闸门忙后的建议等待：RPM 是整分钟桶（见
// balancer/channel_gate.go），等不到下一分钟名额不会重置；并发位通常远早于此
// 释放，但等待上层本就在异步采样/实验里，正确性优先。下一分钟边界 + 一点余量。
func ChannelGateBusyWait() time.Duration {
	now := time.Now()
	next := now.Truncate(time.Minute).Add(time.Minute)
	return time.Until(next) + 200*time.Millisecond
}

// RelaySender 把渠道测试 / 模型检测（含鹈鹕 creative）的题目经**正常 relay 转发
// 链路**发出去（用户 2026-11-26 拍板：学 new-api controller/channel-test.go，
// 不再用 modeltest 自建探针出站，也不需要任何 API Key）。
//
// 与 ProbeSender 的分工：
//   - ProbeSender 仍服务断路器定时探测（探针契约不动，shape 由 testChannelKey
//     那套负责）；红队实验自 fix-1127 起也走 RelaySender。
//   - RelaySender 是渠道测试/模型检测的出站：进程内合成一个 gin 请求（不带任何
//     身份），直接调 relay.HandlerForChannelTest——被测渠道以参数直指定。上游
//     指纹/形状/cloak/闸门/attempts/转发日志全部走生产同一条链路——对上游而言，
//     一次检测请求与一次真实转发在字节层面无法区分；对运营而言，转发日志里能
//     看到这次检测的 attempts、耗时、费用，request_source=model_test。
//
// 测试语义（relay/channel_test_entry.go）：候选只有被测渠道，不跳渠道、无兜底、
// 无救援、不占用户额度、不注入提示词规则。渠道 RPM 照计（fix-1127 用户拍板，与正常
// 请求同一计数点）。渠道停用不拦（测一条
// 停用渠道是合法操作）。没保存（ID<=0）的渠道不许测——准入直接拒，见下。
type RelaySender struct {
	channel      dbmodel.Channel
	requestModel string
	endpoint     string
	inboundType  inbound.InboundType
	// suppressRelayLog：批量采样（hlwy）要求逐请求不写转发日志行（fix-1127
	// 第 3 项：一轮采样只落一条汇总日志，不刷 100–200 条）。
	suppressRelayLog      bool
	creativeEffort        string       // empty for ordinary probes
	lastCreativeEffective atomic.Value // stores a wire-level description (string)
	// lastThinkingOffRejected：上一次 Send 是否因「关思考字段被上游拒收」去掉注入
	// 重发过（腾讯 relay_audit.py 口径：带关推理参数，遇 400 去掉重试一次）。
	// 只做观测/归因——重试后的结果本身就是本次发送的结论，不再改写返回值。
	// 用 atomic 是因为同一个 sender 可能被并发调用（hlwy 采样），写入以最后一次
	// 落定为准，读侧永远拿到一个完整的 bool。
	lastThinkingOffRejected atomic.Bool
}

// LastThinkingOffRejected 报告上一次 Send 是否发生过「关思考被拒 → 去掉重发」，
// 供上层在检测报告里说明本次请求体做过降级（只读，不改变发送行为）。
func (s *RelaySender) LastThinkingOffRejected() bool {
	return s.lastThinkingOffRejected.Load()
}

// SetSuppressRelayLog 让之后每次 Send 都不落逐请求转发日志行（汇总行由调用方
// 在整轮结束时自落）。单次的渠道测试/检测不要用——那条日志正是运营要的观测。
func (s *RelaySender) SetSuppressRelayLog(v bool) {
	s.suppressRelayLog = v
}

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

// probeGLMThinkingModel 判定上游模型是不是智谱 GLM/z.ai 系（thinking 开关
// 家族）。与 transformer/outbound/openai/chat.go 的 isGLMModel 同一口径，
// 那边不导出，这里只在检测构造器里用。
//
// 🔴 Chat 分支的既有行为依赖它，**不做任何收窄**——包括 zai/glm 与 claude 交叉
// 命名的历史行为（如 zai/claude-sonnet-4 仍命中）。新的关思考判定请用
// probeDisableThinkingModel / probeDeepSeekThinkingSwitchModel。
func probeGLMThinkingModel(model string) bool {
	lower := strings.ToLower(model)
	return strings.Contains(lower, "glm") || strings.Contains(lower, "zai")
}

// probeDeepSeekRSeriesRegex 与 transformer/outbound/openai/chat.go:367 的
// deepseekRSeriesRegex 逐字相同：R 系自带思考，出站在能力判定之前先按它排除。
var probeDeepSeekRSeriesRegex = regexp.MustCompile(`(?i)deepseek-r\d+`)

// probeActualModelName 取厂商/部署前缀之后的**实际型号名**（最后一个 "/" 之后）。
// 网关常把模型写成 vendor/model（zai/glm-4.6、openrouter/deepseek-v4-pro），
// 前缀只是路由、不是型号语义；判定「这是什么型号」必须看末段，否则前缀会把型号
// 语义盖掉（zai/sonnet-4 被当 GLM、zai/deepseek-reasoner 被当 GLM 关闭型）。
//
// 尾斜杠先 TrimRight 再取末段：斜杠只该被忽略，两种贪快写法都会错——
//   - 回退整串（旧实现）：zai/sonnet-4/ 整串既不是裸别名也不含 -sonnet-，
//     Claude 排除会漏；openrouter/deepseek-v4-pro/ 也没法被 HasPrefix 命中 v4 族；
//   - 不 TrimRight 直接切：末段变空，能力判断与 Claude 排除一起丢。
//
// 所以 zai/sonnet-4/ 的实际型号是 sonnet-4（Claude）、
// openrouter/deepseek-v4-pro/ 是 deepseek-v4-pro（v4 族）。
func probeActualModelName(model string) string {
	m := strings.TrimRight(strings.ToLower(strings.TrimSpace(model)), "/")
	if i := strings.LastIndex(m, "/"); i >= 0 {
		return strings.TrimSpace(m[i+1:])
	}
	return m
}

// probeClaudeModelName 判定模型是不是 Claude 家族——**只看末段实际型号名**。
// IsClaudeCodeModel 的 "claude" 是子串判定，看全名会把路由段一起算进去：
// router/claude-fallback/deepseek-v4-pro 会因路由段含 "claude" 被当成 Claude，
// 于是漏发关思考（本函数要修的就是这个反例）。前缀一律不参与判定；末段仍交给
// IsClaudeCodeModel，所以 zai/sonnet-4 这类「前缀 + Claude 短别名」照样命中；
// 尾斜杠写法（claude-sonnet-4/、zai/sonnet-4/）先被 TrimRight 再取末段，仍是 Claude。
func probeClaudeModelName(model string) bool {
	return transformermodel.IsClaudeCodeModel(probeActualModelName(model))
}

// probeChatGLMLeg 是 Chat 分支关思考判定的「GLM/z.ai」那一支（leg 1），也是渠道
// 映射引入后唯一需要额外护栏的地方。
//
//   - 无映射（缺键或映射值为空）：**一字不变**地沿用旧口径，即
//     probeGLMThinkingModel 全名判定，含 zai/claude-sonnet-4、zai/deepseek-reasoner
//     这类 GLM/zai 与 Claude / 常开思考交叉命名的历史行为
//     （TestRelayProbeDisableThinkingCrossNaming、...VendorPrefix 钉着它们）。
//   - 命中非空映射（含渠道把型号映射到它自己）：判的是上游实际收到的型号，必须先
//     排除两类不该碰的型号：
//     1) 末段 Claude（probe-alias→zai/claude-sonnet-4）：旧 GLM 支会因 "zai" 前缀
//     写进 reasoning_effort=none，出站 applyGLMThinking 再转成
//     thinking:{"type":"disabled"} 打到真 Claude 上；
//     2) 常开思考型号（probe-alias→zai/deepseek-reasoner）：出站同样把它**转换**
//     成 thinking:{"type":"disabled"}（chat.go:855-878，不是剥离），等于给不吃
//     开关的型号凭空塞一个 disabled。
func probeChatGLMLeg(inboundModel, thinkingModel string, hasMapping bool) bool {
	if !hasMapping {
		return probeGLMThinkingModel(inboundModel)
	}
	if probeClaudeModelName(thinkingModel) {
		return false
	}
	if probeAlwaysThinkingModelName(thinkingModel) || probeAlwaysThinkingModelName(probeActualModelName(thinkingModel)) {
		return false
	}
	return probeGLMThinkingModel(thinkingModel)
}

// probeAlwaysThinkingModelName 判定「自带思考、不接受开关」的型号名：
// reasoner / *thinking* / deepseek-r<数字>。判据与出站 chat.go:369-387 的
// isDeepSeekReasonerModel 对齐——那边会先清空 ReasoningEffort 直接返回
// （:579-583），发了也是被静默吞掉（Responses 同协议出站则会原样发出去，更有
// 必要先拦住）。全名与末段任一命中都算命中，避免前缀路由绕开排除。
func probeAlwaysThinkingModelName(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(m, "reasoner") || strings.Contains(m, "thinking") ||
		probeDeepSeekRSeriesRegex.MatchString(m)
}

// probeDeepSeekThinkingSwitchModel 判定 DeepSeek 型号是否「默认开思考且确有
// 思考开关」——只有 deepseek-v4* / deepseek-flash* 两族，与
// transformer/outbound/openai/chat.go:703-709 的 isDeepSeekThinkingCapable 同一族口径。
//
// 🔴 能力名单只看**末段实际型号名**：中间路由段不是型号证据
// （router/deepseek-v4-route/deepseek-chat 实际是普通 deepseek-chat，不支持开关，
// 发了会被出站清掉（:589-593）或直接 400）。全名仅用于常开思考排除。
//
// 刻意排除（宁可不注入也不瞎填）：
//   - Claude 家族（probeClaudeModelName，含 zai/sonnet-4 这类前缀 + 短别名）：
//     思考形态由出站模型能力决定，检测链路对它必须一字不变；
//   - 自带思考、不接受开关的型号（probeAlwaysThinkingModelName）：全名与末段任
//     一命中都不注入，防止 zai/deepseek-reasoner 这类名字被前缀绕开；
//   - 普通 deepseek-chat：不在 isDeepSeekThinkingCapable 名单（chat.go:696-709），
//     出站会把 reasoning_effort 清空（:589-593），只发它关不掉。**只有**对已确认
//     支持开关的别名，才考虑在探针 Chat 入站直接写 thinking:{"type":"disabled"}
//     ——:589-593 只清 ReasoningEffort / ThinkingBudget，不动 Thinking，该字段会
//     原样出站。仓内没有该别名支持开关的证据，故不默认启用。
func probeDeepSeekThinkingSwitchModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" || probeClaudeModelName(m) {
		return false
	}
	actual := probeActualModelName(m)
	if probeAlwaysThinkingModelName(m) || probeAlwaysThinkingModelName(actual) {
		return false
	}
	return strings.HasPrefix(actual, "deepseek-v4") || strings.HasPrefix(actual, "deepseek-flash")
}

// probeDisableThinkingModel 是 Responses / Anthropic 两个分支共用的关思考判定：
// 这两个分支原先什么都不注入，对 Claude 家族必须一字不变 → 先排除 Claude；
// 常开思考型号（reasoner / *thinking* / deepseek-r<数字>）无论挂什么厂商前缀都
// 不注入；其余按**末段实际型号名**判定（前缀只是路由：zai/deepseek-reasoner 不能
// 因为前缀含 zai 就被当成 GLM 关闭型，zai/sonnet-4 不能因为前缀含 zai 就被当作
// GLM），DeepSeek 部分复用 probeDeepSeekThinkingSwitchModel。
// Chat 分支不用它（那里要保留未收窄的旧 GLM/zai 判定）。
func probeDisableThinkingModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" || probeClaudeModelName(m) {
		return false
	}
	actual := probeActualModelName(m)
	if probeAlwaysThinkingModelName(m) || probeAlwaysThinkingModelName(actual) {
		return false
	}
	if probeGLMThinkingModel(actual) {
		return true
	}
	return probeDeepSeekThinkingSwitchModel(m)
}

func pelicanAnthropicThinking(body map[string]any, name, effort string) string {
	actual := probeActualModelName(name)
	if !strings.HasPrefix(actual, "claude-") {
		return "unsupported"
	}
	id := transformermodel.NormalizeClaudeModelID(actual)
	family := func(prefix string) bool { return id == prefix || strings.HasPrefix(id, prefix+"-") }
	manual := family("claude-3-7-sonnet") || family("claude-opus-4") || family("claude-sonnet-4") || family("claude-haiku-4-5")
	if !manual && !transformermodel.ClaudeEffortCapabilityFor(name).Adaptive {
		return "unsupported"
	}
	if effort == "none" {
		thinking, config := transformermodel.ClaudeThinkingOff(name)
		body["thinking"] = thinking
		if config != nil {
			body["output_config"] = config
			return "low"
		}
		return "off"
	}
	if level := transformermodel.ClampClaudeEffort(name, effort); level != "" {
		body["thinking"] = map[string]any{"type": "adaptive"}
		body["output_config"] = map[string]any{"effort": level}
		return level
	}
	// Keep room for the answer beneath the 32000-token Messages limit.
	budget := map[string]int{"low": 1024, "medium": 8192, "high": 16384, "xhigh": 20480, "max": 24576}[effort]
	body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
	return fmt.Sprintf("budget:%d", budget)
}

// relayAnthropicMaxTokens 是 Anthropic 入站必须携带的输出预算。
// Anthropic messages 协议 max_tokens 必填；检测题（画 SVG 等）需要完整输出，
// 像正常 claude 客户端一样给 32000。其余协议（OpenAI/Gemini 系）不强夹
// max_tokens——调用方（modelverify.Ask.MaxTokens）显式要预算才带。
const relayAnthropicMaxTokens = 32000

// relayInternalUserAgent 是内部合成请求的观测用 UA（只进 metrics 的客户端识别
// 字段，出站 UA 由 relay 的 header 默认值统一覆盖，不影响上游形状）。
const relayInternalUserAgent = "octopus-internal-test/1.0"

// NewRelaySender 绑定被测渠道与模型，准备经 relay 链路发题。
//
// endpoint 语义与 NewProbeSender 一致（openai_chat / openai_responses /
// anthropic_messages / gemini_generate_content / embeddings；空值按 openai_chat，
// custom 视渠道类型处理）。准入检查也保持同款错误口径（密钥三句话、embedding
// 能力位、base url），调用方（model_audit_worker 等）依赖这些错误区分
// 「确定性失败」与「可重试」。
func NewRelaySender(channel dbmodel.Channel, requestModel, endpoint string) (*RelaySender, error) {
	// 用户 2026-11-26 拍板：没保存的渠道不许测。pin 对 ID<=0 本就只能空转，
	// 这里在准入直接说人话，别让请求落进正常路由撞出莫名其妙的 404。
	if channel.ID <= 0 {
		return nil, errors.New("渠道未保存，请先保存再测试")
	}
	if channel.Type == outbound.OutboundTypeSystemOne {
		return nil, fmt.Errorf("决策模型渠道不走 relay 检测，请用渠道里的「测试」")
	}
	endpointName := strings.TrimSpace(endpoint)
	if endpointName == "" {
		endpointName = defaultProbeEndpoint
	}
	if isEmbeddingTestEndpoint(endpointName) {
		if !channel.SupportsCapability(dbmodel.CapabilityEmbeddings) {
			return nil, fmt.Errorf("渠道未声明 embedding 能力，无法校验嵌入端点")
		}
	} else if !outbound.IsChatChannelType(channel.Type) {
		return nil, fmt.Errorf("渠道类型 %d 不支持 relay 检测", channel.Type)
	}
	if strings.TrimSpace(channel.GetBaseUrl()) == "" {
		return nil, fmt.Errorf("渠道没有配置 base url")
	}
	if strings.TrimSpace(requestModel) == "" {
		return nil, fmt.Errorf("未指定上游模型")
	}
	// 密钥可用性预检：与 NewProbeSender 同一套三句话。relay 链路自己会按生产
	// 口径选 key / 冷却，这里只是为了把「配置缺失 / 全在冷却」在发请求前说清楚，
	// 让 model_audit_worker 的重试语义保持不变。
	keys := channel.GetAvailableChannelKeys()
	if channel.DisableCircuitBreaker {
		keys = channel.GetAllEnabledChannelKeys()
	}
	if len(keys) == 0 {
		if channel.DisableCircuitBreaker {
			return nil, fmt.Errorf("渠道没有启用任何密钥")
		}
		if len(channel.GetAllEnabledChannelKeys()) == 0 {
			return nil, fmt.Errorf("渠道没有配置密钥")
		}
		return nil, fmt.Errorf("%w，恢复后会自动重试", ErrProbeKeysCoolingDown)
	}
	inboundType, err := relayInboundFor(endpointName)
	if err != nil {
		return nil, err
	}
	return &RelaySender{
		channel:      channel,
		requestModel: strings.TrimSpace(requestModel),
		endpoint:     endpointName,
		inboundType:  inboundType,
	}, nil
}

// relayInboundFor 把测试端点名映射成 relay 入站协议与合成请求路径。
func relayInboundFor(endpointName string) (inbound.InboundType, error) {
	normalized, err := normalizeEndpoint(endpointName)
	if err != nil {
		return 0, err
	}
	switch normalized.name {
	case "openai_chat", customTestEndpointName:
		return inbound.InboundTypeOpenAIChat, nil
	case "openai_responses":
		return inbound.InboundTypeOpenAIResponse, nil
	case "anthropic_messages":
		return inbound.InboundTypeAnthropic, nil
	case "gemini_generate_content":
		return inbound.InboundTypeGemini, nil
	case embeddingTestEndpointName:
		return inbound.InboundTypeOpenAIEmbedding, nil
	default:
		// systemone / images 等端点在调用侧已被各自的分支接走，到这里说明
		// 出现了新的端点名：拒绝而不是悄悄按 chat 发。
		return 0, fmt.Errorf("测试端点 %s 不支持经 relay 链路发送", endpointName)
	}
}

// relayRequestSpec 是一次合成请求的形状。
type relayRequestSpec struct {
	method string
	path   string
	body   []byte
	// injectedThinkingOff 表示本次请求体确实写入了「关思考」字段（Chat 的
	// reasoning_effort=none / Responses 的 reasoning.effort=none / Anthropic 的
	// thinking.type=disabled）。只有为真，Send 才会在「上游说不认识这个参数」的
	// 400 上把它去掉重发一次。creative 的显式偏好（包括 off）绝不走这个重试。
	injectedThinkingOff bool
}

// buildRelayRequest 按入站协议渲染请求体。stream 一律 false：内部调用方要的是
// 整段回复，relay 出站侧若对该渠道强制流式（Anthropic 场景）会自行聚合成一个
// 完整 JSON 再写给客户端——这正是普通客户端非流式调用的同款行为。
//
// 默认带「关思考」字段；sendWithRelayHandler 在被上游以「不认识该参数」拒收后，
// 会用 buildRelayRequestWithThinkingOff(ask, false) 去掉它们重发一次。
func (s *RelaySender) buildRelayRequest(ask modelverify.Ask) (relayRequestSpec, error) {
	return s.buildRelayRequestWithThinkingOff(ask, true)
}

// buildRelayRequestWithThinkingOff 是 buildRelayRequest 的本体：injectOff=false
// 时一个关思考字段都不写，其余形状（model/messages/预算/stream）与 true 完全一致。
func (s *RelaySender) buildRelayRequestWithThinkingOff(ask modelverify.Ask, injectOff bool) (relayRequestSpec, error) {
	prompt := strings.TrimSpace(ask.Prompt)
	if len(ask.Turns) == 0 && prompt == "" {
		return relayRequestSpec{}, fmt.Errorf("探针题目为空")
	}
	// 入站体一律用调用方给的型号名（model）；判思考形态另算一层「relay 映射之后的
	// 上游型号」（thinkingModel）。relay 拿到本探针的入站体后会按渠道 model_mapping
	// 映射一次（relay.go:568-570 的熔断键与 :2577-2586 的 applyModelMapping 都是
	// `channel.ModelMapping[入站名]`，只认非空命中、不追第二跳），出站整形再按映射后
	// 的型号判族（chat.go:566/589/856 读 request.Model）。所以上游实际收到哪一族只由
	// 映射结果决定：alias→claude-sonnet-4 的渠道若还按别名判 DeepSeek/GLM，就会把关
	// 思考打到 Claude 上。这里用同一张表、同一口径先算一遍（查不到就用原名），只用于
	// **判定**；入站体里的 model 仍是原名，让 relay 自己映射一次。
	model := s.requestModel
	thinkingModel := model
	upstream := s.channel.ModelMapping[model]
	hasMapping := upstream != ""
	if hasMapping {
		thinkingModel = upstream
	}
	var spec relayRequestSpec
	var err error
	var injectedThinkingOff bool
	effort := s.creativeEffort
	effective := "unsupported"
	if effort == "off" {
		effort = "none"
	}
	switch s.inboundType {
	case inbound.InboundTypeOpenAIChat:
		body := map[string]any{"model": model, "stream": false}
		if len(ask.Turns) > 0 {
			// 多轮回放（签名探针）只在 Anthropic 出站渠道上有意义（见 Protocol 的
			// 口径）；OpenAI 入站没有 thinking/signature 的回放通道，退化为拼接
			// 的单轮题目——签名探针不会走到这里（它按 Protocol 过滤渠道）。
			var sb strings.Builder
			for _, turn := range ask.Turns {
				if turn.Content != "" {
					if sb.Len() > 0 {
						sb.WriteString("\n\n")
					}
					sb.WriteString(turn.Content)
				}
			}
			body["messages"] = []any{map[string]any{"role": "user", "content": sb.String()}}
		} else {
			body["messages"] = []any{map[string]any{"role": "user", "content": prompt}}
		}
		if ask.MaxTokens != nil && *ask.MaxTokens > 0 {
			body["max_tokens"] = *ask.MaxTokens
		}
		if effort != "" {
			effective = openaiOutbound.ProjectChatEffort(thinkingModel, s.channel.GetBaseUrl(), effort)
			if effective != "unsupported" {
				body["reasoning_effort"] = effort
			}
		} else if injectOff && (probeChatGLMLeg(model, thinkingModel, hasMapping) || (!ask.Thinking && probeDeepSeekThinkingSwitchModel(thinkingModel))) {
			// leg 1 = 既有 GLM/z.ai 判定，无映射时原样保留（含 zai/glm 与 claude
			// 交叉命名的历史行为，也没有 ask.Thinking 守卫——改它就是回归）；有映射时
			// 先把末段 Claude 与常开思考型号排掉（见 probeChatGLMLeg：别名→
			// zai/claude-sonnet-4 会被 "zai" 前缀写进 none，出站再转成 thinking
			// disabled；zai/deepseek-reasoner 同理）。leg 2 = 新增的
			// DeepSeek v4/flash，带 ask.Thinking 守卫：探针显式要思考时不写 none。
			// 这两族默认开思考：探针不带思考意图时上游自己开，reasoning_content
			// 吃光输出预算、content 采空——检测不是报错而是静默没东西可判。
			//
			// 这里只写调用方意图（ReasoningEffort="none"），出站按模型族分别转换：
			//   - DeepSeek v4/flash：applyReasoningProjection 的 wantOff 分支**两个
			//     字段都发** → thinking:{"type":"disabled"} + reasoning_effort:"none"
			//     （chat.go:605-609）；
			//   - GLM/z.ai：applyGLMThinking 单独转换成 thinking:{"type":"disabled"}
			//     并把 ReasoningEffort 清空（chat.go:855-878）。
			// 入站体不自己塞 thinking，保持 chat 形状与真实客户端一致。只影响检测
			// 链路：真实 relay 请求不经过这个构造器。
			body["reasoning_effort"] = "none"
			injectedThinkingOff = true
		}
		spec = relayRequestSpec{method: http.MethodPost, path: "/v1/chat/completions"}
		spec.body, err = json.Marshal(body)
		if err != nil {
			return spec, err
		}
	case inbound.InboundTypeOpenAIResponse:
		body := map[string]any{"model": model, "stream": false}
		if len(ask.Turns) > 0 {
			input := make([]any, 0, len(ask.Turns))
			for _, turn := range ask.Turns {
				input = append(input, map[string]any{"role": turn.Role, "content": turn.Content})
			}
			body["input"] = input
		} else {
			body["input"] = prompt
		}
		if ask.MaxTokens != nil && *ask.MaxTokens > 0 {
			body["max_output_tokens"] = *ask.MaxTokens
		}
		if effort != "" {
			// Medium detail is a creative output preference independent of relay
			// settings; GPT-5/6 chat-only variants are excluded.
			actual := probeActualModelName(thinkingModel)
			gptFamily := func(prefix string) bool {
				return actual == prefix || strings.HasPrefix(actual, prefix+"-") || strings.HasPrefix(actual, prefix+".")
			}
			if (gptFamily("gpt-5") || gptFamily("gpt-6")) && !strings.Contains(actual, "-chat") {
				body["text"] = map[string]any{"verbosity": "medium"}
			}
			if !openaiOutbound.IsKnownNonReasoningChatModel(thinkingModel) {
				req := &transformermodel.InternalLLMRequest{Model: thinkingModel, ReasoningEffort: effort}
				if s.channel.Type == outbound.OutboundTypeOpenAIResponse && modelTestUsesCodexFingerprint(&s.channel, s.endpoint) {
					relay.NormalizeCodexReasoningEffort(req)
				}
				body["reasoning"] = map[string]any{"effort": req.ReasoningEffort}
				effective = req.ReasoningEffort
				if effective == "none" {
					effective = "off"
				}
			}
		} else if injectOff && !ask.Thinking && probeDisableThinkingModel(thinkingModel) {
			// 同 Chat 分支：非 Claude 的默认开思考型号显式压灭思考意图。
			// 落地看出站协议：
			//   - Responses 同协议出站：原样写成 reasoning.effort，不做 thinking
			//     转换（outbound/openai/response.go:1289-1295）；
			//   - 跨协议到 Chat 出站：按模型族投影，DeepSeek v4/flash 发
			//     thinking:{"type":"disabled"} + reasoning_effort:"none"
			//     （chat.go:605-609），GLM 由 applyGLMThinking 转（:855-878）。
			body["reasoning"] = map[string]any{"effort": "none"}
			injectedThinkingOff = true
		}
		spec = relayRequestSpec{method: http.MethodPost, path: "/v1/responses"}
		spec.body, err = json.Marshal(body)
		if err != nil {
			return spec, err
		}
	case inbound.InboundTypeAnthropic:
		body := map[string]any{
			"model":      model,
			"max_tokens": relayAnthropicMaxTokens,
			"stream":     false,
		}
		if effort != "" {
			effective = pelicanAnthropicThinking(body, thinkingModel, effort)
		} else if ask.Thinking {
			// 真 claude 客户端开思考都带预算；1024 是出站护栏认可的最小值
			// （budget floor），足够签名探针采到 thinking 块。
			body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": 1024}
		} else if injectOff && probeDisableThinkingModel(thinkingModel) {
			// Claude 以外的默认开思考型号（GLM/z.ai、DeepSeek v4/flash）：
			// Anthropic 协议上的「关」就是 thinking:{"type":"disabled"}（不带预算，
			// 否则是非法 enabled）。落地按端点/协议分三种，别一概而论：
			//   - 第三方 Anthropic 兼容中转（同协议）：入站解析只把它存进
			//     AnthropicThinking（inbound/anthropic/messages.go:77-79），出站
			//     rawThinkingPreserved=true 时原样转发**已解码的 thinking**
			//     （authropic/messages.go:459-463），并且 :529-533 的基于 effort 的
			//     关闭分支因 raw 已保留而不进入；
			//   - 官方 api.anthropic.com：该字段被整个移除（官方当前模型对 disabled
			//     报 400，省略即等于不思考，authropic/messages.go:42-53）；
			//   - 跨协议到 Chat 出站：thinking 只停在 AnthropicThinking，disabled
			//     分支不设 ReasoningEffort（inbound/anthropic/messages.go:387-405），
			//     而 Chat 出站不读 AnthropicThinking —— 这条路径**不会**因本次注入
			//     关思考（关思考只在同协议 Anthropic 出站成立）。
			// Claude 型号已在 probeDisableThinkingModel 里排除，行为不变。
			body["thinking"] = map[string]any{"type": "disabled"}
			injectedThinkingOff = true
		}
		messages := make([]any, 0, max(1, len(ask.Turns)))
		if len(ask.Turns) > 0 {
			for _, turn := range ask.Turns {
				messages = append(messages, relayAnthropicTurnMessage(turn))
			}
		} else {
			messages = append(messages, map[string]any{"role": "user", "content": prompt})
		}
		body["messages"] = messages
		spec = relayRequestSpec{method: http.MethodPost, path: "/v1/messages"}
		spec.body, err = json.Marshal(body)
		if err != nil {
			return spec, err
		}
	case inbound.InboundTypeGemini:
		text := prompt
		if len(ask.Turns) > 0 {
			var sb strings.Builder
			for _, turn := range ask.Turns {
				if turn.Content != "" {
					if sb.Len() > 0 {
						sb.WriteString("\n\n")
					}
					sb.WriteString(turn.Content)
				}
			}
			text = sb.String()
		}
		body := map[string]any{
			"contents": []any{map[string]any{
				"role":  "user",
				"parts": []any{map[string]any{"text": text}},
			}},
		}
		if ask.MaxTokens != nil && *ask.MaxTokens > 0 {
			body["generationConfig"] = map[string]any{"maxOutputTokens": *ask.MaxTokens}
		}
		if effort != "" {
			var thinking map[string]any
			thinking, effective = geminiOutbound.ProjectGeminiEffort(thinkingModel, effort)
			if thinking != nil {
				gc, _ := body["generationConfig"].(map[string]any)
				if gc == nil {
					gc = map[string]any{}
				}
				// 嵌套位置与 Gemini API/gemini-cli 一致：generationConfig.thinkingConfig。
				gc["thinkingConfig"] = thinking
				body["generationConfig"] = gc
			}
		}
		spec = relayRequestSpec{
			method: http.MethodPost,
			path:   "/v1beta/models/" + model + ":generateContent",
		}
		spec.body, err = json.Marshal(body)
		if err != nil {
			return spec, err
		}
	case inbound.InboundTypeOpenAIEmbedding:
		body := map[string]any{"model": model, "input": prompt}
		spec = relayRequestSpec{method: http.MethodPost, path: "/v1/embeddings"}
		spec.body, err = json.Marshal(body)
		if err != nil {
			return spec, err
		}
	default:
		return spec, fmt.Errorf("relay 检测不支持入站类型 %d", s.inboundType)
	}
	if effort != "" {
		// Channel overrides are applied after projection and can replace any field.
		if override := s.channel.ParamOverride; override != nil && strings.TrimSpace(*override) != "" {
			effective = ""
		}
		s.lastCreativeEffective.Store(effective)
	}
	spec.injectedThinkingOff = injectedThinkingOff
	return spec, nil
}

// relayAnthropicTurnMessage 把一条回放轮翻成 anthropic 客户端形状的消息：
// assistant 轮的思考（含签名 / redacted）按真实客户端的 content 块序列回放。
func relayAnthropicTurnMessage(turn modelverify.Turn) map[string]any {
	if turn.Role != "assistant" {
		content := turn.Content
		if content == "" {
			content = " "
		}
		return map[string]any{"role": turn.Role, "content": content}
	}
	blocks := make([]any, 0, 2)
	if turn.Thinking != "" || turn.Signature != "" {
		if turn.Redacted {
			data := turn.Signature
			if data == "" {
				data = turn.Thinking
			}
			blocks = append(blocks, map[string]any{"type": "redacted_thinking", "data": data})
		} else {
			blocks = append(blocks, map[string]any{
				"type":      "thinking",
				"thinking":  turn.Thinking,
				"signature": turn.Signature,
			})
		}
	}
	if turn.Content != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": turn.Content})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": " "})
	}
	return map[string]any{"role": "assistant", "content": blocks}
}

// ChannelGateTierWait 是闸门忙后的分档等待时长源：RPM 满才需要等整分钟桶滚动
// （ChannelGateBusyWait），只是并发位满时名额随时可能空出来，按闸门自己的
// Retry-After（1s）短退避。包级变量只为测试能换成短等待；hlwy 与红队共用。
var ChannelGateTierWait = func(channelID, rpmLimit int) time.Duration {
	if rpmLimit > 0 && balancer.ChannelGateCurrentRPM(channelID) >= rpmLimit {
		return ChannelGateBusyWait()
	}
	return time.Second
}

// WaitChannelGateRoom 在本地渠道闸门忙之后按分档时长等待：RPM 满等整分钟桶滚动、
// 只是并发位满按 1s 短退避（与 hlwyGateBusyWait 现行分档完全一致）。返回 false =
// 被取消或 ctx 结束，调用方不要再发；等待结束后也会查一次 canceled，取消就别发。
func WaitChannelGateRoom(ctx context.Context, channelID, rpmLimit int, canceled func() bool) bool {
	return waitChannelGateRoom(ctx, ChannelGateTierWait(channelID, rpmLimit), canceled)
}

// WaitChannelGateRoomFor 是等待循环本体：等待时长由调用方按档算好传入
// （hlwy 的分档变量 hlwyGateBusyWait 从这里注入）。每 200ms 一小步，逐步查
// canceled 与 ctx，取消/到点分别返回 false/true；等待结束时最后查一次 canceled。
func WaitChannelGateRoomFor(ctx context.Context, wait time.Duration, canceled func() bool) bool {
	return waitChannelGateRoom(ctx, wait, canceled)
}

func waitChannelGateRoom(ctx context.Context, wait time.Duration, canceled func() bool) bool {
	if canceled == nil {
		canceled = func() bool { return false }
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if canceled() {
			return false
		}
		step := 200 * time.Millisecond
		if remaining := time.Until(deadline); remaining < step {
			step = remaining
		}
		timer := time.NewTimer(step)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return !canceled() && (ctx == nil || ctx.Err() == nil)
}

// Send 经 relay 链路发一次题，返回 (HTTP 状态码, 最终内部响应, 错误)。
//
// 成功判定：relay 把最终内部响应回写在 gin context 上（relay.InternalTestResponse），
// 且合成响应的状态码是 2xx。失败时错误带状态码（modelverify.UpstreamStatusError），
// 便于判定层区分「上游明确拒收」与「没跑成」。
//
// 关思考降级（腾讯 relay_audit.py 口径「带关推理参数，遇 400 去掉重试一次」）：
// 见 sendWithRelayHandler。
func (s *RelaySender) Send(ctx context.Context, ask modelverify.Ask) (int, *transformermodel.InternalLLMResponse, error) {
	return s.sendWithRelayHandler(ctx, ask, func(c *gin.Context) *transformermodel.InternalLLMResponse {
		relay.HandlerForChannelTest(s.inboundType, c, s.channel)
		return relay.InternalTestResponse(c)
	})
}

// sendWithRelayHandler 是 Send 的本体：handle 决定这一跳怎么送进 relay 链路并把
// 最终内部响应交回来（生产是 HandlerForChannelTest + InternalTestResponse，测试
// 可换成记录请求体的假处理器）。
//
// 只在这一种情况下重发：本次确实注入了关思考字段（spec.injectedThinkingOff）、
// 上游状态码恰为 400、且响应体文案在说这几个参数不认识（thinkingOffRejected）——
// 此时去掉注入重发**一次**，以第二次结果为准。判据取响应体而非管理端明细：拒参时
// 上游原话通常原样出现在 4xx 体里；文案被打码到没有关键词就宁可不重试，别凭猜测
// 多发一次请求。是否降级过记在 lastThinkingOffRejected 上（LastThinkingOffRejected），
// 每次 Send 都会重算（没重试即复位为 false）。每次尝试都新建请求与 recorder，
// 上下文/身份与单发时一模一样；只重试一次，其他情况（无关 400、422/429/5xx、
// 本来就没注入的 Claude 型号等）一律不重试。
func (s *RelaySender) sendWithRelayHandler(ctx context.Context, ask modelverify.Ask, handle func(*gin.Context) *transformermodel.InternalLLMResponse) (int, *transformermodel.InternalLLMResponse, error) {
	rejected := false
	defer func() { s.lastThinkingOffRejected.Store(rejected) }()
	for injectOff := true; ; injectOff = false {
		spec, err := s.buildRelayRequestWithThinkingOff(ask, injectOff)
		if err != nil {
			return 0, nil, err
		}
		recorder := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(recorder)
		httpReq := httptest.NewRequest(spec.method, spec.path, bytes.NewReader(spec.body))
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("User-Agent", relayInternalUserAgent)
		reqCtx := ctx
		if s.inboundType == inbound.InboundTypeGemini {
			// gemini 入站的 model/stream 来自 URL 动作而非请求体（与 handlers/gemini.go
			// 同一口径），必须在请求上下文里带过去。
			reqCtx = geminiInbound.WithRequestOptions(ctx, s.requestModel, false)
		}
		httpReq = httpReq.WithContext(reqCtx)
		ginCtx.Request = httpReq

		// 身份全零值：没有任何 API Key/用户。统计与 last_used 的 op 层函数对零 id
		// 本来就是空操作；user_role 给 admin 只是让身份语义自洽（测试入口在 relay
		// 里已整段跳过提示词注入，与角色无关）。
		if s.suppressRelayLog {
			relay.MarkSuppressInternalTestRelayLog(ginCtx)
		}
		ginCtx.Set("api_key_id", 0)
		ginCtx.Set("user_id", 0)
		ginCtx.Set("user_role", string(dbmodel.UserRoleAdmin))
		ginCtx.Set("request_ip", "127.0.0.1")
		ginCtx.Set("supported_models", "")

		parsed := handle(ginCtx)

		status := recorder.Code
		body := recorder.Body.Bytes()
		if injectOff && spec.injectedThinkingOff && status == http.StatusBadRequest && thinkingOffRejected(relayErrorMessage(body)) {
			// 上游不认关思考参数：去掉注入重发一次，以第二次结果为准。
			rejected = true
			continue
		}
		if status >= 400 || parsed == nil {
			// 管理端明细优先：relay 写给客户端的响应体是 clientSafeUpstreamMessage
			// 打码后的通用文案，管理员看不出上游为什么拒；测试入口把 auditErrorMessage
			// 口径的原话（含 "upstream said: …"）回写在 gin context 里（Hark 11:48）。
			message := relay.InternalTestError(ginCtx)
			if message == "" {
				message = relayErrorMessage(body)
			}
			if message == "" {
				message = fmt.Sprintf("relay 转发失败（HTTP %d）", status)
			}
			// 本地渠道闸门终态（relay.go channelRateLimitedCode，一次都没发到上游）
			// 必须与上游 429 分开归因：这是「渠道此刻满」，等名额空了再发即可，
			// 不是上游拒收。判定靠响应体里我们自己的错误码——上游 429 的转发体
			// 不会带这个字面量。
			if status == http.StatusTooManyRequests && bytes.Contains(body, []byte("channel_rate_limited")) {
				return status, nil, &modelverify.UpstreamStatusError{Status: status, Err: ErrChannelGateBusy}
			}
			return status, nil, &modelverify.UpstreamStatusError{Status: status, Err: errors.New(message)}
		}
		return status, parsed, nil
	}
}

// thinkingOffRejected 判定上游 400 文案是不是在拒绝「关思考」参数（小写后含
// reasoning / thinking / effort 之一即算；reasoning_effort 已由 reasoning 覆盖）。
// 泛化拒参措辞（unsupported / unknown parameter / unrecognized）本身不算：它们只有
// 和上面几个参数名同时出现才算，而那时参数名已经先命中。文案为空（被打码）或语义
// 无关（invalid model、余额不足 …）都不重试——凭猜测重发会把一次真实失败写成两次
// 无谓请求。
func thinkingOffRejected(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "reasoning") ||
		strings.Contains(message, "thinking") ||
		strings.Contains(message, "effort")
}

// relayErrorMessage 从 relay 写给客户端的错误响应体里取人话错误（OpenAI / Anthropic /
// Gemini 三种错误形状都试一遍），失败回落空串。
func relayErrorMessage(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var generic map[string]json.RawMessage
	if err := json.Unmarshal(body, &generic); err != nil {
		return ""
	}
	readString := func(raw json.RawMessage) string {
		if len(raw) == 0 {
			return ""
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return ""
		}
		return s
	}
	if msg := readString(generic["message"]); msg != "" {
		return msg
	}
	for _, key := range []string{"error", "err"} {
		raw, ok := generic[key]
		if !ok {
			continue
		}
		// {"error": "plain"} 或 {"error": {"message": "..."}}
		if s := readString(raw); s != "" {
			return s
		}
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(raw, &nested); err == nil {
			if s := readString(nested["message"]); s != "" {
				return s
			}
		}
	}
	return ""
}

// Ask 实现 modelverify.Sender：发一条题，返回归一后的响应。
//
// 信封字段从 relay 回写的最终内部响应里取（与 ProbeSender 的口径对齐但来源不同：
// 那边从探针自己的解析取，这边从 relay 的聚合结果取）。HeaderFamilies 拿不到
// （那是出站响应头的观测，只在探针链路里有）——依赖它的探针继续用 ProbeSender
// （断路器/红队路径，不在本次切换范围）。
func (s *RelaySender) Ask(ctx context.Context, ask modelverify.Ask) (modelverify.Response, error) {
	_, parsed, err := s.Send(ctx, ask)
	if err != nil {
		return modelverify.Response{}, err
	}
	resp := ProbeResponseFrom(parsed)
	resp.DeclaredModel = strings.TrimSpace(parsed.UpstreamDeclaredModel)
	if resp.DeclaredModel == "" {
		resp.DeclaredModel = strings.TrimSpace(parsed.Model)
	}
	if s.channel.Type == outbound.OutboundTypeAnthropic {
		resp.ResponseID = strings.TrimSpace(parsed.ID)
		resp.FirstToolCallID = probeFirstNonEmptyToolCallID(parsed)
		resp.SignatureClaudeHash = strings.HasPrefix(resp.Signature, "claude#")
	}
	return resp, nil
}

// Protocol 与 ProbeSender 同口径：渠道出站协议 id，决定 think-effort 的观测单位。
func (s *RelaySender) Protocol() string {
	return probeProtocolOf(s.channel.Type)
}

// InjectedFamilies 与 ProbeSender 同口径：伪装身份注入的家族，供复述系统提示词
// 探针扣除注入文字。relay 链路的 cloak / 协议身份与探针出站同一套配置。
func (s *RelaySender) InjectedFamilies() []string {
	if !shouldApplyChannelCloak(s.channel.Cloak) {
		return nil
	}
	families := make([]string, 0, 2)
	add := func(family string) {
		for _, existing := range families {
			if existing == family {
				return
			}
		}
		families = append(families, family)
	}
	switch s.channel.Type {
	case outbound.OutboundTypeAnthropic:
		add("anthropic")
	case outbound.OutboundTypeOpenAIResponse:
		add("openai")
	}
	switch strings.ToLower(strings.TrimSpace(s.channel.Cloak.Shape)) {
	case "claude":
		add("anthropic")
	case "codex":
		add("openai")
	}
	if len(families) == 0 {
		return nil
	}
	return families
}

// RelaySenderRequestModel 暴露发送器绑定的模型名（调试/测试用）。
func (s *RelaySender) RelaySenderRequestModel() string {
	return s.requestModel
}
