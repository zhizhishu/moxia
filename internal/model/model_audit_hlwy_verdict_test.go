package model

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"testing"

	"github.com/zhizhishu/moxia/internal/modelverify/numberdist"
)

// hlwyOfficialSuffix 是夹具载荷哈希的前 12 位：numberdist.deriveID 用
// hashHex(raw)[:12] 拼 id，所以 fixture 的 id 后缀与 payload_sha256 必须一致，
// 否则它本来就不是合法内置件。
const hlwyOfficialSuffix = "0123456789ab"

// hlwyOfficialBaseline 组一份「hlwy 官方内置」来源的基准快照，五个字段照抄
// numberdist 生成内置件时的形状：kind=builtin_hlwy、hlwy-builtin:<stem>@<hash12>、
// payload_sha256=hash+填充、source.path=data/hlwy/<stem>.json。
func hlwyOfficialBaseline(t *testing.T, stem string, numbers []int) numberdist.Baseline {
	t.Helper()
	b := hlwyTestBaseline(t, "hlwy-builtin:"+stem+"@"+hlwyOfficialSuffix, "官方 "+stem, numbers)
	b.PayloadSHA256 = hlwyOfficialSuffix + strings.Repeat("0", 52)
	b.Source = numberdist.Source{
		Kind:   numberdist.SourceBuiltin,
		Repo:   "hlwy",
		Commit: "f68c349c85d8d6f0596a5728bc30ebfccd349edc",
		Path:   "data/hlwy/" + stem + ".json",
	}
	if err := ValidateHlwyBaseline(b); err != nil {
		t.Fatalf("官方基准夹具不自洽: %v", err)
	}
	return b
}

// hlwyScoreFor 造一条候选分数：一致率进 overall，其余分项给同量级占位值。
func hlwyScoreFor(id string, overall float64) numberdist.ScoreResult {
	return numberdist.ScoreResult{
		BaselineID: id, Cosine: overall, JSD: 1 - overall, ModeScore: overall, Overall: overall,
	}
}

// hlwyVerdictReport 组一份自洽报告：一致率由调用方指定，其余派生字段
// （分布/统计/充分性/可评分）一律按 raw_numbers 真算，保证能过 Validate。
func hlwyVerdictReport(t *testing.T, numbers []int, requested, upstream string,
	chosen numberdist.Baseline, others []numberdist.Baseline,
	overall map[string]float64) HlwyAuditReport {
	t.Helper()
	counts, err := HlwyBinCounts(numbers)
	if err != nil {
		t.Fatalf("HlwyBinCounts: %v", err)
	}
	var dist [numberdist.DistLength]float64
	for i := range dist {
		dist[i] = float64(counts[i]) / float64(len(numbers))
	}
	snaps := []numberdist.Baseline{HlwySnapshotOf(chosen)}
	matches := []numberdist.ScoreResult{hlwyScoreFor(chosen.ID, overall[chosen.ID])}
	for _, b := range others {
		snaps = append(snaps, HlwySnapshotOf(b))
		matches = append(matches, hlwyScoreFor(b.ID, overall[b.ID]))
	}
	// 真实报告按一致率降序排列；主对照完全可以不是第一名，
	// 所以判定绝不能读 Rank==1 那一行。
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].Overall > matches[j].Overall })
	for i := range matches {
		matches[i].Rank = i + 1
		if i > 0 {
			gap := matches[i-1].Overall - matches[i].Overall
			matches[i].GapToPrevious = &gap
		}
	}
	scorable := HlwyScorable(len(numbers), HlwyComparabilityMatched)
	reason := ""
	if !scorable {
		matches = []numberdist.ScoreResult{}
		reason = "insufficient_samples"
	}
	bc := HlwyBaselineComparison{
		SchemaVersion:    numberdist.SchemaVersion,
		AlgorithmVersion: numberdist.AlgorithmVer,
		Execution:        HlwyExecutionComplete,
		Sufficiency:      HlwySufficiency(len(numbers)),
		Comparability:    HlwyComparabilityMatched,
		ReasonCodes:      []string{},
		Counts: HlwyCounts{
			PlannedCalls: HlwyDefaultSamples,
			StartedSlots: HlwyDefaultSamples,
			Valid:        len(numbers),
			Invalid:      HlwyDefaultSamples - len(numbers),
		},
		RawNumbers:        numbers,
		Conditions:        hlwyTestConditions(),
		BaselineSnapshots: snaps,
		Scorable:          scorable,
		Reason:            reason,
		ValidCount:        len(numbers),
		Distribution:      dist,
		Stats:             numberdist.StatsOf(numbers),
		ChosenBaselineID:  chosen.ID,
		Matches:           matches,
		Quality:           HlwyQuality{StrictInteger: len(numbers)},
	}
	return HlwyAuditReport{
		Kind:               AuditKindHlwy,
		RequestedModel:     requested,
		UpstreamModel:      upstream,
		Verdict:            HlwyVerdictUnknown,
		Plain:              HlwyPlainOf(bc, false),
		BaselineComparison: bc,
	}.Filled()
}

