package op

import (
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify/numberdist"
)

// hlwy 采样过程中的停止原因。名字会进报告并随库保存，因此是稳定的对外字符串。
const (
	// HlwyStopPromptMismatch 实际发出去的题目与我们预期的不一样。
	HlwyStopPromptMismatch = "prompt_mismatch"
	// HlwyStopProtocolMismatch 同一轮里观测到的出站协议变了。
	HlwyStopProtocolMismatch = "protocol_mismatch"
	// HlwyStopConditionsChanged 同一轮里观测到的采样参数变了。
	HlwyStopConditionsChanged = "conditions_changed"
	// HlwyStopRequestRejected 上游明确拒收这个请求（非 429 的其余 4xx）。
	//
	// 与 http_<status> 共用一条路径，只是不给未知的 4xx 转一个看起来像
	// 已知原因的状态码（比如配置错导致的 405 不是「上游限流」）。
	HlwyStopRequestRejected = "request_rejected"
	// HlwyStopCompareFailed 按冻结快照算分失败（库里数据坏了）。
	HlwyStopCompareFailed = "compare_failed"
)

// hlwyInvalidatingStopReasons 是让整轮证据失去可比性的停止原因。
//
// 一旦出现，即使样本够、即使基准侧条件未知，也不给分：这几类原因的意思是
// 「这一轮的数字不是同一个实验的产物」，拿它们去算相似度是在给随机分布排名。
// 判定只依赖报告里已有的 stop_reason，所以崩溃后重算得出同样结论。
var hlwyInvalidatingStopReasons = map[string]struct{}{
	HlwyStopPromptMismatch:    {},
	HlwyStopProtocolMismatch:  {},
	HlwyStopConditionsChanged: {},
	HlwyStopCompareFailed:     {},
}

// hlwyInvalidatesEvidence 判断这个停止原因是否让证据不可比。
func hlwyInvalidatesEvidence(stopReason string) bool {
	_, ok := hlwyInvalidatingStopReasons[strings.TrimSpace(stopReason)]
	return ok
}

// HlwyNotScorableReason 给出「样本够但不给分」时的原因码。
//
// 这时 numberdist 不会给原因（从它的角度看分布是能算的），但报告层要求不可评分
// 必须说明原因，而且理由必须与 insufficient_samples 分开：前者再采样也没用。
func HlwyNotScorableReason(comparability string) string {
	if comparability == model.HlwyComparabilityIncompatible {
		return model.HlwyReasonIncompatibleProtocol
	}
	return "not_scorable"
}

// HlwyUnknownConditions 是「什么都还没观测到」的条件快照。
//
// 三态字段必须是 unknown 而不是空串：空串过不了 ValidateHlwyConditions，而且
// 「没观测到」与「没有这个字段」是两件不同的事，混在一起就解释不了可比性。
// 协议与三个标记由我们自己决定（不从响应里猜），其余如实记进 unknown_fields。
//
// 题目哈希也属于「观测才知道」的那一组：这里不能填上我们自己的哈希——那是
// 「我打算发什么」，不是「实际发出去的是什么」，混为一谈会让一份从没观测过
// 题目的报告声称自己确认过题目。
func HlwyUnknownConditions(protocol string) numberdist.Conditions {
	return numberdist.Conditions{
		Protocol:         strings.TrimSpace(protocol),
		ProtocolID:       numberdist.ProtocolID,
		ParserVersion:    numberdist.ParserVersion,
		TransportProfile: numberdist.TransportProfile,
		TemperatureState: numberdist.StateUnknown,
		TopPState:        numberdist.StateUnknown,
		Completeness:     "unknown",
		UnknownFields: []string{
			"prompt", "temperature", "top_p", "stream", "max_tokens",
			"thinking", "reasoning_effort", "system", "tools",
		},
	}
}

