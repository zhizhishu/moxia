package op

import (
	"fmt"
	"math"
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/utils/tokenizer"
)

// 日志被动探针：在**已有业务日志**上做零上游请求的硬事实校验。
//
// 设计边界（与既有被动观察一致，不放松）：
//   - 不新增任何上游请求，不读整段正文之外的东西，不复制业务正文进结论；
//   - 只产出"对不上的地方"，不产出"这是正品"；没有 verification/passed 枚举；
//   - 账算得平不等于模型真，只是"这一条没有可指出的矛盾"。
//
// 为什么这些检查值得做（参考项目读码结论）：
//   中转最常见的两类问题是"多收钱"和"换后端"。前者几乎总会在 token 三个数字上
//   留下加减法级别的痕迹；后者会在分词器口径上留下跨厂商的系统性偏差。
//   两者都不需要给上游发任何试探请求——用已经流过的流量就能算。

// probeTokenizerResidual 用本地分词器复算输入 token，与上游自报值比较。
//
// 这是本次新增里最有分量的一条。真实的 Claude 用的是自家分词器，与 OpenAI 的
// o200k 口径差异很大；一个声称 Claude 的中转如果背后是 OpenAI 系模型（或干脆
// 按 OpenAI 口径计费），残差会稳定地偏出合理范围。
//
// 必须小心的两件事：
//  1. CountTokens 出错时**静默返回 0**。所以这里把 0 当作"没算出来"而不是
//     "上游是 0 个 token"，否则会把工具失败当成模型造假。
//  2. 请求体里只取"用户可见的文本"来算，不拿整个 JSON 去算——JSON 的引号、
//     转义、字段名都不该计入模型真正看到的 token。
func probeTokenizerResidual(in RelayProbeInput) (model.RelayProbeFinding, bool) {
	// 同源门槛：token 数字必须是上游自报的。本地估算的数字本来就是我们用同一个
	// 分词器数出来的，再复算比对等于自己核对自己，结论无意义——整条跳过。
	if in.UsageSource != "" && in.UsageSource != model.RelayLogUsageSourceUpstream {
		return model.RelayProbeFinding{}, false
	}
	// 分母必须用**折叠后的输入总量**：Anthropic 独占口径下 InputTokens 只是
	// 非缓存部分（12），缓存命中 40000 才是大头。拿独占值当分母，每一条带
	// prompt cache 的 Anthropic 请求都会报出 +300000% 的假残差。
	upstream := in.CacheFoldedInputTokens
	if upstream <= 0 {
		upstream = in.InputTokens
	}
	if upstream < model.ProbeTokenizerMinTokens {
		return model.RelayProbeFinding{}, false
	}
	text, meta := requestBillableText(in.RequestContent)
	// 含图片/音频/文件部件：这些部件占多少 token 无法从存储正文恢复（日志只留了
	// 占位符），不可计算且无界的量不猜——整条跳过，不用低置信度硬报。
	if meta.hasMedia {
		return model.RelayProbeFinding{}, false
	}
	if strings.TrimSpace(text) == "" {
		return model.RelayProbeFinding{}, false
	}
	local := tokenizer.CountTokens(text, in.RequestedModel)
	// 0 在 CountTokens 里是"算失败"，不是"零个 token"——绝不能当有效测量。
	if local <= 0 {
		return model.RelayProbeFinding{}, false
	}
	diff := float64(local-upstream) / float64(upstream)
	if math.Abs(diff) <= model.ProbeTokenizerResidualTolerance {
		return model.RelayProbeFinding{}, false
	}
	// 置信度：数进去的 tools/tool_calls/重放推理，服务商注入自家模板时的包装开销
	// 不可计算但有界（每条工具调用约 10–20 token）；本地分词器与请求模型不同族
	// 同理（CountTokens 目前恒为 o200k 口径）。两者都是有界干扰 → medium。
	confidence := model.RelayProbeConfidenceHigh
	var factors []string
	if meta.hasTools {
		factors = append(factors, "upstream_templated_tools")
	}
	if meta.toolArgsCounted {
		factors = append(factors, "tool_arguments_counted")
	}
	if meta.reasoningCounted {
		factors = append(factors, "replayed_reasoning")
	}
	if !isO200kFamilyModel(in.RequestedModel) {
		factors = append(factors, "tokenizer_family_mismatch")
	}
	if len(factors) > 0 {
		confidence = model.RelayProbeConfidenceMedium
	}
	evidence := map[string]any{
		"upstream_input_folded": upstream,
		"upstream_input_raw":    in.InputTokens,
		"local_recount":         local,
		"relative_diff":         math.Round(diff*1000) / 1000,
		"tolerance":             model.ProbeTokenizerResidualTolerance,
		"min_tokens":            model.ProbeTokenizerMinTokens,
		"counted_parts":         meta.countedParts,
	}
	if len(factors) > 0 {
		evidence["confidence_factors"] = factors
	}
	return model.RelayProbeFinding{
		Code:       model.ProbeCodeTokenizerResidual,
		Severity:   model.RelayProbeSeverityMedium,
		Confidence: confidence,
		Title: fmt.Sprintf("上游报的输入是 %d 个 token，但用标准分词器复算同样的文字只有 %d 个（差 %+.0f%%）。"+
			"偏差这么大说明背后用的很可能不是这个模型该有的分词器——不同厂商的分词口径差异恰好就在这个量级",
			upstream, local, diff*100),
		Evidence: evidence,
	}, true
}

// isO200kFamilyModel 粗判模型是否 OpenAI o200k 口径家族。本地分词器目前只有
// o200k 一种（见 internal/utils/tokenizer），非同族模型的复算自带系统性偏差，
// 置信度降一档而不是当成铁证。
func isO200kFamilyModel(name string) bool {
	lower := strings.ToLower(name)
	for _, marker := range []string{"gpt", "o1", "o3", "o4", "codex"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
