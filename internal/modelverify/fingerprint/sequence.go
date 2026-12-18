package fingerprint

// 序列形态把关：这串数字像不像模型"手写"的？
//
// 模型凭第一反应写数时，相邻两个数通常跳得很远：相邻自相关明显为负，
// 相差不超过 20 的"小步"很少。脚本生成的随机数没有负自相关，排序过的数字
// 几乎全是小步，打乱顺序的回答两者都不像。中转站若拿脚本凑一串数来糊弄检测，
// 排名器照样会给出一个"最像"的候选——所以排名之前先把这类回答挡掉。
//
// 两条界限取自 lm-detector（MIT）文档公布的参考库统计（按提示环境分组的
// 三条回答组上 99.5% 分位数）。前两条对一类真模型回答偏严：它们 lag-1 信号弱，
// 但跨两三个位置也几乎不选相近的值，所以第三条线拿"近邻对占比低"把它们救回来。
// 三条任意一条合格就算"像模型"（OR）：模型回答可能自相关偏弱，但小步依旧很少，
// 单看一项会冤枉真模型。
//
// 这只是形态筛选，不是来源证明：通过它不等于确认是模型写的，没通过也只是
// "证据不足"，评分层绝不据此定罪。
const (
	sequenceAutocorrelationLimit = -0.23
	sequenceSmallStepLimit       = 0.05
	// sequenceNearbyPairLimit 是第三条线的阈值：跨 1~3 个位置、两数相差 ≤ 20 的数对
	// 占比 ≤ 7% 即算像模型手写（上游 SEQUENCE_LIMITS.nearby_pair_share）。
	sequenceNearbyPairLimit = 0.07
	sequenceSmallStep       = 20
	// sequenceNearbyPairWindow 是近邻对的差值上限，与"小步"窗口同为 20（上游两处都写 20）。
	sequenceNearbyPairWindow = 20
	// sequenceNearbyPairLags 是近邻对统计的最大滞后（lag 1..3）。
	sequenceNearbyPairLags = 3
)

// SequenceShape 是有效回答的序列形态（各项取有效回答的中位数）。
type SequenceShape struct {
	Autocorrelation float64 `json:"autocorrelation"`
	SmallStepShare  float64 `json:"small_step_share"`
	ModelLike       bool    `json:"model_like"`
}

// sequenceShape 计算一组有效回答的形态。调用方保证 sequences 非空。
//
// 输入是每条回答**截断后**的那一段（见 requestedNumbers）：上游 analyzeSharedOutputs
// 把 requestedNumbers 的结果交给 sequenceShape，与排名看到的是同一份数字。
func sequenceShape(sequences [][]int) SequenceShape {
	return sequenceShapeWithDetector(sequences, false)
}

func sequenceShapeWithDetector(sequences [][]int, shortlist bool) SequenceShape {
	limit := sequenceNearbyPairLimit
	if shortlist {
		limit = 0.08
	}
	autos := make([]float64, 0, len(sequences))
	smalls := make([]float64, 0, len(sequences))
	nearbys := make([]float64, 0, len(sequences))
	for _, seq := range sequences {
		a, s := shapeOf(seq)
		autos = append(autos, a)
		smalls = append(smalls, s)
		nearbys = append(nearbys, nearbyPairShare(seq))
	}
	shape := SequenceShape{Autocorrelation: median(autos), SmallStepShare: median(smalls)}
	shape.ModelLike = passesShape(shape.Autocorrelation, shape.SmallStepShare, median(nearbys), limit)
	return shape
}

// nearbyPairShare 是 lag 1、2、3 上"两数相差不超过 20"的数对占比（每对只计一次）。
//
// 和另两项一样是"值低才像模型"：有些模型虽然 lag-1 信号弱，跨两三个位置也
// 很少选相近的值（占比低），这一项过线就不算脚本输出。
// 少于两个数时没有数对：上游是 0/0 = NaN，`NaN <= 0.07` 为假，第三条线不通过；
// 这里返回 1，判定与上游相同。
func nearbyPairShare(seq []int) float64 {
	if len(seq) < 2 {
		return 1
	}
	near, pairs := 0, 0
	for lag := 1; lag <= sequenceNearbyPairLags; lag++ {
		for i := lag; i < len(seq); i++ {
			step := seq[i] - seq[i-lag]
			if step <= sequenceNearbyPairWindow && step >= -sequenceNearbyPairWindow {
				near++
			}
			pairs++
		}
	}
	return float64(near) / float64(pairs)
}

// shapeOf 返回单条序列的 lag-1 自相关与小步占比。
//
// 自相关 = mean((x[i+1]-m)(x[i]-m)) / var(x)；方差为 0（全是同一个数）时记 1，
// 等于"最不像模型"。少于两个数时没有步长，也按最不像处理。
func shapeOf(seq []int) (autocorrelation, smallStepShare float64) {
	if len(seq) < 2 {
		return 1, 1
	}
	values := float64s(seq)
	m := meanOf(values)
	variance := 0.0
	for _, v := range values {
		variance += (v - m) * (v - m)
	}
	variance /= float64(len(values))

	products := 0.0
	small := 0
	for i := 0; i+1 < len(values); i++ {
		products += (values[i+1] - m) * (values[i] - m)
		step := seq[i+1] - seq[i]
		if step < 0 {
			step = -step
		}
		if step <= sequenceSmallStep {
			small++
		}
	}
	steps := float64(len(values) - 1)
	if variance == 0 {
		autocorrelation = 1
	} else {
		autocorrelation = (products / steps) / variance
	}
	return autocorrelation, float64(small) / steps
}

// anomalousMinimum：一条回答里最小的有效整数都不低于它，说明取值整体挤在区间上段。
// 这种分布多由提示词引起（换题后通常消失），排名不可靠，要单独提示。
const anomalousMinimum = 200

func minimumOf(seq []int) int {
	if len(seq) == 0 {
		return 0
	}
	low := seq[0]
	for _, v := range seq[1:] {
		if v < low {
			low = v
		}
	}
	return low
}

func passesShape(auto, small, near, nearbyLimit float64) bool {
	return auto <= sequenceAutocorrelationLimit || small <= sequenceSmallStepLimit || near <= nearbyLimit
}
