package op

import (
	"github.com/zhizhishu/octopus/internal/model"
)

// HlwyJobSummary 是 hlwy 对照任务在列表页上的汇总，全部来自那份唯一的报告。
//
// 只搬运报告里已经算好的值：列表一次性渲染几十个任务，在列表路径上重算分数
// 要读回全部快照；两边各算一份还会漂移。
type HlwyJobSummary struct {
	Execution     string           `json:"execution"`
	StopReason    string           `json:"stop_reason,omitempty"`
	Counts        model.HlwyCounts `json:"counts"`
	Sufficiency   string           `json:"sufficiency"`
	Comparability string           `json:"comparability"`
	Scorable      bool             `json:"scorable"`
}

// HlwyJobSummaryOf 从落库报告生成列表汇总；报告不可解析时返回 nil（列表退回旧展示）。
func HlwyJobSummaryOf(raw string) *HlwyJobSummary {
	rep, err := model.ParseHlwyReport(raw)
	if err != nil {
		return nil
	}
	bc := rep.BaselineComparison
	return &HlwyJobSummary{
		Execution:     bc.Execution,
		StopReason:    bc.StopReason,
		Counts:        bc.Counts,
		Sufficiency:   bc.Sufficiency,
		Comparability: bc.Comparability,
		Scorable:      bc.Scorable,
	}
}