// HlwyMergeConditions 把一次真实观测并进报告的条件快照。
//
// 三条纪律：
//   - 我们自己的标记（协议号/解析版本/传输形态）一律以本轮的为准，观测不能改写；
//   - 本次观测到的值优先；本次没观测到但之前确认过的，保留旧值**并把这个字段
//     标回未知**：一个字段只有在每一次采样都确认过时，整批才配称已知；
//   - unknown_fields 取并集（本次已确认的字段从中剔除）：错误的“一致”比诚实
//     的“未知”危险得多。
func HlwyMergeConditions(base, observed numberdist.Conditions) numberdist.Conditions {
	unknown := make([]string, 0, 12)
	seen := make(map[string]struct{}, 12)
	addUnknown := func(field string) {
		field = strings.TrimSpace(field)
		if field == "" {
			return
		}
		if _, dup := seen[field]; dup {
			return
		}
		seen[field] = struct{}{}
		unknown = append(unknown, field)
	}
	// 本次真正观测到的字段：它们从「未知」名单里剔除。
	confirmed := make(map[string]struct{}, 9)
	confirm := func(field string, ok bool) {
		if ok {
			confirmed[field] = struct{}{}
		}
	}
	confirm("prompt", hlwyKnownString(observed.PromptSHA256))
	confirm("temperature", observed.TemperatureState == numberdist.StateValue)
	confirm("top_p", observed.TopPState == numberdist.StateValue)
	confirm("stream", observed.Stream != nil)
	confirm("max_tokens", observed.MaxTokens != nil || hlwyKnownString(observed.MaxTokenField))
	confirm("thinking", hlwyKnownString(observed.Thinking))
	confirm("reasoning_effort", hlwyKnownString(observed.ReasoningEffort))
	confirm("system", observed.SystemInjected != nil)
	confirm("tools", observed.ToolsInjected != nil)

	keep := func(field string) {
		if _, ok := confirmed[field]; ok {
			return
		}
		addUnknown(field)
	}
	keepString := func(field, obs, baseV string) string {
		if hlwyKnownString(obs) {
			return obs
		}
		if hlwyKnownString(baseV) {
			keep(field)
			return baseV
		}
		return obs
	}
	keepFloat := func(field, state string, v *float64, baseState string, baseV *float64) (string, *float64) {
		if state == numberdist.StateValue {
			return state, v
		}
		if baseState == numberdist.StateValue {
			keep(field)
			return baseState, baseV
		}
		return state, v
	}
	keepBool := func(field string, obs, baseV *bool) *bool {
		if obs != nil {
			return obs
		}
		if baseV != nil {
			keep(field)
			return baseV
		}
		return nil
	}

	out := observed
	out.Protocol = base.Protocol
	out.ProtocolID = base.ProtocolID
	out.ParserVersion = base.ParserVersion
	out.TransportProfile = base.TransportProfile
	out.PromptSHA256 = keepString("prompt", observed.PromptSHA256, base.PromptSHA256)
	out.TemperatureState, out.Temperature = keepFloat("temperature", observed.TemperatureState,
		observed.Temperature, base.TemperatureState, base.Temperature)
	out.TopPState, out.TopP = keepFloat("top_p", observed.TopPState, observed.TopP,
		base.TopPState, base.TopP)
	out.Stream = keepBool("stream", observed.Stream, base.Stream)
	out.MaxTokens = observed.MaxTokens
	if out.MaxTokens == nil && base.MaxTokens != nil {
		keep("max_tokens")
		out.MaxTokens = base.MaxTokens
	}
	out.MaxTokenField = keepString("max_tokens", observed.MaxTokenField, base.MaxTokenField)
	out.Thinking = keepString("thinking", observed.Thinking, base.Thinking)
	out.ReasoningEffort = keepString("reasoning_effort", observed.ReasoningEffort, base.ReasoningEffort)
	out.SystemInjected = keepBool("system", observed.SystemInjected, base.SystemInjected)
	out.ToolsInjected = keepBool("tools", observed.ToolsInjected, base.ToolsInjected)

	for _, list := range [][]string{base.UnknownFields, observed.UnknownFields} {
		for _, f := range list {
			if _, ok := confirmed[strings.TrimSpace(f)]; ok {
				continue
			}
			addUnknown(f)
		}
	}
	out.UnknownFields = unknown
	switch {
	case len(unknown) == 0:
		out.Completeness = "complete"
	case base.Completeness == "unknown" && len(confirmed) == 0:
		out.Completeness = "unknown"
	default:
		out.Completeness = "partial"
	}
	return out
}

