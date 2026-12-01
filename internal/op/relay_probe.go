package op

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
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

// 被动探针新增的码与等级。码只属于探针展示层，所以定义在 op 包
// （internal/model 只放跨层共用的常量）。
const (
	// probeCodeCharTokenRatioUnavailable 是说明而不是告警：这条回复带推理，
	// 字符/token 比值核对不可用。不许静默跳过，也不许当成命中。
	probeCodeCharTokenRatioUnavailable = "char_token_ratio_unavailable"
	// relayProbeSeverityInfo 是"说明"等级：不触发可疑徽章、不算探针命中、不升级配色。
	relayProbeSeverityInfo = "info"
)

// RelayProbeInput 是计算一条日志被动探针所需的全部输入。
//
// 独立成结构体而不是直接吃 model.RelayLog：日志结构体字段很多且会继续加，
// 显式列出真正用到的东西，能让"这条检测依赖什么"一眼可见，也方便测试构造。
type RelayProbeInput struct {
	// 模型名：请求发出去的（ActualModelName）与上游自报回来的。
	RequestedModel string
	UpstreamModel  string

	// token 三个数字，来自上游自报的 usage。
	InputTokens  int
	OutputTokens int
	TotalTokens  int
	// 缓存相关（缺失时为零，视为"上游没报"，不参与判定）。
	CacheHitTokens   int
	CacheWriteTokens int

	// SeparateCacheInput 表示本条的 InputTokens 是**上游独占口径**的输入：
	// 缓存命中/写入不计入 InputTokens，要另外加。Anthropic 就是这种语义
	// （input_tokens=12 + cache_read=40000 + cache_creation=3000 是正常报文）。
	//
	// 为什么要单独记：所有"缓存不能超过输入"的核对都必须拿**折叠后总数**当分母，
	// 否则每一条带缓存的 Anthropic 请求都会必然报假警（12 比 40000 小，但
	// 43012 才是真正的输入总量）。折叠后的总数见 CacheFoldedInputTokens。
	SeparateCacheInput bool

	// CacheFoldedInputTokens 是渠道口径统一的输入总量：独占口径时等于
	// InputTokens + 缓存命中 + 缓存写入；否则等于 InputTokens。
	// 由 relay 侧按 usageCacheStats 的同一套规则算好传进来，探针不再自己推。
	CacheFoldedInputTokens int

	// ReasoningTokensSeparate 表示上游把思考 token 与可见输出并列报告（Gemini
	// candidatesTokenCount + thoughtsTokenCount），OutputTokens 本身不含思考；
	// 这种协议里 reasoning/thoughts 明细只证明“有明细”，不能再从输出数扣一次。
	//
	// 但分母不含思考，分子就不能含思考文字：正文里计进来的 thinking/reasoning 文本
	// 必须从分子剔掉（只剔字符，分母一分不动），否则分子多了思考文字、分母只有可见
	// 输出，两边口径不同源。
	ReasoningTokensSeparate bool

	// UsageSource 是这条日志 token 数字的来源（model.RelayLogUsageSource*）。
	// 分词器残差只在 upstream_usage 时有意义：本地估算的数字是我们自己用同一个
	// 分词器数出来的，再拿同一个分词器复算比对，残差只反映"两段文本长度差"，
	// 结论无意义——这种情形整条检查跳过。
	UsageSource string

	// 请求体与回复正文（均已脱敏）。只用于分词器残差与字符/token 比值。
	RequestContent  string
	ResponseContent string

	// 失败的请求不参与（错误回复的 token 数字没有意义）。
	HasError bool
}

// RelayProbeResult 是一条日志的探针结论集合。
type RelayProbeResult struct {
	Findings []model.RelayProbeFinding `json:"findings"`
	// Checked 记录实际执行了哪几条检查，便于界面说明"这条日志查了什么"，
	// 也避免用户以为没报问题=什么都查过了。
	Checked []string `json:"checked"`
}

// ComputeRelayLogProbes 纯函数：对一条日志算被动探针结论。
//
// 任何一条检查算不出来（缺字段、解析失败、样本太小）都**跳过而不是报异常**——
// "算不出来"和"算出来不对"必须分开，否则界面上全是噪声，真问题会淹没在里面。
func ComputeRelayLogProbes(in RelayProbeInput) RelayProbeResult {
	res := RelayProbeResult{Findings: []model.RelayProbeFinding{}}
	if in.HasError {
		// 失败请求的 usage 通常为空或残缺，拿来算账只会制造假警报。
		return res
	}

	res.Findings = append(res.Findings, probeTokenArithmetic(in)...)
	res.Checked = append(res.Checked, model.ProbeCodeTokenArithmetic)

	res.Findings = append(res.Findings, probeCacheExceedsPrompt(in)...)
	res.Checked = append(res.Checked, model.ProbeCodeCacheExceedsPrompt)

	// 被截断的正文不是完整样本："正文是空的" 要求看过全部可见输出才敢下结论，
	// 而落库预算砍掉的那一段正是没看过的部分。按缺证跳过，并且不写进 Checked
	// （Checked 的语义是"这条日志实际查了什么"，不是"有哪些检查项"）。
	if !columnWasTruncated(in.ResponseContent) {
		res.Findings = append(res.Findings, probeEmptyOutput(in)...)
		res.Checked = append(res.Checked, model.ProbeCodeEmptyOutputWithTokens)
	}

	// 只有真的用比值下过结论（区间内或产出结论）才写 Checked；
	// 跳过核对、只留中性说明时不许记。
	fs, checked := probeCharTokenRatio(in)
	res.Findings = append(res.Findings, fs...)
	if checked {
		res.Checked = append(res.Checked, model.ProbeCodeCharTokenRatio)
	}

	if f, ok := probeTokenizerResidual(in); ok {
		res.Findings = append(res.Findings, f)
		res.Checked = append(res.Checked, model.ProbeCodeTokenizerResidual)
	}

	return res
}

