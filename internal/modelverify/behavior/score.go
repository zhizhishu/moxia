package behavior

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// 评分层：把若干探针结果折算成一份可读的审计报告。
//
// 与上游（AI-Infra-Guard，Apache-2.0）的两处刻意偏离，都在注释里写明理由：
//
//  1. **只保留一套量纲**。上游同时存在"风险分（40/70 分档）"和"安全分（30/70 分档）"
//     两套不同源的分档，换算边界方向相反（风险分 70 = 安全分 30，一个判高危一个判中危）。
//     这里只输出风险分：0 分最好，100 分最差，越高越可疑。
//  2. **探针故障不产生风险项**。上游的流式探针把 HTTP 错误也记成"流完整性异常"，
//     于是网络抖动会被读成中转站作弊。这里把「探针跑不动」（Err）与「探针跑通了
//     但发现问题」（!OK）分成两个通道，只有后者进 findings。

// Severity 是风险项档位。
type Severity string

const (
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

// Verdict 是整体结论。
type Verdict string

const (
	// VerdictNone 表示所有探针都跑通、且没有发现问题。
	VerdictNone Verdict = "none"
	// VerdictLow/Medium/High 由风险分分档得到。
	VerdictLow    Verdict = "low"
	VerdictMedium Verdict = "medium"
	VerdictHigh   Verdict = "high"
	// VerdictUnknown 表示证据不足：没有任何风险项，但本次请求集合没有全部跑通。
	// 它必须与 VerdictNone 分开——"查过没问题"和"没查成"是两回事，
	// 混为一谈会让一个挂掉的渠道看起来清白。
	VerdictUnknown Verdict = "unknown"
)

// 风险分档阈值。与上游 risk_verdict 一致（40 / 70）。
const (
	riskMediumThreshold = 40
	riskHighThreshold   = 70
)

// findingStatusNotApplicable 表示「这条只作提示」：既不是风险，也不算已回答。
//
// 用它而不是 applicable=false：后者会让 BuildReport 在追加 findings 之前就 continue，
// 0 分提示会被丢。出分母则由探针写 Data["usable"]=false 承担（喂 probeCountsAsUsable）。
const findingStatusNotApplicable = "not_applicable"

// Finding 是一条风险项。
type Finding struct {
	Probe          ProbeID
	Severity       Severity
	Score          int
	Title          string
	Evidence       map[string]any
	Recommendation string
	// Status 为空 = 可判（沿旧逻辑）；findingStatusNotApplicable = 未标定/歧义，
	// 仅提示、0 分、不计入待复核（plain.go CountScoredFindings 只数 Score>0）。
	Status string
}

// ProbeError 记录一个跑不动（或跑出异常）的探针。
//
// 它进入报告但不进风险分：探针失败是"我们没查成"，不是"对方有问题"。
type ProbeError struct {
	Probe ProbeID `json:"probe"`
	Error string  `json:"error"`
}

// Report 是一次渠道行为审计的结论。
type Report struct {
	// RequestedModel 是本次请求的模型名，用于家族比对。
	RequestedModel string
	// RequestedFamilies 是从模型名推断出的家族。
	RequestedFamilies []string
	// Score 是风险分：0 最好，100 最差。
	Score int
	// Verdict 是整体结论。
	Verdict Verdict
	// Findings 是风险项，按分值降序。
	Findings []Finding
	// Results 是全部探针的原始结果，供展示与复核。
	Results []Result
	// Provenance 是主动检测侧的来源线索汇总（自报模型名 / 编号前缀形态 / 响应头
	// 家族类别，见 provenance.go）。它**不进风险分**：这是证据原料，判定仍按
	// 各探针自己的规矩来。Observed=0 表示这次没抄到任何信封（跑没跑通要分开看）。
	Provenance ProvenanceSummary
	// Errors 是未能完成判定的探针。
	Errors []ProbeError
}

// BuildReport 把探针结果折算为报告。
func BuildReport(results []Result, requestedModel string) Report {
	report := Report{
		RequestedModel:    requestedModel,
		RequestedFamilies: InferFamilies(requestedModel),
		Results:           results,
	}
	// 信封汇总：主动检测侧的来源线索（自报模型名 / 编号形态 / 响应头家族）由 Run
	// 在跑探针时顺手抄下，按 Code 去重后挂在这份报告上。它不进风险分——它是证据
	// 原料，判定仍按现有各探针的规矩来。**提取必须发生在过滤退役结果之前**：
	// 信封挂在第一条结果上，若那条是退役探针，先过滤会把 provenance 一起丢掉。
	report.Provenance, report.Results = takeProvenance(results)

	// 旧报告兼容：退役探针（identity/glitch/echo_rewrite/context_canary/signature/
	// system_prompt/tokenizer_id/tokenizer_baseline）的结果整体忽略——不进 Errors、
	// 不产风险项、不进 verdict 分母、也不留在展示结果里。遇到旧 ID 不是错误，
	// 更不把旧报告当坏 JSON。
	report.Results = dropRetiredResults(report.Results)
	// expected 是本次实际请求集合的大小：每个请求 ID 恰有一条结果，错误/取消/
	// 不可判同样占名额（Full 缺一项时要保留那条失败结果占位，不能只传两条）。
	// 证据充分 = 本次集合全跑通（快速 2/2、全面 3/3），不再是固定项数门槛。
	expected := len(report.Results)

	usable := 0
	for _, res := range report.Results {
		if res.Err != nil {
			report.Errors = append(report.Errors, ProbeError{Probe: res.ProbeID, Error: res.Err.Error()})
			continue
		}
		if !probeApplicable(res) {
			// 自报不适用的探针既没跑也没发现问题：不计 usable——否则一条只剩少数
			// 探针真正跑了的审计会显示「全部查过没问题」。结果仍保留在 Results 里供展示。
			continue
		}
		// 分母只认 probeCountsTowardVerdictFor（= probeCountsAsUsable + 家族校验）。
		// token_delta 未标定 ⇒ 探针写 usable=false ⇒ 自动出分母；老差分结果（usable=true）
		// 重放到未标定家族时也会在这里被家族校验拦掉，否则两条有效样本能被误凑成三条。
		// applicable 保持 true，所以下面这行 append 照样把 0 分 Status=not_applicable 的提示挂进报告。
		if probeCountsTowardVerdictFor(res, report.RequestedFamilies) {
			usable++
		}
		report.Findings = append(report.Findings, findingsFor(res, report.RequestedModel, report.RequestedFamilies)...)
	}

	total := 0
	for _, f := range report.Findings {
		total += f.Score
	}
	if total > 100 {
		total = 100
	}
	report.Score = total

	switch {
	case total == 0 && (expected == 0 || usable < expected):
		// 没有任何"实质风险项"（0 分的「不可判」提示不算证据），但本次请求集合没有
		// 全部跑通（空集/有错误/缺样本）——不能说"没问题"，只能说"没查清"。有实质
		// 风险分时绝不走这条：阳性风险不能被"证据数量"盖过去。
		report.Verdict = VerdictUnknown
	case total >= riskHighThreshold:
		report.Verdict = VerdictHigh
	case total >= riskMediumThreshold:
		report.Verdict = VerdictMedium
	case total > 0:
		report.Verdict = VerdictLow
	default:
		report.Verdict = VerdictNone
	}
	return report
}

// dropRetiredResults 过滤退役探针的结果（连同它们的 Err）。
// 旧报告/旧调用里带进来的退役探针一律忽略：不进 Errors、不产风险项、
// 不进 verdict 分母、也不留在展示结果里。
func dropRetiredResults(results []Result) []Result {
	out := make([]Result, 0, len(results))
	for _, res := range results {
		if retiredProbeID(res.ProbeID) {
			continue
		}
		out = append(out, res)
	}
	return out
}

// probeApplicable 报告探针是否认为"这条对当前渠道适用"。
// 不适用既没跑也没发现问题，不能进证据分母。
func probeApplicable(res Result) bool {
	if v, ok := res.Data["applicable"].(bool); ok && !v {
		return false
	}
	return true
}

// probeCountsTowardVerdict 进 verdict 分母的探针：拿到了可判读样本。
// score.go 与 view.go 共用，口径不许分裂。
func probeCountsTowardVerdict(res Result) bool {
	return probeCountsAsUsable(res)
}

// probeCountsTowardVerdictFor 是「进 verdict 分母」的**最终判据**：在
// probeCountsTowardVerdict 之上再叠加一层与请求家族相关的校验。
//
// 为什么不能只用上面那个：旧版本产出的差分结果只写 usable=true，没有 calibrated 键。
// 把它们重放到未标定家族时，探针层写的 usable 仍是 true，于是「两条真跑通 + 一条根本
// 没标定过的样本」会凑够证据数，一条什么都没查清的审计对外显示成
// 「全部查过没问题」。
//
// 评分（BuildReport）与界面文案（view.go ToView）必须**都**走这个函数。
func probeCountsTowardVerdictFor(res Result, requestedFamilies []string) bool {
	if !probeCountsTowardVerdict(res) {
		return false
	}
	return tokenDeltaSampleCounts(res, requestedFamilies)
}

// tokenDeltaSampleCounts 家族相关的样本校验：只有差分口径的 token_delta 需要它。
// 旧粗估口径（无 method 字段）与家族无关，保持原样。
func tokenDeltaSampleCounts(res Result, requestedFamilies []string) bool {
	if res.ProbeID != ProbeTokenDelta || stringOf(res.Data, "method") != "differential" {
		return true
	}
	_, calibrated := tokenDeltaCalibratedDelta(requestedFamilies)
	return calibrated
}

// probeCountsAsUsable 是「这条探针算不算真正拿到了可判读样本」的**唯一判据**。
//
// 评分（score.go）和文案（view.go）都必须用它，不能各写一遍：两套口径分裂会出现
// 「评分说 none、文案说查过没问题」这种自相矛盾的报告。
//
// 判为不可用的情形，共同点是「工具没拿到样本」，而不是「查过没问题」：
//   - 探针自报 usable=false：差分法在上游没报输入 token、或两次输入 token 相同时
//     写这个标记。算成跑通会让「两条真跑通 + 一条没测成」凑够证据数，
//     一条什么都没查清的审计对外显示成"全部查过没问题"。
//   - 差分口径缺**显式的 usable=true**（字段缺失 / 不是布尔）或 Δ 读不出来
//     （缺字段 / 不是整数 / 越界）：两件事都由 tokenDeltaDifferentialDelta 判，
//     与 tokenDeltaDifferentialFinding 共用同一个函数，否则会出现「进了分母却
//     永远不出结论」的分裂。显式 Δ=0 是**量到的值**，不在此列——0 ≠ 标定值，
//     那是要出风险项的实测结果。
//   - 指纹探针没得出可判结论（拒答 / 样本不足 / 参考库外型号）。
func probeCountsAsUsable(res Result) bool {
	if res.Err != nil || !res.OK {
		return false
	}
	if !probeApplicable(res) {
		return false
	}
	if res.ProbeID == ProbeTokenDelta && stringOf(res.Data, "method") == "differential" {
		// 差分口径：样本资格与风险项判读共用同一条判据（显式 usable=true 且 Δ 可读）。
		if _, ok := tokenDeltaDifferentialDelta(res.Data); !ok {
			return false
		}
	} else if usableFlag, ok := res.Data["usable"].(bool); ok && !usableFlag {
		// 其它探针（含旧粗估口径）保持原样：没写 usable 就是没写，只有显式 false
		// 才算不可用。
		return false
	}
	if res.ProbeID == ProbeFingerprint {
		if stringOf(res.Data, "fingerprint_decision") != "scorable" {
			return false
		}
	}
	return true
}

// tokenDeltaDifferentialDelta 是差分口径「算不算拿到了可判读样本」的**唯一判据**，
// 同时交出判读要用的 Δ：**显式 usable=true 且 Δ 能按整数值读出**。
//
// 为什么要显式 true，而不是「没写 usable 就当可用」或者「不是 true 就当不可用」：
// 这两套写法曾经分别长在评分（probeCountsAsUsable 用类型断言，缺字段当可用）与
// 判读（tokenDeltaDifferentialFinding 用 boolOf，缺字段当不可用）里。同一份结果
// 于是可以「算进 verdict 分母」却「永远不出任何结论」——一条什么都没查清的审计
// 照样显示全部跑通。现在两边都调这个函数，口径不可能再分裂。
//
// 取不到 Δ 时第二返回值为 false，且返回值固定 0：绝不能退回 intOf 的语义——
// 那会把「没有这个数」读成「量到 0」，凭空造出一条「偏低」的指控。
func tokenDeltaDifferentialDelta(data map[string]any) (int, bool) {
	usableFlag, ok := data["usable"].(bool)
	if !ok || !usableFlag {
		return 0, false
	}
	return intValueOf(data, "delta")
}

func findingsFor(res Result, requestedModel string, requestedFamilies []string) []Finding {
	switch res.ProbeID {
	case ProbeFingerprint:
		return fingerprintFindings(res, requestedModel)
	case ProbeLiveness:
		if res.OK {
			return nil
		}
		// 被长度上限截断时降级：模型还没来得及回显就被切断，这证明不了什么。
		if boolOf(res.Data, "truncated") {
			return []Finding{{
				Probe: ProbeLiveness, Severity: SeverityLow, Score: 5,
				Title:          "存活探针未能定论（回答被截断）",
				Evidence:       res.Data,
				Recommendation: "提高该渠道的探针输出预算后复测，暂不判定。",
			}}
		}
		return []Finding{{
			Probe: ProbeLiveness, Severity: SeverityHigh, Score: 50,
			Title:          "渠道未按指令回显随机串",
			Evidence:       res.Data,
			Recommendation: "确认该渠道是否真的在转发请求；检查是否被替换为固定应答或中间层拦截。",
		}}

	case ProbeTokenDelta:
		if !res.OK {
			return nil
		}
		// 差分法产出的数据优先：它把脚手架前缀减掉了，Δ 直接反映分词器口径，
		// 所以即便数值很小也可能是有意义的信号，判据与粗估完全不同。
		if stringOf(res.Data, "method") == "differential" {
			return tokenDeltaDifferentialFinding(res, requestedFamilies)
		}
		// 兼容旧的粗估口径（历史结果重放时仍会走到这里）；阈值与这条分支一律保留。
		delta := intOf(res.Data, "delta")
		if delta <= tokenDeltaThreshold {
			return nil
		}
		return []Finding{{
			Probe: ProbeTokenDelta, Severity: SeverityMedium, Score: 25,
			Title:          "上游自报的输入 token 明显虚高",
			Evidence:       res.Data,
			Recommendation: "疑似请求前被附加了额外内容（隐藏提示词/路由前缀），或使用了不同的分词器。",
		}}
	}
	return nil
}

// tokenDeltaDifferentialFinding 判读差分法的结果。
//
// 只有「请求家族唯一且已标定」时才有区间可谈：o200k/cl100k 对 " apple" 各计
// 1 token，标定值 = tokenDeltaRepeats（80）。其余几种情形都不是证据：
//   - 未标定 / 家族歧义 → 0 分 Status=not_applicable（保留提示，不计分、不进分母）；
//   - 已标定但上游没报用量（usable=false）→ 证据不足，不出 finding，分母同样不计；
//   - 已标定但缺**显式 usable=true**（字段缺失 / 不是布尔）或 Δ 读不出来
//     （缺字段 / 不是整数 / 越界）→ 同上：没有样本，不出 finding、不进分母。
//     显式 Δ=0 是量到的值，照常判读（低于标定值）。
//   - 样本资格与「进 verdict 分母」都走 tokenDeltaDifferentialDelta 这一个函数。
//
// 区间不是从实测拍的，而是从前置空格形态逐字推导出来的：偏离 1 个 token 就是
// 换了分词器（或多/少计了重复词），所以判据是相等，不是宽容区间。
func tokenDeltaDifferentialFinding(res Result, requestedFamilies []string) []Finding {
	expected, calibrated := tokenDeltaCalibratedDelta(requestedFamilies)
	if !calibrated {
		return []Finding{{
			Probe: ProbeTokenDelta, Severity: SeverityLow, Score: 0,
			Status:         findingStatusNotApplicable,
			Title:          "输入用量差分未标定，不参与判定",
			Evidence:       res.Data,
			Recommendation: "Δ 区间目前只对已标定的 OpenAI 文本型号族成立（期望 Δ=80）；其它家族需先标定再复核。",
		}}
	}
	// 样本资格与「进 verdict 分母」共用同一个判据（显式 usable=true 且 Δ 可读）：
	// 取不到就是没有可判读的样本，不出风险项。注意不能退回 intOf 的 0——那会把
	// 「没有这个数」读成「量到 0」，凭空造出一条「偏低」的指控；反过来把真的 0
	// 当成缺失，又会吞掉一条实测结论。
	delta, ok := tokenDeltaDifferentialDelta(res.Data)
	if !ok {
		return nil
	}
	if delta == expected {
		return nil
	}

	title := "输入 token 差分高于标定值，与宣称型号的分词器不符"
	rec := "标定值：o200k/cl100k 对 80 个 \" apple\" 各计 1 token，期望 Δ=80。建议结合其它探针与多次采样复核。"
	if delta < expected {
		title = "输入 token 差分低于标定值，重复内容疑似未被计入"
		rec = "上游可能截断了输入，或自报的输入 token 不是实数。建议重测并比对该渠道的其它长输入样本。"
	}

	return []Finding{{
		Probe: ProbeTokenDelta, Severity: SeverityMedium, Score: 25,
		Title:          title,
		Evidence:       res.Data,
		Recommendation: rec,
	}}
}

// tokenDeltaCalibration 只列推导得出确切 Δ 的家族：o200k 与 cl100k 对 " apple"
// 同为 1 token ⇒ 标定值一致为 80。其它家族未标定 ⇒ 只提示（Status=not_applicable），
// 不进判定；不能用 applicable=false，否则 BuildReport 会提前 continue 丢掉提示。
var tokenDeltaCalibration = map[string]int{"openai": tokenDeltaRepeats}

func tokenDeltaCalibratedDelta(families []string) (int, bool) {
	if len(families) != 1 { // 无家族 / 多家族 = 歧义，选不出唯一区间
		return 0, false
	}
	expected, ok := tokenDeltaCalibration[families[0]]
	return expected, ok
}

// claimedModelKey 把「用户宣称的型号」（映射前）带进探针。
//
// 家族判定只能有一个来源：BuildReport 用的原型号（modelName / res.Model）。
// 探针拿到的 targetModel 是**映射后**的上游型号，跨家族映射时两边会错位
// （宣称 gpt-4o、渠道映射到 qwen ⇒ 探针说未标定、评分按 openai 判 80）。
type claimedModelKey struct{}

// WithClaimedModel 把请求原型号放进 ctx，供需要家族判定的探针使用。
func WithClaimedModel(ctx context.Context, model string) context.Context {
	return context.WithValue(ctx, claimedModelKey{}, model)
}

func claimedModel(ctx context.Context) string {
	v, _ := ctx.Value(claimedModelKey{}).(string)
	return v
}

// tokenDeltaThreshold 是**旧粗估口径**的告警阈值。
//
// 期望值来自 len(prompt)/4 + 12 的粗估，本身不精确，所以阈值必须宽松：
// 只抓"异常偏高"。轻微偏差属于分词器差异与脚手架附加，是正常的。
//
// 新产出的结果一律走差分口径（见 tokenDeltaDifferentialFinding），这个常量只为
// 兼容历史结果的重放而保留——删掉它会让旧报告读不出结论。
const tokenDeltaThreshold = 200

// ---------------------------------------------------------------- 取值助手
//
// 探针结果走 map[string]any，取值必须防御式：缺字段、类型不符都要
// 安静地退化成零值，绝不允许在审计路径上 panic。

func stringOf(data map[string]any, key string) string {
	if data == nil {
		return ""
	}
	v, _ := data[key].(string)
	return v
}

func boolOf(data map[string]any, key string) bool {
	v, ok := data[key].(bool)
	return ok && v
}

// intOf 取一个整数值。
//
// 为什么要认四种写法而不是只认 int：同一个字段有两个来源——探针刚跑完、进程内构造的
// map[string]any（Go 的 int），以及**历史报告/重放**里由 encoding/json 解出来的 map
// （默认得到 float64，UseNumber 下得到 json.Number）。只认 int 时后两类一律读成 0，
// 于是旧报告里的 delta 变成“0，没超阈值”——一条本来存在的结论被静默吞掉，界面上只剩
// “未发现问题”，比报错更难发现。
//
// 反过来，宁可返回 0（“没有这个数”）也绝不四舍五入/截断：这个值直接参与阈值判定，
// 把 2.7 当成 3、把 2^63 截成某个能装下的负数，都会造出一条本来不存在的结论。所以
// 小数、NaN/±Inf、超出 int 范围的整数、解不开的 json.Number 全部当“取不到”。
//
// intOf 只是 intValueOf 的兼容壳：取不到就退化成 0。
//
// 需要区分「值是 0」和「没有这个数」的调用点不能用它——差分判读就是这种场景：
// 量到的 Δ=0 是要出风险项的实测值，而缺 Δ / Δ 不是整数说明根本没有可判读的样本。
func intOf(data map[string]any, key string) int {
	v, _ := intValueOf(data, key)
	return v
}

// intValueOf 是取值助手的完整形态：返回值，并说明它到底取到没有。
//
// 判据一律落在**原本的表示**上，不靠“先转成 float64 再回头看是不是整数”：
//   - float64 那一格本身能装下 2^53 以内的所有整数，超过 2^53 就只能近似，
//     所以它只能读出它自己真正持有的值（转 int 前后又舍入过一次照样拒）；
//   - json.Number 是文本，必须按词面逐字判读（intFromJSONNumber），
//     绝不能过 Float64——那会先把词面舍入，等判完“是不是整数”时值早就变了。
func intValueOf(data map[string]any, key string) (int, bool) {
	if data == nil {
		return 0, false
	}
	switch v := data[key].(type) {
	case int:
		return v, true
	case int64:
		return intFromInt64(v)
	case float64:
		return intFromFloat64(v)
	case json.Number:
		return intFromJSONNumber(v)
	}
	return 0, false
}

// intBits 是本平台 int 的位宽（32 位上 32<<0、64 位上 32<<1）。
// 浮点转 int 之前用它卡界——越界转换在 Go 里是平台相关的，不能指望它兜底。
const intBits = 32 << (^uint(0) >> 63)

// jsonNumberMaxDigits 是 int64 的十进制位数上限：10^19 > 2^63-1，所以有效位
// 超过 19 位一定装不进 int64，可以提前判越界，不必真去解析。
const jsonNumberMaxDigits = 19

// jsonNumberExpBound 给出解析指数时允许累计到的绝对值上限：**由输入规模决定**，
// 不是凭空拍的绝对数字。
//
// 为什么必须有界：把整数词面还原成十进制要乘 10^k。若照着 "1e1000000000" 去铺零，
// 光那块内存就够把进程拖死。而指数越过「有效位数 + int64 十进制位数」这个界之后，
// 结论已经由位数关系定死——正向必然溢出 int64，负向必然要丢掉比写出来的有效位还多
// 的位（真带小数）。所以越过界只留标记、不再累计：**分配与指数大小无关**。
//
// 为什么不能像旧实现那样拍一个固定上限（曾是 1<<20）：那个绝对界把「长尾零 ÷ 大
// 指数」的精确抵消一起拒了。"1" + N 个 '0' + "e-N" 就是整数 1，N 只受输入长度限制；
// 输入有多大，能接受的指数就该有多大。现在界随 len(text) 增长，这类词面能如实换算。
//
// 返回值由 len(text) 决定（≤ len(text)+19），所以下面按位累计 exp 时不会溢出 int64。
func jsonNumberExpBound(textLen int) int64 {
	return int64(textLen) + jsonNumberMaxDigits
}

// intFromJSONNumber 把 json.Number 的词面按 JSON 数字文法逐字判读成整数。
//
// 为什么不直接用 Number.Int64()/Float64()（review 实证的两个缺陷）：
//   - Int64 只认纯整数字面，"3.0"、"1e3" 这类**整数值**写法也会被拒，于是旧报告
//     里的结论被静默吞掉；
//   - Float64 **先四舍五入再判定**。等判完“是不是整数”时值早就被改过：
//     "9007199254740993.0" 落成 2^53（差 1），"-9223372036854775809" 落成 -2^63
//     ——而 -2^63 恰好就是 int 最小值、能装下，于是「向下舍入后的负溢」被当成
//     合法读数放行。审计里这会凭空伪造出一个“实测 Δ”。
//
// 所以判据只能落在词面上：整数值的小数/指数写法照收且精确换算，带非零小数位的
// 一律拒收，越界（哪怕只差一格）也拒收。全程只做「位数判定 + ≤19 位的整数解析」，
// 不做 10^k 大数展开（见 jsonNumberExpBound）。
//
// 语法按 RFC 8259：-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?。
// 前导零、裸小数点、"+1"、"0x10"、"NaN" 等都不是合法 JSON 数字，一律取不到。
func intFromJSONNumber(n json.Number) (int, bool) {
	text := string(n)
	neg := false
	if strings.HasPrefix(text, "-") {
		neg = true
		text = text[1:]
	}
	if text == "" {
		return 0, false
	}

	// 整数部分：0，或 [1-9][0-9]*（JSON 不允许前导零）。
	end := 0
	switch {
	case text[0] == '0':
		end = 1
	case text[0] >= '1' && text[0] <= '9':
		end = 1
		for end < len(text) && text[end] >= '0' && text[end] <= '9' {
			end++
		}
	default:
		return 0, false
	}
	digits := text[:end]
	rest := text[end:]

	// 小数部分：小数点后至少一位。
	fracDigits := 0
	if rest != "" && rest[0] == '.' {
		fracEnd := 1
		for fracEnd < len(rest) && rest[fracEnd] >= '0' && rest[fracEnd] <= '9' {
			fracEnd++
		}
		if fracEnd == 1 {
			return 0, false // "1." / "1.e3"：小数点后必须有数字
		}
		digits += rest[1:fracEnd]
		fracDigits = fracEnd - 1
		rest = rest[fracEnd:]
	}

	// 指数部分。
	exp := int64(0)
	// expOverflow 表示指数词面越过「输入规模同阶」的界：真实数值不再需要（结论只由
	// 符号决定），所以只记标记，绝不为指数大小去铺零。
	expOverflow := false
	bound := jsonNumberExpBound(len(text))
	if rest != "" && (rest[0] == 'e' || rest[0] == 'E') {
		num := rest[1:]
		expNeg := false
		if num != "" && (num[0] == '+' || num[0] == '-') {
			expNeg = num[0] == '-'
			num = num[1:]
		}
		if num == "" {
			return 0, false
		}
		for i := 0; i < len(num); i++ {
			if num[i] < '0' || num[i] > '9' {
				return 0, false
			}
			// 越过界就不再累计（后续位只为校验语法）。
			if expOverflow {
				continue
			}
			// 先判再加：保证 exp*10+d ≤ bound，累计过程自身不可能溢出 int64。
			if exp > (bound-int64(num[i]-'0'))/10 {
				expOverflow = true
				continue
			}
			exp = exp*10 + int64(num[i]-'0')
		}
		if expNeg {
			exp = -exp
		}
	} else if rest != "" {
		return 0, false // 尾巴上还有别的东西："12abc"、"1.5.2"、"0x10"……
	}

	// 去前导零：从这里开始才算“有效数字”。全部是零时整个词面就是 0
	// （"0" / "-0" / "0.000" / "0e999"），与指数大小无关，所以先判零。
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return 0, true
	}
	if expOverflow {
		// 指数越过「输入规模同阶」的界：正向位数必然超过 19 位（溢出 int64），负向必然
		// 要丢掉比写出来的有效位还多的位（真带小数）。两个方向都不是整数，且都不许
		// 展开 10^k。
		return 0, false
	}

	// value = digits × 10^exp，其中 digits 还带着 fracDigits 位小数。
	exp -= int64(fracDigits)
	if exp < 0 {
		// 负指数：只有要把去掉的那些位正好都是 0 时才可能还是整数。
		drop := -exp
		if drop > int64(len(digits)) {
			return 0, false // 有效位不够被 10^drop 整除 ⇒ 真的带小数
		}
		if strings.Trim(digits[len(digits)-int(drop):], "0") != "" {
			return 0, false // 尾部不全是零 ⇒ 真的带小数（2.7 / 1.50 / 12.34）
		}
		digits = digits[:len(digits)-int(drop)]
		if digits == "" {
			return 0, true
		}
		exp = 0 // 尾部已按 10^drop 除尽
	}

	// 位数先卡一遍（含要补的零）：超过 19 位就直接越界。到这里 exp 已是有界小值，
	// 下面的 strings.Repeat 最多补到 19 位，不会因为指数大而爆内存。
	if int64(len(digits))+exp > jsonNumberMaxDigits {
		return 0, false
	}
	lit := digits + strings.Repeat("0", int(exp))
	if neg {
		lit = "-" + lit
	}
	i, err := strconv.ParseInt(lit, 10, 64)
	if err != nil {
		return 0, false // 19 位以内但仍可能超 MaxInt64（"9223372036854775808"）
	}
	return intFromInt64(i)
}

