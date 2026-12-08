package fingerprint

import "testing"

// 本文件钉住上游 aa45af3b 之后的两条口径：
//
//  1. requestedNumbers：一条回答里只有"前 expected_count 个合法整数"进入指纹
//     （shared/fingerprint-core.js），建库（builder.ts prepareReferenceRows）与检测两端同口径；
//  2. 采信与诊断看**全量解析**，形态与排名只看**截断段**
//     （shared-detector.ts analyzeSharedOutputs 的 diagnostics / scored 分工）。

// TestRequestedNumbersTruncatesOnlyAboveExpected 逐条核边界：
// 上游是 expectedCount > 0 ? numbers.slice(0, expectedCount) : numbers，
// 也就是"只在真的超出时才截断"，expected<=0 一律不截。
func TestRequestedNumbersTruncatesOnlyAboveExpected(t *testing.T) {
	numbers := []int{7, 12, 355}
	for _, c := range []struct {
		name     string
		expected int
		want     []int
	}{
		{"真的超出才截断", 2, []int{7, 12}},
		{"刚好相等不截断", 3, []int{7, 12, 355}},
		{"期望数量大于解析结果", 355, []int{7, 12, 355}},
		{"expected=0 表示题面没有要求", 0, []int{7, 12, 355}},
		{"expected 为负也不许截", -7, []int{7, 12, 355}},
	} {
		got := requestedNumbers(numbers, c.expected)
		if len(got) != len(c.want) {
			t.Fatalf("%s: 长度不符 got %v want %v", c.name, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("%s: 第 %d 位不符 got %v want %v", c.name, i, got, c.want)
			}
		}
	}
	if got := requestedNumbers(nil, 8); len(got) != 0 {
		t.Fatalf("空解析结果不该截出东西: %v", got)
	}
	if got := requestedNumbers([]int{5}, 1); len(got) != 1 || got[0] != 5 {
		t.Fatalf("expected 等于长度时应原样返回: %v", got)
	}
}

// TestDiagnosticsCountFullParseWhileShapeUsesRequestedNumbers 核两件事：
// 诊断报"写出来多少个"、采信线按全量算；形态用"截断后那一段"。
func TestDiagnosticsCountFullParseWhileShapeUsesRequestedNumbers(t *testing.T) {
	// 前 300 个像模型手写，后 200 个是递增数字（排序过的样子）。
	head := modelLikeZigzag(300, 11)
	text := joinInts(append(append([]int{}, head...), ascendingRange(200)...))
	parsed := ParseNumbers(text)
	if len(parsed) != 500 {
		t.Fatalf("构造自检失败：应有 500 个合法整数，实际 %d", len(parsed))
	}

	// ① 题面要 505 个（> 写出来的 500）：不截断，采信线 = max(80, ceil(505*0.55)) = 278。
	long, err := Analyze([]Output{{Text: text, ExpectedCount: 505}})
	if err != nil {
		t.Fatalf("分析失败: %v", err)
	}
	if d := long.Diagnostics[0]; !d.Accepted || d.ParsedNumbers != 500 || d.MinimumNumbers != 278 {
		t.Fatalf("诊断应按全量解析报数: %+v", d)
	}
	assertShapeSeesSegment(t, long, parsed, parsed)

	// ② 题面只要 310 个：诊断照样报 500（写出来多少报多少），
	// 采信线 = max(80, ceil(310*0.55)) = 171，但形态与排名只用前 310 个。
	short, err := Analyze([]Output{{Text: text, ExpectedCount: 310}})
	if err != nil {
		t.Fatalf("分析失败: %v", err)
	}
	if d := short.Diagnostics[0]; !d.Accepted || d.ParsedNumbers != 500 || d.MinimumNumbers != 171 {
		t.Fatalf("诊断应按全量解析报数: %+v", d)
	}
	assertShapeSeesSegment(t, short, parsed, parsed[:310])

	// ③ 同一段文字，题面要 950 个时采信线 = ceil(950*0.55) = 523 > 500：不采信的原因是
	// "写得不够"，不是"解析不到"——诊断因此必须报 500。
	over, err := Analyze([]Output{{Text: text, ExpectedCount: 950}})
	if err != nil {
		t.Fatalf("分析失败: %v", err)
	}
	if d := over.Diagnostics[0]; d.Accepted || d.ParsedNumbers != 500 || d.MinimumNumbers != 523 {
		t.Fatalf("采信线应按题面数量算: %+v", d)
	}
	if over.Sequence != nil || over.UsedOutputs != 0 || over.Decision != DecisionUnscorable {
		t.Fatalf("没采信任何一条时不该算形态: %+v", over.Sequence)
	}
}