// relay 侧落库预算截断时追加的标记（见 relay.capLogColumn）。
//
// 形如 "\n...[truncated: 24117248 bytes before truncation]"，永远是正文的**末尾**。
// 这里刻意只认这个完整形状，而不是搜正文里任意出现过的词：日志正文里本来就可能
// 引用一句 "bytes before truncation" 之类的话，那不能把一条完整日志当成缺证。
const (
	relayLogTruncationMarkerPrefix = "\n...[truncated: "
	relayLogTruncationMarkerSuffix = " bytes before truncation]"
)

// columnWasTruncated 判定一列正文是否以 relay 侧的自描述截断标记结尾。
//
// 要求：标记在末尾、前缀完全一致、中间是纯十进制数字（截断前的字节数）。
// 只要格式对不上就当没截断——宁可多跑一条探针，也不能把完整日志误判成缺证。
func columnWasTruncated(column string) bool {
	if !strings.HasSuffix(column, relayLogTruncationMarkerSuffix) {
		return false
	}
	start := strings.LastIndex(column, relayLogTruncationMarkerPrefix)
	if start < 0 {
		return false
	}
	// 括号防御：前缀不可能出现在尾部后缀区域内（后缀里没有冒号），但切片前先卡边界，
	// 免得将来改了标记写成 panic。
	if start+len(relayLogTruncationMarkerPrefix) > len(column)-len(relayLogTruncationMarkerSuffix) {
		return false
	}
	digits := column[start+len(relayLogTruncationMarkerPrefix) : len(column)-len(relayLogTruncationMarkerSuffix)]
	if digits == "" || len(digits) > 20 {
		return false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return true
}

// probeTokenArithmetic 查 total 是否等于 prompt + completion。
//
// 只要三个数字里有两个以上非零就判：单侧为零时这个等式本来就平凡成立，
// 拿去告警纯属噪声。
func probeTokenArithmetic(in RelayProbeInput) []model.RelayProbeFinding {
	if in.InputTokens <= 0 || in.OutputTokens <= 0 || in.TotalTokens <= 0 {
		return nil
	}
	sum := in.InputTokens + in.OutputTokens
	if in.TotalTokens == sum {
		return nil
	}
	diff := in.TotalTokens - sum
	return []model.RelayProbeFinding{{
		Code:     model.ProbeCodeTokenArithmetic,
		Severity: model.RelayProbeSeverityMedium,
		Title: fmt.Sprintf("这条日志的 token 总数对不上账：输入 %d + 输出 %d = %d，但记的总数是 %d（差 %+d）。"+
			"数字自相矛盾通常意味着中间有人重算或多收了钱", in.InputTokens, in.OutputTokens, sum, in.TotalTokens, diff),
		Evidence: map[string]any{
			"input":  in.InputTokens,
			"output": in.OutputTokens,
			"sum":    sum,
			"total":  in.TotalTokens,
			"diff":   diff,
		},
	}}
}

// probeCacheExceedsPrompt 查缓存计数是否超过输入总数。
//
// 缓存命中是输入的一部分，不可能比整个输入还多。超过就是计数口径错了，
// 或者有人把缓存数当额外收入加了进去。
func probeCacheExceedsPrompt(in RelayProbeInput) []model.RelayProbeFinding {
	// 分母必须是**渠道口径统一的输入总量**，不能拿上游独占口径的 InputTokens。
	//
	// Anthropic 的 usage 是独占口径：input_tokens=12 表示"非缓存部分 12 个"，
	// 缓存命中 40000、缓存写入 3000 是另外两栏。真实的输入总量是 43012。
	// 旧代码拿 InputTokens(12) 当分母，于是 cacheTotal(43000) > 12 恒成立 ——
	// 每一条带 prompt cache 的 Anthropic 请求都报"缓存计数超过了总输入"，
	// 而那条请求完全正常。假警报到这个密度就等于没有告警。
	denominator := in.CacheFoldedInputTokens
	if denominator <= 0 {
		// 没传折叠值（或确实为 0）：独占口径下自己折一次，其它口径直接用 InputTokens。
		denominator = in.InputTokens
		if in.SeparateCacheInput {
			denominator += in.CacheHitTokens + in.CacheWriteTokens
		}
	}
	if denominator <= 0 {
		return nil
	}
	cacheTotal := in.CacheHitTokens + in.CacheWriteTokens
	if cacheTotal <= 0 || cacheTotal <= denominator {
		return nil
	}
	return []model.RelayProbeFinding{{
		Code:     model.ProbeCodeCacheExceedsPrompt,
		Severity: model.RelayProbeSeverityMedium,
		Title: fmt.Sprintf("缓存计数超过了总输入：缓存命中 %d + 缓存写入 %d = %d，比输入总数 %d 还多。"+
			"缓存本该是输入的一部分，超过它说明计数口径不对",
			in.CacheHitTokens, in.CacheWriteTokens, cacheTotal, denominator),
		Evidence: map[string]any{
			"cache_hit":    in.CacheHitTokens,
			"cache_write":  in.CacheWriteTokens,
			"cache_total":  cacheTotal,
			"input_tokens": in.InputTokens,
			"input_folded": denominator,
		},
	}}
}

// probeEmptyOutput 查"正文是空的却计了输出 token"。
//
// 反过来也要防：有正文却计 0 输出。这里只报前者——后者可能只是上游没报 usage，
// 报出来大半是噪声。
//
// 判"空"必须看**取出来的正文**，不能看整段 JSON 外壳：`{"choices":[...,
// "content":""]}` 这段外壳永远不空，拿它判空等于这条检查永远不触发。
func probeEmptyOutput(in RelayProbeInput) []model.RelayProbeFinding {
	if in.OutputTokens <= 0 {
		return nil
	}
	if usage, ok := parseReplyUsageNumbers(in.ResponseContent); ok {
		if v := usage.detailField("reasoning_tokens"); v != nil && *v > 0 {
			// 纯推理回复：正文没有字，但 reasoning_tokens 是真实产出，不是空回复。
			return nil
		}
	}
	if hasAnyVisibleOutput(in.ResponseContent) {
		return nil
	}
	return []model.RelayProbeFinding{{
		Code:     model.ProbeCodeEmptyOutputWithTokens,
		Severity: model.RelayProbeSeverityMedium,
		Title: fmt.Sprintf("回复正文是空的，却记了 %d 个输出 token。"+
			"要么内容在中间被吃掉了，要么这笔钱没有对应的输出", in.OutputTokens),
		Evidence: map[string]any{"output": in.OutputTokens},
	}}
}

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

// replyBillableMeta 记录"分子数了哪些部分"，供置信度与证据面板使用。
type replyBillableMeta struct {
	hasReasoning    bool
	reasoningChars  int
	toolArgsCounted bool
	choiceCount     int
	countedParts    []string
}

// replyBillableText 汇总一次回复里"模型逐字吐出、我们看得见"的全部文本，
// 跨所有 choice 求和（n>1 时 output_tokens 也是全部 choice 之和，只数第一个
// 会让比值必然偏低）。返回文本与元信息。
//
// 数的部分：正文 content、tool_calls[].function.arguments、function_call.arguments、
// 可见的 reasoning_content / reasoning / Anthropic thinking 文本、tool_use.input
// 的叶子字符串。不数的部分：JSON 包装与键名。
// 推理文本额外记一份字符数（meta.reasoningChars）：只有分母口径已知时才用它把推理
// 文字从分子里剔掉——能扣推理 token 时两边一起扣；已知并列口径（Gemini）时分母本来
// 不含思考，只剔分子的思考字符。其它情形原行为不变。
func replyBillableText(body string) (string, replyBillableMeta) {
	var meta replyBillableMeta
	if strings.TrimSpace(body) == "" {
		return "", meta
	}
	var shape struct {
		Choices []struct {
			Message *struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				Reasoning        json.RawMessage `json:"reasoning"`
				ToolCalls        []struct {
					Function *struct {
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
				FunctionCall *struct {
					Arguments string `json:"arguments"`
				} `json:"function_call"`
			} `json:"message"`
			Content json.RawMessage `json:"content"`
		} `json:"choices"`
		// Anthropic 形状：顶层 content 是 block 数组。
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		return "", meta
	}
	var sb strings.Builder
	seen := map[string]bool{}
	mark := func(part string) {
		if !seen[part] {
			seen[part] = true
			meta.countedParts = append(meta.countedParts, part)
		}
	}
	// Anthropic 顶层 blocks。
	for _, block := range shape.Content {
		switch block.Type {
		case "text":
			if strings.TrimSpace(block.Text) != "" {
				sb.WriteString(block.Text)
				mark("content")
			}
		case "thinking", "redacted_thinking":
			meta.hasReasoning = true
			if strings.TrimSpace(block.Thinking) != "" {
				sb.WriteString(block.Thinking)
				meta.reasoningChars += len([]rune(block.Thinking))
				mark("reasoning")
			}
		case "tool_use", "server_tool_use":
			if s := jsonLeafText(block.Input); s != "" {
				sb.WriteString(s)
				meta.toolArgsCounted = true
				mark("tool_arguments")
			}
		}
	}
	for _, ch := range shape.Choices {
		meta.choiceCount++
		if ch.Message != nil {
			if s := rawJSONText(ch.Message.Content); s != "" {
				sb.WriteString(s)
				mark("content")
			}
			// 两个推理字段各计各的：原文行为就是分别计入分子，现在也只在分母口径
			// 已知时才把两份一起从分子里剔掉（meta.reasoningChars 各自累加）。
			if s := rawJSONString(ch.Message.ReasoningContent); strings.TrimSpace(s) != "" {
				sb.WriteString(s)
				meta.hasReasoning = true
				meta.reasoningChars += len([]rune(s))
				mark("reasoning")
			}
			if s := rawJSONString(ch.Message.Reasoning); strings.TrimSpace(s) != "" {
				sb.WriteString(s)
				meta.hasReasoning = true
				meta.reasoningChars += len([]rune(s))
				mark("reasoning")
			}
			for _, tc := range ch.Message.ToolCalls {
				if tc.Function != nil && strings.TrimSpace(tc.Function.Arguments) != "" {
					sb.WriteString(tc.Function.Arguments)
					meta.toolArgsCounted = true
					mark("tool_arguments")
				}
			}
			if ch.Message.FunctionCall != nil && strings.TrimSpace(ch.Message.FunctionCall.Arguments) != "" {
				sb.WriteString(ch.Message.FunctionCall.Arguments)
				meta.toolArgsCounted = true
				mark("tool_arguments")
			}
		}
		if s := rawJSONText(ch.Content); s != "" {
			sb.WriteString(s)
			mark("content")
		}
	}
	return sb.String(), meta
}

// replyOutputTokenDetails 是 usage 里"输出 token 明细"两种写法共用的形状：内部归一化
// 后叫 completion_tokens_details，Responses 原始报文里叫 output_tokens_details
// （transformer/outbound/openai 会把后者折进前者，但日志里两种都出现过，读时都认）。
//
// 字段用指针：**字段缺失与显式 0 必须分开**。显式 0 是"上游报了，但这次没推理"，
// 缺失才是"没报"；两者对分母的处理不同（前者不扣，后者跳过并说明）。
type replyOutputTokenDetails struct {
	ReasoningTokens          *int `json:"reasoning_tokens"`
	AudioTokens              *int `json:"audio_tokens"`
	AcceptedPredictionTokens *int `json:"accepted_prediction_tokens"`
	RejectedPredictionTokens *int `json:"rejected_prediction_tokens"`
}

// replyUsageNumbers 是落库响应正文里 usage 的原样数字。只读报文自己的字段，
// 不读 relay 本地算出来的任何总数（那是我们自己的数，不是上游自报）。
//
// 各字段**独立解析**（见 parseReplyUsageNumbers）：上游把别的字段写成字符串/
// 非法值时，不许连累 reasoning 明细的读取。
type replyUsageNumbers struct {
	PromptTokens            int
	CompletionTokens        int
	OutputTokens            int
	TotalTokens             int
	CompletionTokensDetails *replyOutputTokenDetails
	OutputTokensDetails     *replyOutputTokenDetails
}

// parseReplyUsageNumbers 取 usage；第二个返回值表示"真的读到 usage 了"。
//
// 每个字段单独宽松解：数字就是数字，字符串里是整数的也认（很多网关把 token 数
// 封在字符串里），其它一律当"没有这个数"→ 0。这样 total_tokens 乱写也不会把
// completion_tokens_details.reasoning_tokens:800 一起拖掉。
func parseReplyUsageNumbers(body string) (replyUsageNumbers, bool) {
	if strings.TrimSpace(body) == "" {
		return replyUsageNumbers{}, false
	}
	var top struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal([]byte(body), &top); err != nil || !rawJSONPresent(top.Usage) {
		return replyUsageNumbers{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(top.Usage, &fields); err != nil {
		return replyUsageNumbers{}, false
	}
	var out replyUsageNumbers
	out.PromptTokens = rawJSONInt(fields["prompt_tokens"])
	out.CompletionTokens = rawJSONInt(fields["completion_tokens"])
	out.OutputTokens = rawJSONInt(fields["output_tokens"])
	out.TotalTokens = rawJSONInt(fields["total_tokens"])
	out.CompletionTokensDetails = rawDetailObject(fields["completion_tokens_details"])
	out.OutputTokensDetails = rawDetailObject(fields["output_tokens_details"])
	return out, true
}

// rawJSONInt 宽松地把一段 RawMessage 读成 int：数字直接读，字符串里是整数的也认，
// 其它（null / 布尔 / 物体 / 乱写）一律当"没有这个数"→ 0。
func rawJSONInt(raw json.RawMessage) int {
	if !rawJSONPresent(raw) {
		return 0
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int(f)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return v
		}
	}
	return 0
}

// rawDetailObject 把一个 details 对象读成指针字段：字段缺失就是 nil（与显式 0 区分）。
func rawDetailObject(raw json.RawMessage) *replyOutputTokenDetails {
	if !rawJSONPresent(raw) {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil
	}
	d := &replyOutputTokenDetails{}
	if v, ok := fields["reasoning_tokens"]; ok && rawJSONPresent(v) {
		n := rawJSONInt(v)
		d.ReasoningTokens = &n
	}
	if v, ok := fields["audio_tokens"]; ok && rawJSONPresent(v) {
		n := rawJSONInt(v)
		d.AudioTokens = &n
	}
	if v, ok := fields["accepted_prediction_tokens"]; ok && rawJSONPresent(v) {
		n := rawJSONInt(v)
		d.AcceptedPredictionTokens = &n
	}
	if v, ok := fields["rejected_prediction_tokens"]; ok && rawJSONPresent(v) {
		n := rawJSONInt(v)
		d.RejectedPredictionTokens = &n
	}
	return d
}

// detailField 在两种明细对象里找同一个字段：completion_tokens_details 优先，但它
// 缺这个字段时不能挡住 output_tokens_details 里的显式值（Responses 形状可能只写后者，
// 而一个空的 completion_tokens_details 对象也是合法的报文形状）。
func (u replyUsageNumbers) detailField(name string) *int {
	for _, d := range []*replyOutputTokenDetails{u.CompletionTokensDetails, u.OutputTokensDetails} {
		if d == nil {
			continue
		}
		switch name {
		case "reasoning_tokens":
			if d.ReasoningTokens != nil {
				return d.ReasoningTokens
			}
		case "audio_tokens":
			if d.AudioTokens != nil {
				return d.AudioTokens
			}
		case "accepted_prediction_tokens":
			if d.AcceptedPredictionTokens != nil {
				return d.AcceptedPredictionTokens
			}
		case "rejected_prediction_tokens":
			if d.RejectedPredictionTokens != nil {
				return d.RejectedPredictionTokens
			}
		}
	}
	return nil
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

// requestHasReasoningEffort 报告请求是否**明确**要求思考。
//
// 只看字段在不在不够：effort=none / thinking.type=disabled / enable_thinking=false
// 都是显式关闭，把它们当意图会让不思考的请求白白跳过比值核对。所以这里按
// "显式开/显式关"两态判定，冲突时关闭优先（用户说别想，就别想）。
func requestHasReasoningEffort(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	var shape struct {
		ReasoningEffort  json.RawMessage `json:"reasoning_effort"`
		Reasoning        json.RawMessage `json:"reasoning"`
		Thinking         json.RawMessage `json:"thinking"`
		EnableThinking   json.RawMessage `json:"enable_thinking"`
		ThinkingBudget   json.RawMessage `json:"thinking_budget"`
		AdaptiveThinking json.RawMessage `json:"adaptive_thinking"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		return false
	}
	return mergeReasoningIntent([]reasoningIntentSignal{
		effortIntent(shape.ReasoningEffort),
		objectIntent(shape.Reasoning),
		objectIntent(shape.Thinking),
		toggleIntent(shape.EnableThinking),
		budgetIntent(shape.ThinkingBudget),
		toggleIntent(shape.AdaptiveThinking),
	})
}

// reasoningIntentSignal 是"有没有明确表态"的两态结果：explicit=false 表示这个字段
// 没说话（缺失、空对象、类型认不出），不能拿它当"要思考"。
type reasoningIntentSignal struct {
	explicit bool
	on       bool
}

// mergeReasoningIntent：任一显式关闭 → 不思考（关闭优先）；否则任一显式开启 → 思考。
func mergeReasoningIntent(signals []reasoningIntentSignal) bool {
	on := false
	for _, s := range signals {
		if !s.explicit {
			continue
		}
		if !s.on {
			return false
		}
		on = true
	}
	return on
}

// effortIntent 解析 reasoning_effort：none/disabled/off/false/0 是关闭，
// 已知档位（minimal/low/medium/high/xhigh）是开启，认不出的值不表态。
func effortIntent(raw json.RawMessage) reasoningIntentSignal {
	if !rawJSONPresent(raw) {
		return reasoningIntentSignal{}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return reasoningIntentSignal{}
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "disabled", "off", "false", "0":
		return reasoningIntentSignal{explicit: true, on: false}
	case "minimal", "low", "medium", "high", "xhigh":
		return reasoningIntentSignal{explicit: true, on: true}
	}
	return reasoningIntentSignal{}
}

// objectIntent 解析 reasoning / thinking 对象：显式 disabled / enabled:false 是关闭，
// budget_tokens>0、enabled:true、type=enabled 是开启；空对象与认不出的键不表态。
func objectIntent(raw json.RawMessage) reasoningIntentSignal {
	if !rawJSONPresent(raw) {
		return reasoningIntentSignal{}
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return reasoningIntentSignal{}
	}
	for _, key := range []string{"type", "effort"} {
		var s string
		if v, ok := obj[key]; ok && json.Unmarshal(v, &s) == nil {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "none", "disabled", "off", "false":
				return reasoningIntentSignal{explicit: true, on: false}
			}
		}
	}
	// enabled:false / enable_thinking:false 也是显式关闭，并且**优先于**同对象里的正向
	// 档位（关闭优先）。JSON null 不是关闭：null 只表示"没表态"，不许当成 false。
	for _, key := range []string{"enabled", "enable_thinking"} {
		if v, ok := obj[key]; ok {
			var b *bool
			if json.Unmarshal(v, &b) == nil && b != nil && !*b {
				return reasoningIntentSignal{explicit: true, on: false}
			}
		}
	}
	// 嵌套的正向档位（reasoning.effort = high / xhigh / minimal …）是明确要思考。
	if v, ok := obj["effort"]; ok {
		if sig := effortIntent(v); sig.explicit {
			return sig
		}
	}
	for _, key := range []string{"budget_tokens", "thinking_budget"} {
		if v, ok := obj[key]; ok {
			if sig := budgetIntent(v); sig.explicit && sig.on {
				return reasoningIntentSignal{explicit: true, on: true}
			}
		}
	}
	for _, key := range []string{"enabled", "enable_thinking"} {
		if v, ok := obj[key]; ok {
			var b *bool
			if json.Unmarshal(v, &b) == nil && b != nil && *b {
				return reasoningIntentSignal{explicit: true, on: true}
			}
		}
	}
	var typeName string
	if v, ok := obj["type"]; ok && json.Unmarshal(v, &typeName) == nil {
		switch strings.ToLower(strings.TrimSpace(typeName)) {
		case "enabled", "adaptive", "on", "true", "auto", "always":
			return reasoningIntentSignal{explicit: true, on: true}
		}
	}
	return reasoningIntentSignal{}
}

// toggleIntent 解析布尔开关：true 开启、false 关闭、null 与其它类型不表态。
func toggleIntent(raw json.RawMessage) reasoningIntentSignal {
	if !rawJSONPresent(raw) {
		return reasoningIntentSignal{}
	}
	var b *bool
	if err := json.Unmarshal(raw, &b); err != nil || b == nil {
		return reasoningIntentSignal{}
	}
	return reasoningIntentSignal{explicit: true, on: *b}
}

// budgetIntent 解析 token 预算：正数是开启、零是关闭、null/缺失/非数字不表态。
func budgetIntent(raw json.RawMessage) reasoningIntentSignal {
	if !rawJSONPresent(raw) {
		return reasoningIntentSignal{}
	}
	var n *float64
	if err := json.Unmarshal(raw, &n); err != nil || n == nil {
		return reasoningIntentSignal{}
	}
	return reasoningIntentSignal{explicit: true, on: *n > 0}
}

// jsonLeafText 递归收集一段 JSON 里全部字符串**值**（键名与包装不数——
// 那才是"模型逐字读到的文本"，键名是结构开销）。用于 tool_use.input 与
// 顶层 tools 的 schema 描述。
func jsonLeafText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return ""
	}
	var sb strings.Builder
	collectJSONLeafStrings(v, &sb)
	return sb.String()
}

func collectJSONLeafStrings(v any, sb *strings.Builder) {
	switch t := v.(type) {
	case string:
		if strings.TrimSpace(t) != "" {
			sb.WriteString(t)
		}
	case []any:
		for _, item := range t {
			collectJSONLeafStrings(item, sb)
		}
	case map[string]any:
		for _, val := range t {
			collectJSONLeafStrings(val, sb)
		}
	}
}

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

// requestBillableMeta 记录请求侧复算数了哪些部分、遇到了哪些不可计算量。
type requestBillableMeta struct {
	hasMedia         bool
	hasTools         bool
	toolArgsCounted  bool
	reasoningCounted bool
	countedParts     []string
}

// requestBillableText 收集请求里"模型逐字读到"的全部文本：所有 message 的正文、
// system、prompt、assistant 历史里的 tool_calls 参数、重放的 reasoning、
// Anthropic 的 tool_use/tool_result/thinking 块、顶层 tools 的名称/描述/schema
// 叶子字符串。不数 JSON 包装与键名（包装开销有界，远在容差之内）。
//
// 媒体部件（图片/音频/文件）不数也无法数——日志只存了占位符，token 量不可恢复，
// 通过 meta.hasMedia 告知调用方整条跳过。
func requestBillableText(body string) (string, requestBillableMeta) {
	var meta requestBillableMeta
	if strings.TrimSpace(body) == "" {
		return "", meta
	}
	var shape struct {
		Messages []struct {
			Role             string          `json:"role"`
			Content          json.RawMessage `json:"content"`
			ReasoningContent json.RawMessage `json:"reasoning_content"`
			Reasoning        json.RawMessage `json:"reasoning"`
			Images           json.RawMessage `json:"images"`
			Audio            json.RawMessage `json:"audio"`
			ToolCalls        []struct {
				Function *struct {
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
			FunctionCall *struct {
				Arguments string `json:"arguments"`
			} `json:"function_call"`
		} `json:"messages"`
		System json.RawMessage `json:"system"`
		Prompt json.RawMessage `json:"prompt"`
		Tools  json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		return "", meta
	}
	var sb strings.Builder
	contentCounted := false
	systemCounted := false
	promptCounted := false
	if s := rawJSONText(shape.System); s != "" {
		sb.WriteString(s)
		systemCounted = true
	}
	for _, msg := range shape.Messages {
		if messageContentBillableText(msg.Content, &meta, &sb) {
			contentCounted = true
		}
		if rawJSONPresent(msg.Images) || rawJSONPresent(msg.Audio) {
			meta.hasMedia = true
		}
		if s := rawJSONString(msg.ReasoningContent); strings.TrimSpace(s) != "" {
			sb.WriteString(s)
			meta.reasoningCounted = true
		}
		if s := rawJSONString(msg.Reasoning); strings.TrimSpace(s) != "" {
			sb.WriteString(s)
			meta.reasoningCounted = true
		}
		for _, tc := range msg.ToolCalls {
			if tc.Function != nil && strings.TrimSpace(tc.Function.Arguments) != "" {
				sb.WriteString(tc.Function.Arguments)
				meta.toolArgsCounted = true
			}
		}
		if msg.FunctionCall != nil && strings.TrimSpace(msg.FunctionCall.Arguments) != "" {
			sb.WriteString(msg.FunctionCall.Arguments)
			meta.toolArgsCounted = true
		}
	}
	if sb.Len() == 0 {
		if s := rawJSONText(shape.Prompt); s != "" {
			sb.WriteString(s)
			promptCounted = true
		}
	}
	if s := jsonLeafText(shape.Tools); s != "" {
		sb.WriteString(s)
		meta.hasTools = true
	}
	// counted_parts 按真实数到的内容标注：content 块里的 tool_use / thinking
	// 也归到各自的类目，不再笼统写成"正文"。
	if systemCounted {
		meta.countedParts = append(meta.countedParts, "system")
	}
	if contentCounted || promptCounted {
		meta.countedParts = append(meta.countedParts, "content")
	}
	if meta.reasoningCounted {
		meta.countedParts = append(meta.countedParts, "reasoning")
	}
	if meta.toolArgsCounted {
		meta.countedParts = append(meta.countedParts, "tool_arguments")
	}
	if meta.hasTools {
		meta.countedParts = append(meta.countedParts, "tools_schema")
	}
	return sb.String(), meta
}

// messageContentBillableText 把一条 message 的 content 数进 sb：纯字符串、
// 文本部件、Anthropic 的 tool_use.input / tool_result / thinking 块。
// 遇到媒体部件置 meta.hasMedia。返回是否数到了内容。
func messageContentBillableText(raw json.RawMessage, meta *requestBillableMeta, sb *strings.Builder) bool {
	if len(raw) == 0 {
		return false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if strings.TrimSpace(s) != "" {
			sb.WriteString(s)
			return true
		}
		return false
	}
	var parts []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		Input    json.RawMessage `json:"input"`
		Content  json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return false
	}
	counted := false
	for _, p := range parts {
		switch p.Type {
		case "text", "":
			if strings.TrimSpace(p.Text) != "" {
				sb.WriteString(p.Text)
				counted = true
			}
		case "thinking", "redacted_thinking":
			if strings.TrimSpace(p.Thinking) != "" {
				sb.WriteString(p.Thinking)
				meta.reasoningCounted = true
				counted = true
			}
		case "tool_use", "server_tool_use":
			if s := jsonLeafText(p.Input); s != "" {
				sb.WriteString(s)
				meta.toolArgsCounted = true
				counted = true
			}
		case "tool_result":
			// tool_result 的 content 还是一段部件数组，递归数它的文本。
			if messageContentBillableText(p.Content, meta, sb) {
				counted = true
			}
		case "image_url", "image", "input_audio", "audio", "input_image", "file", "video":
			meta.hasMedia = true
		}
	}
	return counted
}

// visibleReplyText 从响应 JSON 里取出助手可见的正文。
//
// 取不出来就返回空字符串，让调用方跳过——**不拿整个 JSON 顶替**，
// 否则字段名和转义会被算成"正文"，比值立刻失真。
func visibleReplyText(body string) string {
	if strings.TrimSpace(body) == "" {
		return ""
	}
	var shape struct {
		Choices []struct {
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			// Anthropic / 原生协议的顶层 content 也兼容一下。
			Content json.RawMessage `json:"content"`
		} `json:"choices"`
		// Anthropic 形状。
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		return ""
	}
	if len(shape.Content) > 0 {
		var sb strings.Builder
		for _, c := range shape.Content {
			if c.Type == "text" {
				sb.WriteString(c.Text)
			}
		}
		if sb.Len() > 0 {
			return sb.String()
		}
	}
	for _, ch := range shape.Choices {
		if ch.Message != nil {
			if s := rawJSONText(ch.Message.Content); s != "" {
				return s
			}
		}
		if s := rawJSONText(ch.Content); s != "" {
			return s
		}
	}
	return ""
}

// hasAnyVisibleOutput 报告这次回复是否存在**任何**产出。
//
// 🔴 不能用「正文是不是空的」来判空。一轮正常的回复可以是：
//   - 纯工具调用：正文空，全部内容在 tool_calls / tool_use 里；
//   - 纯推理：正文空，内容在 reasoning_content / thinking block 里；
//   - 结构化输出：正文空，内容在 function_call / json 里。
//
// 这三种都花了 output token 而且有真实产出。只看正文会把它们一律判成
// "回复正文是空的，却记了 N 个输出 token" —— 一个会让用户去查上游、
// 实际什么都没错的假警报。
func hasAnyVisibleOutput(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	if strings.TrimSpace(visibleReplyText(body)) != "" {
		return true
	}
	// 日志落库时媒体数据被换成了占位符（metrics.go 的 filterResponseForLog）：
	// 图片 URL 与音频 data 都变成 "[...data omitted for storage]"。占位符在 =
	// 当时**确实有**媒体产出，output token 计得有理——不能报"空回复计了费"。
	if strings.Contains(body, "omitted for storage") {
		return true
	}
	// 图片另存后，响应里的图是 "[image: image/png, 245KB, id=<sha256>]"（见
	// relay/log_image_capture.go），同样说明当时确实有图片产出。
	if strings.Contains(body, `"[image: `) && strings.Contains(body, ", id=") {
		return true
	}
	// http(s) 图片链接现在原样记在 image_url 里，同样是图片产出。
	if strings.Contains(body, `"image_url":{"url":"http`) {
		return true
	}

	var shape struct {
		Choices []struct {
			Message *struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				// OpenRouter/Ollama 风格的第二个推理字段，只认 reasoning_content
				// 会把纯推理回复误报成空回复。
				Reasoning    json.RawMessage `json:"reasoning"`
				Refusal      string          `json:"refusal"`
				ToolCalls    json.RawMessage `json:"tool_calls"`
				FunctionCall json.RawMessage `json:"function_call"`
			} `json:"message"`
			Delta *struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				Reasoning        json.RawMessage `json:"reasoning"`
				ToolCalls        json.RawMessage `json:"tool_calls"`
			} `json:"delta"`
			// 有些网关把工具调用挂在 choice 级别。
			ToolCalls json.RawMessage `json:"tool_calls"`
		} `json:"choices"`
		// Anthropic 原生形状：content 是 block 数组。
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
		// 少数协议把工具调用放在顶层。
		ToolCalls json.RawMessage `json:"tool_calls"`
	}
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		// 解析不了就**不放行也不报警**：判"空"需要证据，解析失败不是证据。
		// 这里返回 true 表示"无法证明它是空的"，宁可漏报也不误报。
		return true
	}

	if rawJSONPresent(shape.ToolCalls) {
		return true
	}
	for _, block := range shape.Content {
		switch block.Type {
		case "thinking", "redacted_thinking", "tool_use", "server_tool_use":
			return true
		}
		if strings.TrimSpace(block.Thinking) != "" || rawJSONPresent(block.Input) {
			return true
		}
	}
	for _, ch := range shape.Choices {
		if rawJSONPresent(ch.ToolCalls) {
			return true
		}
		if ch.Message != nil {
			if rawJSONPresent(ch.Message.ToolCalls) || rawJSONPresent(ch.Message.FunctionCall) ||
				strings.TrimSpace(rawJSONString(ch.Message.ReasoningContent)) != "" ||
				strings.TrimSpace(rawJSONString(ch.Message.Reasoning)) != "" ||
				strings.TrimSpace(ch.Message.Refusal) != "" {
				return true
			}
		}
		if ch.Delta != nil {
			if rawJSONPresent(ch.Delta.ToolCalls) ||
				strings.TrimSpace(rawJSONString(ch.Delta.ReasoningContent)) != "" ||
				strings.TrimSpace(rawJSONString(ch.Delta.Reasoning)) != "" {
				return true
			}
		}
	}
	return false
}

// rawJSONPresent 报告一段 RawMessage 是否有实质内容（空和字面 null 都不算）。
func rawJSONPresent(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null" && trimmed != "[]" && trimmed != `""` && trimmed != "{}"
}

// rawJSONString 把可能是 JSON 字符串的 RawMessage 解回纯文本。
func rawJSONString(raw json.RawMessage) string {
	if !rawJSONPresent(raw) {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

// rawJSONText 把 content 字段的三种常见形状（字符串 / 部件数组 / 空）取成纯文本。
func rawJSONText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var sb strings.Builder
		for _, p := range parts {
			if p.Type == "text" || p.Type == "" {
				sb.WriteString(p.Text)
			}
		}
		return sb.String()
	}
	return ""
}

// computeRelayProbesForLog 把一条 RelayLog 映射成探针输入并算结论。
//
// 单独一层的原因：RelayLog 字段很多且会继续加，直接用结构体到处传会让
// "这条检测到底吃了哪些字段"变得不可见。这里显式列出来。
func computeRelayProbesForLog(relayLog model.RelayLog) []model.RelayProbeFinding {
	in := RelayProbeInput{
		RequestedModel:   relayLog.ActualModelName,
		UpstreamModel:    relayLog.UpstreamResponseModel,
		InputTokens:      relayLog.InputTokens,
		OutputTokens:     relayLog.OutputTokens,
		CacheHitTokens:   relayLog.CacheHitTokens,
		CacheWriteTokens: relayLog.CacheWriteTokens,
		// relay 落库时 InputTokens 存的是上游原值（Anthropic 是独占口径），
		// 折叠后的总量单独存在 CacheInputTokens 里 —— 直接用现成的，别重推。
		CacheFoldedInputTokens: relayLog.CacheInputTokens,
		UsageSource:            relayLog.UsageSource,
		RequestContent:         relayLog.RequestContent,
		ResponseContent:        relayLog.ResponseContent,
		HasError:               strings.TrimSpace(relayLog.Error) != "" || relayLog.ErrorStatus >= 400,
	}
	// TotalTokens 不在 RelayLog 上——日志只存了输入/输出两栏, 总数由二者相加。
	// 所以账目检查在这里没有可用的第三个数, 跳过它而不是自己编一个再自己核对。
	in.TotalTokens = in.InputTokens + in.OutputTokens
	in.ReasoningTokensSeparate = relayLogReasoningTokensSeparate(relayLog)
	res := ComputeRelayLogProbes(in)
	// 总数是我们自己算的, 拿它去核对它自己必然相等, 这条检查在日志路径上无意义。
	out := make([]model.RelayProbeFinding, 0, len(res.Findings))
	for _, f := range res.Findings {
		if f.Code == model.ProbeCodeTokenArithmetic {
			continue
		}
		out = append(out, f)
	}
	return out
}

// relayLogReasoningTokensSeparate 决定这条日志的思考 token 口径（见
// RelayProbeInput.ReasoningTokensSeparate）。
//
// 首选落库时钉在「最终成功的那条尝试」上的用量来源标记：只要它在（true 或 false），
// 那就是请求当时的事实，不需要任何推断。true/false 都算“知道”——false 同样是信息，
// 它是“上游把思考和可见输出算在一起”，不能因为不是 true 就退回猜测。
//
// 只有字段缺失（nil）才退回原来的按渠道类型推断：那是本字段存在之前的历史行，也是
// 上游根本没报用量的行（没有来源可钉）。推断还要看当前渠道 - 渠道已被改成别的类型或
// 干脆被删掉时，如实返回 false（不知道就不说“并列”），而不是把一条旧 Gemini 日志
// 永久当成 Gemini 口径。
func relayLogReasoningTokensSeparate(relayLog model.RelayLog) bool {
	if idx, ok := model.RelayLogFinalSuccessAttemptIndex(relayLog.Attempts); ok {
		if separate := relayLog.Attempts[idx].ReasoningTokensSeparate; separate != nil {
			return *separate
		}
	}
	channel, err := ChannelGet(relayLog.ChannelId, context.Background())
	return err == nil && channel.Type == outbound.OutboundTypeGemini
}

// passiveProbeOn 读被动检测总开关。
//
// 默认开: 被动检测不发上游请求、不耗 token、不增延迟, 没有需要保护用户
// 免于触发的理由, 所以默认值就是 true。读取失败同样按开处理——见下文。
func passiveProbeOn() bool {
	v, err := SettingGetBool(model.SettingKeyLogPassiveProbeEnabled)
	if err != nil {
		// 读失败按"开": 被动检测本身零成本, 因为一次配置读取抖动就把检测
		// 静默停掉, 比多算一次更糟(用户会以为功能坏了却没有任何提示)。
		return true
	}
	return v
}