// TestHlwyPercentOfBands 守阈值：档位按原始 Overall 判，两个阈值及其前一个浮点值
// 都必须落在原规则那一档；分数钳进该档，不能出现「92% + 降智」。
func TestHlwyPercentOfBands(t *testing.T) {
	below96 := math.Nextafter(0.96, 0)
	below92 := math.Nextafter(0.92, 0)
	above96 := math.Nextafter(0.96, 1)
	above92 := math.Nextafter(0.92, 1)
	cases := []struct {
		name    string
		overall float64
		score   int
		verdict string
	}{
		{"zero", 0, 0, HlwyVerdictHigh},
		{"low", 0.80, 80, HlwyVerdictHigh},
		{"below_92", 0.9199, 91, HlwyVerdictHigh},
		{"just_below_92", below92, 91, HlwyVerdictHigh}, // 关键：不得升成 medium
		{"at_92", 0.92, 92, HlwyVerdictMedium},
		{"just_above_92", above92, 92, HlwyVerdictMedium},
		{"middle", 0.94, 94, HlwyVerdictMedium},
		{"just_below_96", below96, 95, HlwyVerdictMedium}, // 关键：不得显示成 96%
		{"at_96", 0.96, 96, HlwyVerdictLow},
		{"just_above_96", above96, 96, HlwyVerdictLow},
		{"top", 0.97, 97, HlwyVerdictLow},
		{"one", 1, 100, HlwyVerdictLow},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			score, verdict := hlwyPercentOf(c.overall)
			if score != c.score || verdict != c.verdict {
				t.Fatalf("%v → %d/%q, want %d/%q", c.overall, score, verdict, c.score, c.verdict)
			}
		})
	}
}

