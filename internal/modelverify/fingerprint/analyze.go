package fingerprint

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
)

// Output 是一条回答（原文 + 期望数量 + 结束原因/思考用量）。
type Output struct {
	Text          string
	ExpectedCount int
	// FinishReason 是上游给的结束原因（stop / length ...）。
	// length 且正文没有可用内容时，样本无效的原因是"输出额度被吃光"，
	// 不是模型拒答——这两种情况对用户的含义完全不同。
	FinishReason string
	// ContentFromReasoning 标记 Text 原本是从 reasoning_content 回落的：
	// 回落的正文不是"凭第一反应取值"的样本（探针层已把 Text 清空），
	// 判定层据此解释这条为什么没用上。
	ContentFromReasoning bool
	// ReasoningTokens 是上游自报的思考用量（上游没报为 0）。
	ReasoningTokens int
}

// Diagnostic 是每条回答的解析体检，用于向用户解释"为什么这条没用上"。
type Diagnostic struct {
	Index          int  `json:"index"`
	ParsedNumbers  int  `json:"parsed_numbers"`
	MinimumNumbers int  `json:"minimum_numbers"`
	Accepted       bool `json:"accepted"`
	// MinimumValue 是这条回答里最小的有效整数（没有整数时为 0）。
	MinimumValue int `json:"minimum_value"`
	// Anomalous：有效整数全都 ≥ 200，分布异常，这条样本不可靠。
	Anomalous bool `json:"anomalous"`
	// Reason 是这条回答没用上的直接原因（空表示按常规解析口径判定）。
	// 只在有专门结论时填，例如思考把输出额度吃光。
	Reason string `json:"reason,omitempty"`
}

// Candidate 是一个候选模型的排名结果。
type Candidate struct {
	Model       string   `json:"model"`
	DisplayName string   `json:"display_name"`
	Family      string   `json:"family"`
	FamilyName  string   `json:"family_name"`
	Score       float64  `json:"score"`
	Probability *float64 `json:"probability"`
}

// Decision 取值，语义与上游一致。
const (
	// DecisionScorable 三条回答都有效，给了完整排名。
	DecisionScorable = "scorable"
	// DecisionPartial 有效回答不足三条，只有排名、没有置信度。
	DecisionPartial = "partial"
	// DecisionUnscorable 有效回答太少，连排名都不该给。
	DecisionUnscorable = "unscorable"
	// DecisionNotModel 序列形态不像模型手写（像脚本生成、排序或打乱），不给排名。
	// 这是"证据不足"，不是"造假"：形态筛选不能证明数字的来源。
	DecisionNotModel = "not_model"
)

// ScoreMode 取值，说明本次排名实际走的打分路径（探针/报告据此区分量纲）。
const (
	// ScoreModeFirstPassOnly 是当前构建没有短名单核时的降级：只跑首排、不给概率。
	ScoreModeFirstPassOnly = "first_pass_only"
	// ScoreModeFirstPass 是首排路径（有效回答不足三条，或检测器没有短名单数据）。
	ScoreModeFirstPass = "first_pass"
	// ScoreModeShortlist 是原生 Go 0.4 短名单重排路径；具体版本见 Analysis.RerankVersion。
	ScoreModeShortlist = "shortlist_0.4"
)

// 判定原因文案。
//
// 有些模型（GLM / DeepSeek 等）默认开着思考，探针虽然要求关思考，上游也可能
// 直接无视。推理把单题 4096 的输出额度用完后，正文要么是空的、要么被 length
// 截断——这类样本的分布本来就不可比。以前这种情况只报一句"证据不足"，用户
// 看不出原因，也就想不到"去把这个渠道的思考关掉"，所以判定层要分开说。
const (
	// thinkingBudgetSample 是单题层面的原因：这题的输出额度被思考吃光了。
	thinkingBudgetSample = "思考吃光输出额度"
	// thinkingBudgetConclusion 是全部或多数题都因此无效时的结论：能做的是去关思考。
	thinkingBudgetConclusion = "上游开着思考，把输出额度吃光，指纹无法判断；请确认该渠道能关思考"
)

// Analysis 是一次指纹检测的完整结论。
type Analysis struct {
	ScoreMode string `json:"score_mode,omitempty"`
	// RerankVersion 是检测器使用的短名单版本：0 无短名单，1 旧版（rerank_tau），2 含 transition（transition_tau）。
	RerankVersion   int         `json:"rerank_version,omitempty"`
	Decision        string      `json:"decision"`
	Prediction      string      `json:"prediction"`
	PredictionName  string      `json:"prediction_name"`
	Family          string      `json:"family_prediction"`
	FamilyName      string      `json:"family_prediction_name"`
	Results         []Candidate `json:"results"`
	RankingScore    float64     `json:"ranking_score"`
	Probability     *float64    `json:"probability"`
	ProbabilityNote string      `json:"probability_scope"`
	// CalibrationTau 是本次概率使用的温度；没有概率时为 0。
	CalibrationTau float64      `json:"calibration_tau,omitempty"`
	UsedOutputs    int          `json:"used_outputs"`
	Diagnostics    []Diagnostic `json:"diagnostics"`
	// Reason 是给用户看的一句话解释（为何不足/为何没概率）。
	Reason string `json:"reason"`
	// ReferenceBuiltAt 暴露参考库版本，方便判断结论是否已经过时。
	ReferenceBuiltAt string `json:"reference_built_at"`
	// Sequence 是有效回答的序列形态；没有有效回答时为 nil。
	Sequence *SequenceShape `json:"sequence,omitempty"`
	// AnomalousSamples 是分布异常的回答下标（从 0 起）。
	AnomalousSamples []int `json:"anomalous_samples,omitempty"`
	// ModelCount 是参考库里的候选总数。
	ModelCount int `json:"model_count"`
}