// TestDiagnosticsReadFullParseWhileScoringCutsShort 专挑两种"全量解析"与"截断段"结论不同的输入：
// 截断段短到单独过不了采信线，以及最小值/分布异常只在全量解析里看得到。
func TestDiagnosticsReadFullParseWhileScoringCutsShort(t *testing.T) {
	// ① 题面只要 40 个（低于 80 这个最小采信量）：采信必须看全量解析的 500 个
	// （上游 max(80, ceil(0.55N)) 比的是解析结果，不是截断后的长度）。
	// 若错按截断后的 40 个判，这条会变成 unscorable。
	text := joinInts(modelLikeZigzag(500, 23))
	a, err := Analyze([]Output{{Text: text, ExpectedCount: 40}})
	if err != nil {
		t.Fatalf("分析失败: %v", err)
	}
	if d := a.Diagnostics[0]; !d.Accepted || d.ParsedNumbers != 500 || d.MinimumNumbers != 80 {
		t.Fatalf("采信应按全量解析算: %+v", d)
	}
	if a.UsedOutputs != 1 || a.Decision != DecisionPartial || len(a.Results) != a.ModelCount {
		t.Fatalf("全量过线就该参与排名: decision=%s used=%d 候选=%d", a.Decision, a.UsedOutputs, len(a.Results))
	}

	// ② 前缀 300 个全部 ≥ 200（形态像模型手写），尾巴补一个低位数字 7：
	// 最小值与"分布异常"都按全量解析算，所以 7 必须被看到；只看截断段会误报异常。
	high := make([]int, 301)
	for i := range high {
		if i%2 == 0 {
			high[i] = 205
		} else {
			high[i] = 350
		}
	}
	high[300] = 7
	b, err := Analyze([]Output{{Text: joinInts(high), ExpectedCount: 300}})
	if err != nil {
		t.Fatalf("分析失败: %v", err)
	}
	if d := b.Diagnostics[0]; !d.Accepted || d.ParsedNumbers != 301 || d.MinimumValue != 7 || d.Anomalous {
		t.Fatalf("最小值/异常应按全量解析判定: %+v", d)
	}
	if len(b.AnomalousSamples) != 0 {
		t.Fatalf("尾巴有低位数字就不该标异常: %v", b.AnomalousSamples)
	}
}

// TestRankingScoresOnlyRequestedNumbers 是本次移植的关键回归点：
// 上游把 requestedNumbers(parse(text), expected) 交给 rankSharedNumbers，
// 所以"原文写了 300 个、题面只要 120 个"与"先把原文截到 120 个"必须给出
// 完全相同的排名、候选顺序与置信度。排名若吃全量解析结果，这条立刻红。
func TestRankingScoresOnlyRequestedNumbers(t *testing.T) {
	var long, cut []Output
	for i := 0; i < 3; i++ {
		seq := modelLikeZigzag(300, 101+i)
		long = append(long, Output{Text: joinInts(seq), ExpectedCount: 120})
		cut = append(cut, Output{Text: joinInts(seq[:120]), ExpectedCount: 120})
	}
	a, err := Analyze(long)
	if err != nil {
		t.Fatalf("分析失败: %v", err)
	}
	b, err := Analyze(cut)
	if err != nil {
		t.Fatalf("分析失败: %v", err)
	}
	if a.Decision != DecisionScorable || b.Decision != DecisionScorable {
		t.Fatalf("三条有效回答应判 scorable: %s / %s（%s）", a.Decision, b.Decision, a.Reason)
	}
	if a.Diagnostics[0].ParsedNumbers != 300 || b.Diagnostics[0].ParsedNumbers != 120 {
		t.Fatalf("诊断应各自报全量解析数: %d / %d",
			a.Diagnostics[0].ParsedNumbers, b.Diagnostics[0].ParsedNumbers)
	}
	requireClose(t, "截断后排名分", a.RankingScore, b.RankingScore)
	if a.Prediction != b.Prediction || a.Family != b.Family {
		t.Fatalf("截断不应改变结论: %q/%q vs %q/%q", a.Prediction, a.Family, b.Prediction, b.Family)
	}
	if len(a.Results) != len(b.Results) {
		t.Fatalf("候选数不一致: %d vs %d", len(a.Results), len(b.Results))
	}
	for i := range a.Results {
		if a.Results[i].Model != b.Results[i].Model {
			t.Fatalf("第 %d 名候选不一致: %q vs %q", i+1, a.Results[i].Model, b.Results[i].Model)
		}
		requireClose(t, "候选分", a.Results[i].Score, b.Results[i].Score)
	}
	if a.Probability == nil || b.Probability == nil {
		t.Fatal("三条有效回答应给出置信度")
	}
	requireClose(t, "截断后置信度", *a.Probability, *b.Probability)
}

