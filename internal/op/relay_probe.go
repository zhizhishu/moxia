package op

import (
	"context"
	"fmt"
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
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
