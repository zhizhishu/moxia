package audit

import (
	"context"
	"encoding/json"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify/behavior"
	"github.com/zhizhishu/octopus/internal/op"
)

type LatestItem struct {
	model.ModelAuditResult
	Chip      string   `json:"chip"`
	ChipLabel string   `json:"chip_label"`
	Headline  string   `json:"headline,omitempty"`
	Summary   string   `json:"summary,omitempty"`
	Points    []string `json:"points,omitempty"`
}

func PresentLatest(rows []model.ModelAuditResult) []LatestItem {
	// 附带芯片档位 + 人话，前端不用再猜。
	out := make([]LatestItem, 0, len(rows))
	for _, r := range rows {
		chip := behavior.ChipForResult(r.Status, r.Verdict)
		it := LatestItem{
			ModelAuditResult: r,
			Chip:             string(chip),
			ChipLabel:        behavior.ChipLabel(chip),
		}
		if r.Report != "" {
			var view behavior.ViewReport
			if json.Unmarshal([]byte(r.Report), &view) == nil {
				// 数据源 op.ModelAuditLatestByChannel 已做过退役清洗；这里对解析结果
				// 再过一遍是防御性的（同函数幂等）。
				view = behavior.SanitizeLegacyViewReport(view)
				it.Headline = view.Plain.Headline
				it.Summary = view.Plain.Summary
				for _, f := range view.Findings {
					if f.Score <= 0 {
						continue // 0 分提示（如未标定的用量差分）不上 tip 的待复核点
					}
					line := f.Title
					if f.PlainEvidence != "" {
						line = f.PlainEvidence
					}
					it.Points = append(it.Points, line)
					if len(it.Points) >= 3 {
						break
					}
				}
			}
		}
		if it.Headline == "" && r.Status == model.AuditResultFailed {
			it.Headline = "检测失败"
			if r.ErrorMsg != "" {
				it.Points = []string{r.ErrorMsg}
			}
		}
		out = append(out, it)
	}
	return out
}

func ProbePlan(ctx context.Context, channelID int, modelName string) map[string]any {
	protocol := "openai-chat"
	if channelID > 0 {
		if ch, err := op.ChannelGet(channelID, ctx); err == nil {
			protocol = op.AuditProbeProtocol(ch.Type)
		}
	}
	plan := behavior.PlanFor(protocol, modelName)
	return map[string]any{
		"protocol": protocol,
		"model":    modelName,
		"probes":   plan,
		"quick": map[string]any{
			"ids":      behavior.QuickProbeIDs(),
			"requests": behavior.SumPlannedRequests(plan, behavior.QuickProbeIDs()),
		},
		"full": map[string]any{
			"ids":      behavior.FullProbeIDs(),
			"requests": behavior.SumPlannedRequests(plan, behavior.FullProbeIDs()),
		},
	}
}