// minimumAccepted 是单条回答被采信所需的最少整数个数。
//
// 上游规则：max(80, ceil(0.55 * 期望数量))。设下限是为了挡掉"拒绝作答"和
// "半截被截断"——这类回答的分布根本不可比，拿去算会污染排名。
func minimumAccepted(expected int) int {
	floor := int(math.Ceil(float64(expected) * 0.55))
	if floor < 80 {
		return 80
	}
	return floor
}

// withBudgetConclusion 把"上游开着思考把额度吃光"这句提示放在结论最前面，后面
// 接这条分支自己的解释。两句都得留：提示告诉用户下一步能做什么（去关思考），
// 解释说明这次到底卡在哪一步（形态不像模型手写 / 只够排一条名）。
func withBudgetConclusion(explanation string) string {
	if explanation == "" {
		return thinkingBudgetConclusion
	}
	return thinkingBudgetConclusion + "；" + explanation
}

// Analyze 执行完整推理：解析 → 校验 → 排名 → 校准 → 出结论。
func Analyze(outputs []Output) (*Analysis, error) {
	return AnalyzeContext(context.Background(), outputs)
}

func AnalyzeContext(ctx context.Context, outputs []Output) (*Analysis, error) {
	det, err := LoadDetector()
	if err != nil {
		return nil, err
	}
	models, err := LoadModels()
	if err != nil {
		return nil, err
	}
	// 库与检测器必须配套：上游把这条做成硬校验，因为错配的库会让排名
	// 完全失去意义，而且错得很隐蔽——照样给出一个"最像"的答案。
	if models.BuiltAt != det.BankBuiltAt || models.ReferenceSHA256 != det.SourceReferenceSHA256 {
		return nil, fmt.Errorf("参考库与检测器不配套：库 %q / 检测器 %q", models.BuiltAt, det.BankBuiltAt)
	}
	if len(models.Models) != len(det.ModelIDs) {
		return nil, fmt.Errorf("参考库模型数 %d 与检测器 %d 不一致", len(models.Models), len(det.ModelIDs))
	}
	for i, m := range models.Models {
		if m.ID != det.ModelIDs[i] || m.ResponseCount != det.ResponseCounts[i] {
			return nil, fmt.Errorf("参考库第 %d 个模型与检测器不一致", i)
		}
	}

	parsed := make([]([]int), len(outputs))
	diagnostics := make([]Diagnostic, len(outputs))
	// usable 存的是被采信回答**截断后**的那一段（见 requestedNumbers），不是全量解析结果：
	// 形态判断与排名只看这一段，与建库端看到的参考回答同口径。
	// 全量解析数只进诊断，也只用它判"这条回答算不算数"。
	usable := make([][]int, 0, len(outputs))
	budgetHits := 0
	for i, o := range outputs {
		minimum := minimumAccepted(o.ExpectedCount)
		// 命中条件三条之一：到了输出上限，且（正文空 / 正文来自思维链回落 /
		// 上游报了思考用量）。这时正文要么是空的、要么是半截，分布不可比，
		// 解析没有意义；记下原因后跳过——题号与最低整数数保留，供小卡展示。
		if o.FinishReason == "length" && (strings.TrimSpace(o.Text) == "" ||
			o.ContentFromReasoning || o.ReasoningTokens > 0) {
			diagnostics[i] = Diagnostic{Index: i, MinimumNumbers: minimum, Reason: thinkingBudgetSample}
			budgetHits++
			continue
		}
		nums := ParseNumbers(o.Text)
		// 采信与否看**写出来的**个数（上游同口径：diagnostics 数原文），
		// 但排名与形态只看前 ExpectedCount 个——两件事不能混。
		accepted := len(nums) >= minimum
		parsed[i] = nums
		diagnostics[i] = Diagnostic{
			Index:          i,
			ParsedNumbers:  len(nums),
			MinimumNumbers: minimum,
			Accepted:       accepted,
		}
		if accepted {
			usable = append(usable, requestedNumbers(nums, o.ExpectedCount))
		}
		if len(nums) > 0 {
			diagnostics[i].MinimumValue = minimumOf(nums)
			diagnostics[i].Anomalous = diagnostics[i].MinimumValue >= anomalousMinimum
		}
	}

	base := &Analysis{
		RerankVersion:    det.rerankVersion(),
		UsedOutputs:      len(usable),
		Diagnostics:      diagnostics,
		ReferenceBuiltAt: det.BankBuiltAt,
		ModelCount:       len(det.ModelIDs),
	}
	for _, d := range diagnostics {
		if d.Anomalous {
			base.AnomalousSamples = append(base.AnomalousSamples, d.Index)
		}
	}

	// 多数题都是"思考吃光输出额度"：这是用户能动手改的一件事（去关思考），
	// 必须写进结论，不能让它沉成一句笼统的"证据不足"。
	budgetExhausted := budgetHits*2 > len(outputs)

	if len(usable) == 0 {
		base.Decision = DecisionUnscorable
		base.Reason = "没有一条回答含足够多的合法整数，无法比对"
		if budgetExhausted {
			// 全部题都是被思考吃光的，"整数不够"只是症状，换成能照着做的提示。
			base.Reason = thinkingBudgetConclusion
		}
		return base, nil
	}

	// 排名之前先看形态：脚本凑出来的数字照样能排出一个"最像"的候选，
	// 那种排名只会误导人。形态与排名都用截断后的 usable（见 requestedNumbers）。
	shape := sequenceShapeWithDetector(usable, len(det.Rerank) > 0)
	base.Sequence = &shape
	if !shape.ModelLike {
		base.Decision = DecisionNotModel
		base.Reason = "回答不像模型手写：相邻数字的变化方式更像脚本生成、排序或打乱过的数字，未生成排名"
		if budgetExhausted {
			// 多数题其实是被思考吃光了额度，形态把关只来得及看剩下的那条。
			// 判定仍是 not_model、仍不给排名，但结论要先给关思考提示、再补
			// 形态解释：只说"不像模型手写"，用户会以为这就是模型的原样回答。
			base.Reason = withBudgetConclusion(base.Reason)
		}
		return base, nil
	}

	if len(outputs) > 3 {
		base.Decision = DecisionUnscorable
		base.Reason = "校准仅适用于恰好三条回答"
		return base, nil
	}
	var ranking []float64
	hasShortlist := len(det.Rerank) > 0
	missingKernel := len(usable) == 3 && hasShortlist && adjustShortlist == nil
	if missingKernel {
		base.ScoreMode = ScoreModeFirstPassOnly
		ranking, err = baseRank(usable, det)
	} else {
		ranking, err = rankNumbersContext(ctx, usable, det)
		base.ScoreMode = ScoreModeFirstPass
		if len(usable) == 3 && hasShortlist {
			base.ScoreMode = ScoreModeShortlist
		}
	}
	if err != nil {
		return nil, err
	}
	var probabilities []float64
	if len(usable) == 3 && !missingKernel {
		probabilities = Calibrate(ranking, det)
		if probabilities != nil {
			if tau, ok := det.rankingTemperature(); ok {
				base.CalibrationTau = tau
			}
		}
	}

	order := make([]int, len(det.ModelIDs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		return ranking[order[a]] > ranking[order[b]]
	})

	results := make([]Candidate, 0, len(order))
	for _, idx := range order {
		m := models.Models[idx]
		c := Candidate{
			Model:       det.ModelIDs[idx],
			DisplayName: m.DisplayName,
			Family:      m.Family,
			FamilyName:  m.FamilyName,
			Score:       ranking[idx],
		}
		if probabilities != nil {
			p := probabilities[idx]
			c.Probability = &p
		}
		results = append(results, c)
	}

	best := results[0]
	base.Results = results
	base.Prediction = best.Model
	base.PredictionName = best.DisplayName
	base.Family = best.Family
	base.FamilyName = best.FamilyName
	base.RankingScore = best.Score

	if len(usable) < 3 || probabilities == nil {
		base.Decision = DecisionPartial
		if len(usable) < 3 {
			base.Reason = fmt.Sprintf("只有 %d 条有效回答，给出的是排名而非置信度", len(usable))
			if budgetExhausted {
				// 排名照给、置信度照旧不给；"为什么只剩一条"要说出来。
				base.Reason = withBudgetConclusion(base.Reason)
			}
		} else if missingKernel {
			base.Reason = "三条样本已收到，当前构建仅有首排；未运行完整重排，不给概率或风险分"
		} else {
			base.Reason = "校准参数与当前检测器不匹配，只给排名不给置信度"
		}
		return base, nil
	}

	base.Decision = DecisionScorable
	base.Probability = best.Probability
	base.ProbabilityNote = "reference-closed-set"
	base.Reason = "置信度是参考库内的闭集相对概率，不包含库外模型；排名靠前只说明最像，不代表正品证明"
	return base, nil
}

// DistanceHint 给出前两名之间的分差，供判定"这次结论有多可信"。
//
// 分差小意味着"这两个模型都说得通"，此时任何斩钉截铁的结论都是过度解读。
// 返回 nil 表示候选不足两名。
func DistanceHint(results []Candidate) *float64 {
	if len(results) < 2 {
		return nil
	}
	gap := results[0].Score - results[1].Score
	return &gap
}