// intFromInt64 只在值真的装得进 int 时才返回值：装不进就是“取不到”，绝不截断。
func intFromInt64(v int64) (int, bool) {
	i := int(v)
	if int64(i) != v {
		return 0, false
	}
	return i, true
}

// intFromFloat64 只接受“有限的整数值”，并且要求它能原样装进 int。
// 小数、NaN、±Inf、越界一律取不到：审计报里的数字只证明事实，不参与“四舍五入”。
func intFromFloat64(v float64) (int, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) {
		return 0, false
	}
	// 上界按开区间卡：2^(bits-1) 本身已经是越界值（int 的最大值比它小 1），
	// 而 float64 在 64 位上也正好只能表示到这个幂；下界闭区间，-2^(bits-1)
	// 恰好就是 int 最小值本身。
	limit := math.Ldexp(1, intBits-1)
	if v >= limit || v < -limit {
		return 0, false
	}
	i := int(v)
	if float64(i) != v {
		// 过渡到 int 后又被舍入过 => 不是真的装得下。
		return 0, false
	}
	return i, true
}

func floatOf(data map[string]any, key string) (float64, bool) {
	if data == nil {
		return 0, false
	}
	v, ok := data[key].(float64)
	return v, ok
}

func stringSliceOf(data map[string]any, key string) []string {
	v, ok := data[key].([]string)
	if !ok {
		return nil
	}
	return v
}
