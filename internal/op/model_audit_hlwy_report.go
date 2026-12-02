package op

import (
	"strings"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify/numberdist"
)

// hlwyRefreshReport 从 raw_numbers 重算全部派生字段。
//
// 每一次落库（初始、预留、落定、收尾、回收）都要走这里，理由很直接：库里任何
// 一份报告都可能变成「最终的那一份」（进程随时可能消失），因此**每一次写入都
// 必须自洽**，而不是等收尾时再补齐。代价是每格多算一次 355 桶分布与最多 7 份
// 分数，相对一次真实上游请求可以忽略。
func hlwyRefreshReport(rep *model.HlwyAuditReport, opts model.HlwyOptions) {
	bc := &rep.BaselineComparison
	rep.Kind = model.AuditKindHlwy
	bc.SchemaVersion = numberdist.SchemaVersion
	bc.AlgorithmVersion = numberdist.AlgorithmVer
	bc.ValidCount = len(bc.RawNumbers)
	bc.ChosenBaselineID = opts.BaselineID
	// 快照只在第一次（报告里还没有快照时）从冻结选项拷进来，之后一律沿用库里那份：
	// 历史证据不能因为「目录变了」而被改写。
	if len(bc.BaselineSnapshots) == 0 && len(opts.Candidates) > 0 {
		snaps := make([]numberdist.Baseline, 0, len(opts.Candidates))
		for _, b := range opts.Candidates {
			snaps = append(snaps, model.HlwySnapshotOf(b))
		}
		bc.BaselineSnapshots = snaps
	}

	comparability := model.HlwyComparabilityIncompatible
	codes := []string{"chosen_baseline_missing"}
	reason := "chosen_baseline_missing"
	matches := []numberdist.ScoreResult{}
	if chosen, ok := opts.ChosenBaseline(); ok {
		comparability, codes = model.HlwyComparability(bc.Conditions, chosen.Conditions)
		if cmp, err := numberdist.Compare(bc.RawNumbers, opts.Candidates, chosen.ID); err != nil {
			// 冻结的候选在入队时逐份校验过，走到这里说明库里的数据坏了：
			// 既不给分，也不谎称两边规则一致。
			comparability = model.HlwyComparabilityIncompatible
			reason = HlwyStopCompareFailed
			if strings.TrimSpace(bc.StopReason) == "" {
				bc.StopReason = HlwyStopCompareFailed
			}
		} else {
			bc.Distribution = cmp.Distribution
			bc.Stats = cmp.Stats
			bc.ValidCount = cmp.ValidCount
			reason = cmp.Reason
			matches = append(matches, cmp.Matches...)
		}
	}
	// 本轮观测到「题目/条件已经不是同一套」时，整轮证据不可比：即使样本够、
	// 基准侧条件未知，也不能给分。类别留在 stop_reason 上随报告落库，
	// 因此崩溃后重算得到同样结论。
	if hlwyInvalidatesEvidence(bc.StopReason) {
		comparability = model.HlwyComparabilityIncompatible
		codes = append(codes, strings.TrimSpace(bc.StopReason))
	}
	bc.Comparability = comparability
	bc.ReasonCodes = codes
	// 不可比的理由优先于“样本不够”：两者处置相反，写成 insufficient_samples
	// 会让人以为多采几次就有分。已经停到证据作废的具体原因上时保留那个原因
	// （compare_failed / prompt_mismatch……）——它不是「采样规则不同」。
	if comparability == model.HlwyComparabilityIncompatible &&
		(reason == "" || reason == "insufficient_samples") {
		reason = model.HlwyReasonIncompatibleProtocol
		if stop := strings.TrimSpace(bc.StopReason); hlwyInvalidatesEvidence(stop) {
			reason = stop
		}
	}
	bc.Scorable = model.HlwyScorable(bc.ValidCount, comparability)
	if !bc.Scorable {
		// 不可评分就绝不下发分数：一份「不兼容但排名第一」的表格
		// 一定会被当成结论看。
		matches = []numberdist.ScoreResult{}
		if strings.TrimSpace(reason) == "" {
			reason = HlwyNotScorableReason(comparability)
		}
	}
	bc.Reason = reason
	bc.Matches = matches
	bc.Sufficiency = model.HlwySufficiency(bc.ValidCount)
	// 顶层 score/verdict/plain 一起从本轮证据复算（必须放在 Scorable/Matches/
	// Sufficiency 都写完之后）：同名官方基准可比时才给判定，其余维持 0/unknown。
	rep.RefreshHlwyVerdict()
}

// hlwyInitialReport 构造领取时的初始报告：计划已知、证据为空。
//
// 它必须此刻就能通过 Validate：这份报告会在崩溃后被回收路径当作终态的起点，
// 一份「要等跑完才自洽」的初始报告等于把一个坏快照留在了库里。
func hlwyInitialReport(res model.ModelAuditResult, opts model.HlwyOptions,
	upstreamModel string, conditions numberdist.Conditions, selfCompare bool) model.HlwyAuditReport {
	rep := model.HlwyAuditReport{
		Kind:           model.AuditKindHlwy,
		RequestedModel: hlwyResultModelName(res),
		UpstreamModel:  strings.TrimSpace(upstreamModel),
		Verdict:        model.HlwyVerdictUnknown,
		BaselineComparison: model.HlwyBaselineComparison{
			Execution:   model.HlwyExecutionSampling,
			Counts:      model.HlwyCounts{PlannedCalls: opts.Samples},
			Conditions:  conditions,
			RawNumbers:  []int{},
			SelfCompare: selfCompare,
		},
	}
	hlwyRefreshReport(&rep, opts)
	return rep
}

// hlwyCanceledReport 给「还没开跑就被取消」的结果造一份初始 canceled 报告。
//
// 第二个返回值 false 表示冻结选项不可用（存量数据坏了）：这时只标 skipped，
// 不伪造报告——一份 counts 全 0 的报告会被当成「跑了但一个都没采到」。
func hlwyCanceledReport(res model.ModelAuditResult, opts model.HlwyOptions) (string, bool) {
	if opts.Samples != model.HlwyDefaultSamples && opts.Samples != model.HlwyMaxSamples {
		return "", false
	}
	if opts.BaselineID == "" || len(opts.Candidates) == 0 {
		return "", false
	}
	if err := opts.Validate(); err != nil {
		return "", false
	}
	rep := model.HlwyAuditReport{
		Kind:           model.AuditKindHlwy,
		RequestedModel: hlwyResultModelName(res),
		UpstreamModel:  strings.TrimSpace(res.UpstreamModel),
		Verdict:        model.HlwyVerdictUnknown,
		BaselineComparison: model.HlwyBaselineComparison{
			Execution:  model.HlwyExecutionCanceled,
			StopReason: "canceled",
			Counts:     model.HlwyCounts{PlannedCalls: opts.Samples},
			Conditions: HlwyUnknownConditions(""),
			RawNumbers: []int{},
		},
	}
	hlwyRefreshReport(&rep, opts)
	if err := rep.Validate(); err != nil {
		return "", false
	}
	out, err := rep.Encode()
	if err != nil {
		return "", false
	}
	return out, true
}
