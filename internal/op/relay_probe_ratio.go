package op

import (
	"fmt"
	"math"
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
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

// probeCharTokenRatio 用"正文字符数 / 输出 token 数"反推分词是否合理。
//
// 人类可读文本大约每 token 2–5 个字符；低于下界说明 token 被灌水，
// 高于上界说明输出被截断但计数没跟着减。
func probeCharTokenRatio(in RelayProbeInput) ([]model.RelayProbeFinding, bool) {
	// 分子与分母必须同源：output_tokens 实际由「可见正文 + 工具调用参数 + 不可见推理」
	// 三部分组成，只数正文会把一切带工具调用的回复报成"token 灌水"（生产误报实证：
	// 13 字正文 + 一条 bash 命令 = 120 token，比值 0.11 触发假警）。
	// 默认分子把所有可见文字（含推理文字）都算进来——那是原行为，没要思考、也没有
	// 明细时一字不改。只有分母口径已知时才用 meta.reasoningChars 把推理文字从分子里
	// 剔掉：能扣推理 token 时两边一起扣；已知并列口径（Gemini）时分母本来就不含思考，
	// 只剔分子的思考字符、分母不动。
	text, meta := replyBillableText(in.ResponseContent)
	chars := len([]rune(text))
	if strings.TrimSpace(text) == "" {
		// 纯空白不是可见文本：和空正文同样处理（别拿一个空格去算比值）。
		chars = 0
	}
	askedThinking := requestHasReasoningEffort(in.RequestContent)
	usage, usageOK := parseReplyUsageNumbers(in.ResponseContent)
	reasoningTokens, hasReasoningDetail := 0, false
	if usageOK {
		if v := usage.detailField("reasoning_tokens"); v != nil {
			reasoningTokens, hasReasoningDetail = *v, true
		}
	}

	// 规则②：请求明确要了思考、报文却又**没有** reasoning_tokens（缺这一项，不是显式 0）
	// → 在**任何**比值判断之前跳过，只留中性说明。这一条必须在输出总量判定之前，
	// 所以即使 output_tokens 是 0，也还是会留下"本项未评估"。
	if askedThinking && !hasReasoningDetail {
		return []model.RelayProbeFinding{
			ratioUnavailableNote(chars, in.OutputTokens, 0, ratioSkipDetailMissing),
		}, false
	}

	if in.OutputTokens <= 0 {
		return nil, false
	}

	if chars == 0 {
		// 没有可数正文（空正文 / 纯空白）：比值无从谈起。只有**真的**有推理明细或推理
		// 文字时才留说明；空的 thinking 块不算推理产出，保持原来的无结论行为。
		if hasReasoningDetail || meta.reasoningChars > 0 {
			return []model.RelayProbeFinding{
				ratioUnavailableNote(chars, in.OutputTokens, reasoningTokens, ratioSkipNoVisibleText),
			}, false
		}
		return nil, false
	}

	// 可扣判据只看**明细出现在哪个字段**，不用 total 做任何推断：OpenAI chat 的
	// completion_tokens 与 Responses 的 output_tokens 都把 reasoning 算在里面（各自
	// 的 details 就是这个数的拆分），所以两个字段里的 reasoning_tokens 都可扣。
	// 已知并列口径除外：Gemini 的 thoughtsTokenCount 归一化后也落在
	// completion_tokens_details 里，在 op 这一层与 OpenAI 形状不可分辨，口径只能由
	// 调用方用 ReasoningTokensSeparate 明确告知；那种 completion 本来就不含思考，
	// 再扣一次 token 会把可见输出扣成负数。
	subtractable := hasReasoningDetail && reasoningTokens > 0 && !in.ReasoningTokensSeparate

	if subtractable && reasoningTokens >= in.OutputTokens {
		// 明细扣完没有可见输出：这才是"扣不出来"，不是"没报"。
		return []model.RelayProbeFinding{
			ratioUnavailableNote(chars, in.OutputTokens, reasoningTokens, ratioSkipDetailUnusable),
		}, false
	}

	// 规则①：分子跟着分母的口径走，两边同源再比。
	//   - 能扣（inclusive 口径）：推理 token 从分母扣，推理文字从分子扣；
	//   - 已知并列（separate，Gemini）：分母（completion/candidates）本来就只有可见
	//     输出，所以**只把计进分子的思考字符剔掉，分母一分不动**——这不是"扣思考
	//     token"，扣了就把可见输出扣成负数；
	//   - 其它（口径未知 / 显式 reasoning_tokens=0）：原行为，思考文字照旧计入分子，
	//     分母也不动。
	numerator, denominator, excludedChars := chars, in.OutputTokens, 0
	if subtractable {
		denominator -= reasoningTokens
		excludedChars = meta.reasoningChars
	} else if in.ReasoningTokensSeparate && meta.reasoningChars > 0 {
		excludedChars = meta.reasoningChars
	}
	if excludedChars > 0 {
		numerator = chars - excludedChars
		if numerator < 0 {
			numerator = 0
		}
	}
	if numerator == 0 {
		// 正文字数全在思考文字里、剔完没字：真实原因是"没有可数正文"，不是"明细扣不出来"。
		return []model.RelayProbeFinding{
			ratioUnavailableNote(chars, in.OutputTokens, reasoningTokens, ratioSkipNoVisibleText),
		}, false
	}
	ratio := float64(numerator) / float64(denominator)
	if ratio >= model.ProbeCharTokenMin && ratio <= model.ProbeCharTokenMax {
		// 原逻辑：区间内不出结论、也不写 Checked。只有本片新增的"扣减后才能核"这一路
		// 才把结论记进 Checked（Hark 要求的 850-800=50、1.44 那例）。
		return nil, subtractable
	}
	// 规则③：只有**口径未知**时才保留原方向感知（正文里的推理文字会压低比值，低位
	// 不可判）。两种“口径已知”都不许静默跳过：
	//   - 有明细（含显式 reasoning_tokens:0）：分母构成已知，低位照常判；
	//   - 已知并列口径（ReasoningTokensSeparate）：思考文字**已经从分子剔掉了**
	//     （见上面的 excludedChars 分支），分母本来就不含思考，两端口径同源。
	//     分子里再没有能压低比值的思考文字，低位就是真低位——即便报文里根本
	//     没有 reasoning_tokens 字段也一样：口径是调用方给的协议事实，不靠明细
	//     字段存在与否来推断。否则“上游漏报明细”正好成了把灌水藏起来的挡箭牌。
	if !hasReasoningDetail && !in.ReasoningTokensSeparate && ratio < model.ProbeCharTokenMin && meta.hasReasoning {
		return nil, false
	}
	return []model.RelayProbeFinding{
		buildCharTokenRatioFinding(numerator, denominator, in.OutputTokens, reasoningTokens, excludedChars, ratio, meta),
	}, true
}

// 跳过比值核对的三种真实原因。说明文案必须与原因一致，不能把“没有可数正文”
// 写成“思考明细扣不出来”，也不能把“明细扣完没了”写成“上游没报明细”。
const (
	ratioSkipNoVisibleText  = "no_visible_text"
	ratioSkipDetailMissing  = "reasoning_detail_missing"
	ratioSkipDetailUnusable = "reasoning_detail_not_subtractable"
)

// ratioUnavailableNote 是"用量对比不评估"的中性说明：不是告警、不是命中、
// 也不写 Checked。它是卡片上唯一告诉用户"这项没查、为什么没查"的地方。
func ratioUnavailableNote(chars, outputTokens, reasoningTokens int, reason string) model.RelayProbeFinding {
	ratio := 0.0
	if outputTokens > 0 {
		ratio = float64(chars) / float64(outputTokens)
	}
	lead := "没有可数正文，用量对比不评估"
	why := "这条回复没有可数正文，比值无从谈起"
	switch reason {
	case ratioSkipDetailMissing:
		lead = "上游未给思考明细，用量对比不评估"
		why = "请求要了思考，但报文里没有 reasoning_tokens"
	case ratioSkipDetailUnusable:
		lead = "思考明细扣不出可见 token，用量对比不评估"
		why = fmt.Sprintf("上游报了 %d 个思考 token，扣完没有可见输出", reasoningTokens)
	}
	return model.RelayProbeFinding{
		Code:     probeCodeCharTokenRatioUnavailable,
		Severity: relayProbeSeverityInfo,
		Title: fmt.Sprintf("%s：这条回复可数文本 %d 个字符、%d 个输出 token"+
			"（每个 token %.2f 个字，合理区间 %.1f–%.0f）。%s——本项未得出结论",
			lead, chars, outputTokens, ratio, model.ProbeCharTokenMin, model.ProbeCharTokenMax, why),
		Evidence: map[string]any{
			"chars":         chars,
			"output_tokens": outputTokens,
			"ratio":         math.Round(ratio*100) / 100,
			"min":           model.ProbeCharTokenMin,
			"max":           model.ProbeCharTokenMax,
			"skip_reason":   reason,
		},
	}
}

// buildCharTokenRatioFinding 组装比值结论。chars 是真正当分子用的字数（已按分母口径
// 剔掉思考文字），denominator 是真正除的那个数（扣过推理时是可见输出），totalTokens 是
// 日志里记的输出总量；两者不同时一起摆进证据，用户才能自己复算。excludedChars 是分子
// 剔掉的思考字符数——它与分母有没有变是两件事，所以单独记。
func buildCharTokenRatioFinding(chars, denominator, totalTokens, reasoningTokens, excludedChars int, ratio float64, meta replyBillableMeta) model.RelayProbeFinding {
	severity := model.RelayProbeSeverityLow
	// 只有明显越界才升级：擦边值多半是中文/代码这类正常但极端的文本。
	farOut := ratio < 1.0 || ratio > 20
	if farOut {
		severity = model.RelayProbeSeverityMedium
	}
	// 置信度：high 要求数字完全同源（单 choice、无工具参数、越界幅度超过阈值两倍）；
	// 有已计入的工具参数、多 choice、贴阈值，都是 medium。
	confidence := model.RelayProbeConfidenceHigh
	var factors []string
	if meta.toolArgsCounted {
		factors = append(factors, "tool_arguments_counted")
	}
	if meta.choiceCount > 1 {
		factors = append(factors, "multi_choice")
	}
	if !farOut {
		factors = append(factors, "near_threshold")
	}
	if len(factors) > 0 {
		confidence = model.RelayProbeConfidenceMedium
	}
	evidence := map[string]any{
		"chars":         chars,
		"output_tokens": totalTokens,
		"ratio":         math.Round(ratio*100) / 100,
		"min":           model.ProbeCharTokenMin,
		"max":           model.ProbeCharTokenMax,
		"counted_parts": meta.countedParts,
	}
	if denominator != totalTokens {
		// 只有分母真的被扣过（inclusive 口径）才摆"扣减后的分母"。
		evidence["reasoning_tokens"] = reasoningTokens
		evidence["visible_output_tokens"] = denominator
	}
	if reasoningTokens > 0 && denominator == totalTokens {
		evidence["reasoning_tokens"] = reasoningTokens
	}
	// 分子剔掉的思考字符与分母变没变是两件事：已知并列口径（Gemini）下分母不动，
	// 分子照样剔掉了思考文字。分开记，用户才能复算"数到的字数 - 剔除字数 = 参与比值
	// 的字数"，不会以为这条比值是拿含思考的字数算出来的。
	if excludedChars > 0 {
		evidence["reasoning_chars_excluded"] = excludedChars
		evidence["chars_counted"] = chars + excludedChars
	}
	if len(factors) > 0 {
		evidence["confidence_factors"] = factors
	}
	title := fmt.Sprintf("回复可数文本 %d 个字符却记了 %d 个输出 token，相当于每个 token %.2f 个字。"+
		"正常文本大约每个 token 2–5 个字，这个比例明显偏离，可能是 token 被多算或输出被截断了",
		chars, totalTokens, ratio)
	// 标题只许在分母真的被扣过（inclusive 口径）时才说"扣掉 N 个推理 token"。
	// 已知并列口径（Gemini）分母一分没动，标题只能讲字数和输出 token。
	if denominator != totalTokens {
		title = fmt.Sprintf("回复可数文本 %d 个字符，扣掉 %d 个推理 token 后可见输出只有 %d 个 token，"+
			"相当于每个 token %.2f 个字。正常文本大约每个 token 2–5 个字，这个比例明显偏离，"+
			"可能是 token 被多算或输出被截断了",
			chars, reasoningTokens, denominator, ratio)
	}
	return model.RelayProbeFinding{
		Code:       model.ProbeCodeCharTokenRatio,
		Severity:   severity,
		Confidence: confidence,
		Title:      title,
		Evidence:   evidence,
	}
}