// HlwyPromptMismatch 判断观测到的题目哈希是否与我们发出的题目不符。
//
// 空哈希（拿不到请求体、或请求被改写后无法定位唯一用户消息）表示观测不到，
// 不算不符；“unknown”字样同理。只有观测到一个不同的哈希才算——那是硬证据：
// 这一轮发出去的不是我们以为的那道题，后面的数字与基准无关了。
func HlwyPromptMismatch(expected string, observed numberdist.Conditions) bool {
	got := strings.TrimSpace(observed.PromptSHA256)
	if !hlwyKnownString(got) {
		return false
	}
	return !strings.EqualFold(got, strings.TrimSpace(expected))
}

// HlwyConditionsDrift 判断同一轮里后一次观测是否已经偏离前一次。
//
// 只比对**两边都已知**的字段：未知不是变化，把未知当变化会让每一次观测都变成
// 异常。返回空串表示没漂移，否则返回原因码（直接当 stop_reason 用）。
func HlwyConditionsDrift(prev, next numberdist.Conditions) string {
	if s := hlwyFloatDrift("temperature", prev.TemperatureState, prev.Temperature,
		next.TemperatureState, next.Temperature); s != "" {
		return s
	}
	if s := hlwyFloatDrift("top_p", prev.TopPState, prev.TopP,
		next.TopPState, next.TopP); s != "" {
		return s
	}
	if prev.Stream != nil && next.Stream != nil && *prev.Stream != *next.Stream {
		return "stream_changed"
	}
	if prev.MaxTokens != nil && next.MaxTokens != nil && *prev.MaxTokens != *next.MaxTokens {
		return "max_tokens_changed"
	}
	if prev.MaxTokenField != "" && next.MaxTokenField != "" &&
		prev.MaxTokenField != next.MaxTokenField {
		return "max_tokens_changed"
	}
	if hlwyKnownString(prev.Thinking) && hlwyKnownString(next.Thinking) &&
		!strings.EqualFold(prev.Thinking, next.Thinking) {
		return "thinking_changed"
	}
	if hlwyKnownString(prev.ReasoningEffort) && hlwyKnownString(next.ReasoningEffort) &&
		!strings.EqualFold(prev.ReasoningEffort, next.ReasoningEffort) {
		return "reasoning_effort_changed"
	}
	if prev.SystemInjected != nil && next.SystemInjected != nil &&
		*prev.SystemInjected != *next.SystemInjected {
		return "system_changed"
	}
	if prev.ToolsInjected != nil && next.ToolsInjected != nil &&
		*prev.ToolsInjected != *next.ToolsInjected {
		return "tools_changed"
	}
	if hlwyKnownString(prev.Protocol) && hlwyKnownString(next.Protocol) &&
		!strings.EqualFold(prev.Protocol, next.Protocol) {
		return HlwyStopProtocolMismatch
	}
	return ""
}

// hlwyFloatDrift 比对两个三态浮点字段，返回 "<name>_changed" 或空串。
func hlwyFloatDrift(name, prevState string, prev *float64, nextState string, next *float64) string {
	if prevState != numberdist.StateValue || nextState != numberdist.StateValue {
		return ""
	}
	if prev == nil || next == nil {
		return ""
	}
	if *prev == *next {
		return ""
	}
	return name + "_changed"
}

// hlwyKnownString 判断一个字符串字段是否真的观测到过值。
// “unknown”与空串同义，都是「没观测到」。
func hlwyKnownString(v string) bool {
	t := strings.TrimSpace(v)
	return t != "" && !strings.EqualFold(t, numberdist.StateUnknown)
}