// TestNearbyPairShareGateRescuesSparseSmallSteps 钉住第三条形态线（上游 aa45af3b 的判定口径）：
// 一串几乎全是大跳、每 12 步才出现一次小步的数字，自相关约 +1、小步占比约 8%
// （前两条线都不过），但跨 1~3 个位置的近邻对只有约 2.7%（过线）→ 应判"像模型手写"。
// 只按老的两条线，这种回答会被误判成脚本输出。
//
// 这段只为形态函数本身服务，取值不限于 1..355（单调上升段放不进那个区间）。
func TestNearbyPairShareGateRescuesSparseSmallSteps(t *testing.T) {
	seq := increasingWalk(320, 12, 150, 5)
	shape := sequenceShape([][]int{seq})
	if shape.Autocorrelation <= sequenceAutocorrelationLimit || shape.SmallStepShare <= sequenceSmallStepLimit {
		t.Fatalf("构造意图是前两条线都不过: ac=%.4f small=%.4f",
			shape.Autocorrelation, shape.SmallStepShare)
	}
	if share := nearbyPairShare(seq); share > sequenceNearbyPairLimit {
		t.Fatalf("近邻对占比应过线: %.4f", share)
	}
	if !shape.ModelLike {
		t.Fatal("近邻对占比过线应判像模型手写")
	}
	// 少于两个数没有"对"：按最不像处理，不给第三条线开后门。
	if share := nearbyPairShare([]int{42}); share <= sequenceNearbyPairLimit {
		t.Fatalf("单个数不该被判成近邻对过线: %.4f", share)
	}
}

// TestParseNumbersKeepsUpstreamDigitClass 钉住解析的数字类：
// 上游是 /\\d+/（只认 ASCII 0-9），全角数字既不算数字也不会切断序列；
// 超长数字串只是"超范围"，同样不切断序列。
func TestParseNumbersKeepsUpstreamDigitClass(t *testing.T) {
	if got := ParseNumbers("１２３ 45 67"); len(got) != 2 || got[0] != 45 || got[1] != 67 {
		t.Fatalf("全角数字应被当作非数字: %v", got)
	}
	if got := ParseNumbers("1 2 123456789012 3 4"); len(got) != 4 || got[3] != 4 {
		t.Fatalf("超长数字只是超范围，不该切断序列: %v", got)
	}
}

// assertShapeSeesSegment 断言形态与 segment 完全一致，并且与全量解析结果可区分，
// 避免"因为构造不出差别而悄悄变成空断言"。
func assertShapeSeesSegment(t *testing.T, a *Analysis, fullParsed, segment []int) {
	t.Helper()
	if a.Sequence == nil {
		t.Fatal("有有效样本却没算形态")
	}
	want := sequenceShape([][]int{segment})
	if a.Sequence.Autocorrelation != want.Autocorrelation ||
		a.Sequence.SmallStepShare != want.SmallStepShare ||
		a.Sequence.ModelLike != want.ModelLike {
		t.Fatalf("形态应只看截断段（%d 个）: got %+v want %+v", len(segment), *a.Sequence, want)
	}
	if len(segment) != len(fullParsed) {
		whole := sequenceShape([][]int{fullParsed})
		if whole.Autocorrelation == want.Autocorrelation && whole.SmallStepShare == want.SmallStepShare {
			t.Fatal("构造无效：截断段与全量的形态必须可区分")
		}
	}
}

// modelLikeZigzag 造一条"像模型手写"的取值序列：高低交替、每次都是大跳，
// 因此 lag-1 自相关接近 -1、小步占比 0，三条形态线都过关。
func modelLikeZigzag(n, seed int) []int {
	out := make([]int, n)
	state := uint32(seed)
	for i := range out {
		state = state*1664525 + 1013904223
		if i%2 == 0 {
			out[i] = 200 + int(state%150) // 200..349
		} else {
			out[i] = 1 + int(state%60) // 1..60
		}
	}
	return out
}

// ascendingRange 造 1..n 的递增数列（n<=355 时全部是合法取值）：排序过的数字样子。
func ascendingRange(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = 1 + i
	}
	return out
}

// increasingWalk 造一条单调上升的序列：每 every 步里一步只走 small，其余走 big。
func increasingWalk(n, every, big, small int) []int {
	out := make([]int, n)
	value := 1
	for i := range out {
		if i > 0 {
			if i%every == 0 {
				value += small
			} else {
				value += big
			}
		}
		out[i] = value
	}
	return out
}