// TestHlwyOfficialVerdictGrades 守三档端到端：≥96% 正品、≥92% 少许降智、<92% 降智或偷换。
func TestHlwyOfficialVerdictGrades(t *testing.T) {
	numbers := hlwyTestNumbers(HlwyDefaultSamples, 71)
	cases := []struct {
		name    string
		overall float64
		score   int
		verdict string
		label   string
	}{
		{"at_97", 0.97, 97, HlwyVerdictLow, "正品"},
		{"at_96", 0.96, 96, HlwyVerdictLow, "正品"},
		{"just_below_96", math.Nextafter(0.96, 0), 95, HlwyVerdictMedium, "少许降智"},
		{"at_94", 0.94, 94, HlwyVerdictMedium, "少许降智"},
		{"at_92", 0.92, 92, HlwyVerdictMedium, "少许降智"},
		{"just_below_92", math.Nextafter(0.92, 0), 91, HlwyVerdictHigh, "降智或偷换"},
		{"below_92", 0.80, 80, HlwyVerdictHigh, "降智或偷换"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			official := hlwyOfficialBaseline(t, "deepseek-v4.1-flash-1017", numbers)
			// 另一份内置基准一致率更高：判定必须认 BaselineID，不能读 Rank==1。
			decoy := hlwyOfficialBaseline(t, "gpt-6-astra", hlwyTestNumbers(HlwyDefaultSamples, 72))
			rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 73),
				"vendor/DEEPSEEK-V4.1-FLASH-1017", "deepseek-v4.1-flash-1017",
				official, []numberdist.Baseline{decoy},
				map[string]float64{official.ID: c.overall, decoy.ID: 0.99})
			// 旧状态（0/unknown）即便存在同名官方基准也必须自洽：存量数据照旧可读。
			if err := rep.Validate(); err != nil {
				t.Fatalf("刷新前的 0/unknown 必须仍然合法: %v", err)
			}
			rep.RefreshHlwyVerdict()
			if rep.Score != c.score || rep.Verdict != c.verdict {
				t.Fatalf("score/verdict = %d/%q, want %d/%q",
					rep.Score, rep.Verdict, c.score, c.verdict)
			}
			if !strings.Contains(rep.Plain.Summary, c.label) {
				t.Fatalf("人话里必须点明「%s」: %q", c.label, rep.Plain.Summary)
			}
			if want := fmt.Sprintf("一致率 %d%%", c.score); !strings.Contains(rep.Plain.Summary, want) {
				t.Fatalf("人话里的百分比必须与 score 一致（要 %q）: %q", want, rep.Plain.Summary)
			}
			if err := rep.Validate(); err != nil {
				t.Fatalf("判定后的报告必须自洽: %v", err)
			}
		})
	}
}

// TestHlwyOfficialVerdictDateSuffixedStem 内置文件名自带采集日期，请求型号不带。
func TestHlwyOfficialVerdictDateSuffixedStem(t *testing.T) {
	official := hlwyOfficialBaseline(t, "deepseek-v4.1-flash-1017",
		hlwyTestNumbers(HlwyDefaultSamples, 74))
	rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 75),
		"deepseek-v4.1-flash", "vendor/deepseek-v4.1-flash",
		official, nil, map[string]float64{official.ID: 0.97})
	rep.RefreshHlwyVerdict()
	if rep.Score != 0 || rep.Verdict != HlwyVerdictUnknown {
		t.Fatalf("score/verdict = %d/%q, want 0/%q", rep.Score, rep.Verdict, HlwyVerdictUnknown)
	}
	if err := rep.Validate(); err != nil {
		t.Fatalf("判定后的报告必须自洽: %v", err)
	}
}

// TestHlwyBuiltinStemAcceptsRealBuiltins 正例必须用真件：真实内置件的 id/路径/哈希
// 是 numberdist 自己生成的，夹具造得再像也不能代替它。
func TestHlwyBuiltinStemAcceptsRealBuiltins(t *testing.T) {
	builtins, err := numberdist.LoadBuiltins()
	if err != nil {
		t.Fatalf("LoadBuiltins: %v", err)
	}
	if len(builtins) != numberdist.BuiltinCount {
		t.Fatalf("内置基准 %d 份, want 11", len(builtins))
	}
	for _, b := range builtins {
		stem, ok := hlwyBuiltinStem(b)
		if !ok {
			t.Fatalf("真实内置件 %s（path=%q payload=%q）必须被判为官方基准",
				b.ID, b.Source.Path, b.PayloadSHA256)
		}
		if hlwyModelStem(stem) == "" {
			t.Fatalf("内置件 %s 的文件名归一后为空", b.ID)
		}
	}

	// 端到端：真实内置件作主对照、一致率 97% → 97/low。
	official := builtins[0]
	stem, _ := hlwyBuiltinStem(official)
	rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 76),
		stem, "", official, nil, map[string]float64{official.ID: 0.97})
	// 内置件的采样条件全是 unknown（旧文件没记），真实报告只可能落 unknown 可对照。
	rep.BaselineComparison.Comparability = HlwyComparabilityUnknown
	rep.RefreshHlwyVerdict()
	if rep.Score != 97 || rep.Verdict != HlwyVerdictLow {
		t.Fatalf("score/verdict = %d/%q, want 97/%q", rep.Score, rep.Verdict, HlwyVerdictLow)
	}
	if err := rep.Validate(); err != nil {
		t.Fatalf("判定后的报告必须自洽: %v", err)
	}
}

// TestHlwyOfficialVerdictRejectsFakeBuiltin 守「同名还不够，快照元数据必须真是内置件」。
func TestHlwyOfficialVerdictRejectsFakeBuiltin(t *testing.T) {
	numbers := hlwyTestNumbers(HlwyDefaultSamples, 77)
	mutate := func(f func(*numberdist.Baseline)) numberdist.Baseline {
		b := hlwyOfficialBaseline(t, "deepseek-v4.1-flash", numbers)
		f(&b)
		if err := ValidateHlwyBaseline(b); err != nil {
			t.Fatalf("夹具本身必须自洽: %v", err)
		}
		return b
	}
	cases := map[string]numberdist.Baseline{
		// 同名、同 id 形状，但来源是导入件：不是我们发布的官方基准。
		"same_name_not_builtin": mutate(func(b *numberdist.Baseline) {
			b.Source.Kind = numberdist.SourceImported
		}),
		"wrong_id_prefix": mutate(func(b *numberdist.Baseline) {
			b.ID = "hlwy-import:deepseek-v4.1-flash@" + hlwyOfficialSuffix
		}),
		"no_hash_suffix": mutate(func(b *numberdist.Baseline) {
			b.ID = "hlwy-builtin:deepseek-v4.1-flash"
		}),
		"empty_stem": mutate(func(b *numberdist.Baseline) {
			b.ID = "hlwy-builtin:@" + hlwyOfficialSuffix
		}),
		"short_suffix": mutate(func(b *numberdist.Baseline) {
			b.ID = "hlwy-builtin:deepseek-v4.1-flash@012"
		}),
		"suffix_not_payload": mutate(func(b *numberdist.Baseline) {
			b.ID = "hlwy-builtin:deepseek-v4.1-flash@" + strings.Repeat("f", 12)
		}),
		"empty_path": mutate(func(b *numberdist.Baseline) {
			b.Source.Path = ""
		}),
		"wrong_dir": mutate(func(b *numberdist.Baseline) {
			b.Source.Path = "data/hlwy2/deepseek-v4.1-flash.json"
		}),
		"no_json_ext": mutate(func(b *numberdist.Baseline) {
			b.Source.Path = "data/hlwy/deepseek-v4.1-flash"
		}),
		"other_models_file": mutate(func(b *numberdist.Baseline) {
			b.Source.Path = "data/hlwy/gpt-6-astra.json"
		}),
	}
	for name, fake := range cases {
		t.Run(name, func(t *testing.T) {
			rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 78),
				"deepseek-v4.1-flash", "", fake, nil,
				map[string]float64{fake.ID: 0.97})
			rep.RefreshHlwyVerdict()
			hlwyAssertUnknown(t, rep, "无基线，不评估（没有该型号的 hlwy 官方基准）。")
		})
	}
}

// TestHlwyOfficialVerdictStaysUnknown 守「没有结论时必须说清为什么没有结论」。
func TestHlwyOfficialVerdictStaysUnknown(t *testing.T) {
	official := hlwyOfficialBaseline(t, "deepseek-v4.1-flash",
		hlwyTestNumbers(HlwyDefaultSamples, 81))
	other := hlwyOfficialBaseline(t, "gpt-6-astra", hlwyTestNumbers(HlwyDefaultSamples, 82))

	t.Run("no_official_baseline_for_model", func(t *testing.T) {
		rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 83),
			"qwen-3-max", "qwen-3-max", other, nil,
			map[string]float64{other.ID: 0.99})
		rep.RefreshHlwyVerdict()
		hlwyAssertUnknown(t, rep, "无基线，不评估（没有该型号的 hlwy 官方基准）。")
	})

	t.Run("official_baseline_not_chosen", func(t *testing.T) {
		rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 84),
			"deepseek-v4.1-flash", "", other,
			[]numberdist.Baseline{official},
			map[string]float64{other.ID: 0.99, official.ID: 0.97})
		rep.RefreshHlwyVerdict()
		hlwyAssertUnknown(t, rep, "无基线，不评估（未选用该型号的 hlwy 官方基准）。")
	})

	t.Run("insufficient_samples", func(t *testing.T) {
		rep := hlwyVerdictReport(t, hlwyTestNumbers(numberdist.MinScorable-1, 85),
			"deepseek-v4.1-flash", "", official, nil, nil)
		rep.RefreshHlwyVerdict()
		hlwyAssertUnknown(t, rep, "不足")
	})

	// 每种「不给分」的原因必须说成自己的人话，不能被合并成「采样规则不同」。
	incomparable := []struct {
		name    string
		reason  string
		want    string
		notWant string
	}{
		{"protocol", HlwyReasonIncompatibleProtocol, "不是同一套采样规则", ""},
		{"baseline_missing", HlwyReasonBaselineMissing, "没有可用的对照基准", "不是同一套采样规则"},
		{"compare_failed", HlwyReasonCompareFailed, "对照算分失败", "不是同一套采样规则"},
		{"empty_distribution", "empty_distribution", "没有采到任何有效数字", "不是同一套采样规则"},
		{"unknown_reason", "conditions_changed", "证据不可比", "不是同一套采样规则"},
	}
	for _, c := range incomparable {
		t.Run("incomparable_"+c.name, func(t *testing.T) {
			rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 86),
				"deepseek-v4.1-flash", "", official, nil,
				map[string]float64{official.ID: 0.97})
			bc := &rep.BaselineComparison
			bc.Comparability = HlwyComparabilityIncompatible
			bc.Scorable = false
			bc.Reason = c.reason
			bc.Matches = []numberdist.ScoreResult{}
			rep.RefreshHlwyVerdict()
			hlwyAssertUnknown(t, rep, c.want)
			if c.notWant != "" && strings.Contains(rep.Plain.Summary, c.notWant) {
				t.Fatalf("原因 %q 不能说成「%s」: %q", c.reason, c.notWant, rep.Plain.Summary)
			}
		})
	}

	t.Run("upstream_model_segment", func(t *testing.T) {
		// 请求的是别名，实际发往上游的末段才与官方基准同名。
		rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 87),
			"vendor/wrapper-alias", "deepseek-v4.1-flash", official, nil,
			map[string]float64{official.ID: 0.97})
		rep.RefreshHlwyVerdict()
		if rep.Score != 97 || rep.Verdict != HlwyVerdictLow {
			t.Fatalf("score/verdict = %d/%q, want 97/%q", rep.Score, rep.Verdict, HlwyVerdictLow)
		}
		if err := rep.Validate(); err != nil {
			t.Fatalf("判定后的报告必须自洽: %v", err)
		}
	})
}

// hlwyAssertUnknown 断言「没有判定」：0/unknown、写明原因、且报告自洽。
func hlwyAssertUnknown(t *testing.T, rep HlwyAuditReport, want string) {
	t.Helper()
	if rep.Score != 0 || rep.Verdict != HlwyVerdictUnknown {
		t.Fatalf("score/verdict = %d/%q, want 0/%q", rep.Score, rep.Verdict, HlwyVerdictUnknown)
	}
	if !strings.Contains(rep.Plain.Summary, want) {
		t.Fatalf("人话里必须点明「%s」: %q", want, rep.Plain.Summary)
	}
	if err := rep.Validate(); err != nil {
		t.Fatalf("未判定的报告必须自洽: %v", err)
	}
}

// TestHlwyOfficialVerdictLegacyAndTamper 守两条底线：旧报告永远可读、判定不可手改。
func TestHlwyOfficialVerdictLegacyAndTamper(t *testing.T) {
	official := hlwyOfficialBaseline(t, "deepseek-v4.1-flash",
		hlwyTestNumbers(HlwyDefaultSamples, 91))
	rep := hlwyVerdictReport(t, hlwyTestNumbers(HlwyDefaultSamples, 92),
		"deepseek-v4.1-flash", "", official, nil,
		map[string]float64{official.ID: 0.97})

	// 旧版本存下来的 0/unknown：即便现在有同名官方基准，也必须照旧可读，
	// 而且读回时不得被偷偷改成 97/low（那是在改写历史证据）。
	legacy, err := rep.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	back, err := ParseHlwyReport(legacy)
	if err != nil {
		t.Fatalf("旧报告必须仍可读: %v", err)
	}
	if back.Score != 0 || back.Verdict != HlwyVerdictUnknown {
		t.Fatalf("读回时不得改写判定: %d/%q", back.Score, back.Verdict)
	}

	rep.RefreshHlwyVerdict()
	if rep.Score != 97 || rep.Verdict != HlwyVerdictLow {
		t.Fatalf("刷新后 = %d/%q, want 97/%q", rep.Score, rep.Verdict, HlwyVerdictLow)
	}
	encoded, err := rep.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if _, err := ParseHlwyReport(encoded); err != nil {
		t.Fatalf("判定后的报告必须可读: %v", err)
	}

	// 篡改：顶层 score/verdict 只要与所选匹配行对不上就必须被拒。
	tamper := []struct {
		name   string
		mutate func(*HlwyAuditReport)
	}{
		{"score_off_by_one", func(r *HlwyAuditReport) { r.Score = 96 }},
		{"verdict_downgraded", func(r *HlwyAuditReport) { r.Verdict = HlwyVerdictHigh }},
		{"verdict_unknown_with_score", func(r *HlwyAuditReport) {
			r.Verdict = HlwyVerdictUnknown
			r.Score = 97
		}},
		{"verdict_made_up", func(r *HlwyAuditReport) {
			r.Verdict = "critical"
			r.Score = 0
		}},
		// 改匹配行的一致率而不改顶层：顶层必须跟着那一行走。
		{"match_row_disagrees", func(r *HlwyAuditReport) {
			r.BaselineComparison.Matches[0].Overall = 0.50
		}},
		// 分数越出自己那一档（97% 的低档下限是 96）也要拒绝。
		{"score_outside_band", func(r *HlwyAuditReport) { r.Score = 95 }},
	}
	for _, c := range tamper {
		t.Run(c.name, func(t *testing.T) {
			bad := rep
			// 每个子用例独占一份 matches/snapshots：共享底层数组会让「改一致率」
			// 这条把别的用例污染掉。
			bad.BaselineComparison.Matches =
				append([]numberdist.ScoreResult(nil), rep.BaselineComparison.Matches...)
			bad.BaselineComparison.BaselineSnapshots =
				append([]numberdist.Baseline(nil), rep.BaselineComparison.BaselineSnapshots...)
			c.mutate(&bad)
			if err := bad.Validate(); err == nil {
				t.Fatal("与所选匹配行对不上的 score/verdict 必须被拒绝")
			}
		})
	}
}

func TestHlwySiblingVersionIsNotAnExactVerdict(t *testing.T) {
	n := hlwyTestNumbers(100, 106)
	old := hlwyOfficialBaseline(t, "deepseek-v4.1-flash-1017", n)
	fresh := hlwyOfficialBaseline(t, "deepseek-v4.1-flash-1214", n)
	r := hlwyVerdictReport(t, n, "alias", "vendor/deepseek-v4.1-flash-1214", old,
		[]numberdist.Baseline{fresh}, map[string]float64{old.ID: 0.99, fresh.ID: 0.97})
	r.RefreshHlwyVerdict()
	hlwyAssertUnknown(t, r, "系列")
}
