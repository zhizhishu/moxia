package assistant

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/relay/balancer"
)

type evidenceChannelRow struct {
	ID      int
	Name    string
	Enabled bool
}

func evidenceLoadChannelRows(ctx context.Context) ([]evidenceChannelRow, error) {
	var rows []evidenceChannelRow
	err := db.GetReadDB().WithContext(ctx).Model(&model.Channel{}).
		Select("id, name, enabled").
		Order("id ASC").
		Find(&rows).Error
	return rows, err
}

func evidenceBuildOverview(ctx context.Context) (Evidence, error) {
	const section = "站点概况"
	if err := evidenceCheckStore(section); err != nil {
		return Evidence{}, err
	}
	channels, err := evidenceLoadChannelRows(ctx)
	if err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	enabled := 0
	for _, ch := range channels {
		if ch.Enabled {
			enabled++
		}
	}
	total := op.StatsTotalGet()
	today := op.StatsTodayGet()
	lines := []string{
		fmt.Sprintf("站点累计：请求 %d 次（成功 %d，失败 %d），费用 %s",
			total.RequestSuccess+total.RequestFailed, total.RequestSuccess, total.RequestFailed,
			evidenceFormatCost(total.InputCost+total.OutputCost)),
		fmt.Sprintf("今日请求：请求 %d 次（成功 %d，失败 %d），费用 %s",
			today.RequestSuccess+today.RequestFailed, today.RequestSuccess, today.RequestFailed,
			evidenceFormatCost(today.InputCost+today.OutputCost)),
		fmt.Sprintf("渠道：共 %d 个，启用 %d 个，停用 %d 个", len(channels), enabled, len(channels)-enabled),
	}
	return Evidence{Title: "站点概况", Lines: lines}, nil
}

func evidenceBuildAudit(ctx context.Context) (Evidence, error) {
	const section = "审查统计"
	if err := evidenceCheckStore(section); err != nil {
		return Evidence{}, err
	}
	report, err := op.RequestAuditCosts(ctx, evidenceAuditDays)
	if err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	var calls, openaiCalls, decisionsCalls, localRuns, replyBlocks, configIncomplete int64
	var blocked, warned int64
	for _, row := range report.Rows {
		calls += row.Calls
		openaiCalls += row.OpenAICalls
		decisionsCalls += row.DecisionsCalls
		localRuns += row.LocalRuns
		replyBlocks += row.ReplyGuardBlocks
		configIncomplete += row.ConfigIncomplete
		blocked += row.Blocked
		warned += row.Warned
	}
	var cloudCost, estimatedCost float64
	var unpricedRounds, unknownRounds int64
	for _, usage := range report.Cloud {
		cloudCost += usage.Cost
		estimatedCost += usage.EstimatedCost
		unpricedRounds += usage.UnpricedRounds
		unknownRounds += usage.UnknownRounds
	}
	lines := []string{
		fmt.Sprintf("近 %d 天审查：调用 %d 次（决策 %d、OpenAI %d、本地运行 %d、回复拦截 %d、配置不完整 %d）",
			evidenceAuditDays, calls, decisionsCalls, openaiCalls, localRuns, replyBlocks, configIncomplete),
		fmt.Sprintf("审查结果：拦截 %d 次，预警 %d 次", blocked, warned),
		fmt.Sprintf("审查费用：平台承担 %s（其中估算 %s；未定价 %d 次，口径未知 %d 次）",
			evidenceFormatCost(cloudCost), evidenceFormatCost(estimatedCost), unpricedRounds, unknownRounds),
		fmt.Sprintf("拦截阶段：本地 %d、OpenAI %d、决策 %d、回复 %d、政策 %d",
			report.BlocksByStage.Local, report.BlocksByStage.OpenAI, report.BlocksByStage.Decisions,
			report.BlocksByStage.Reply, report.BlocksByStage.Policy),
	}
	if len(report.RuleHits) == 0 {
		lines = append(lines, "命中规则：近 7 天无命中")
	} else {
		hits := append([]op.AuditRuleHit(nil), report.RuleHits...)
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].Hits != hits[j].Hits {
				return hits[i].Hits > hits[j].Hits
			}
			return hits[i].RuleID < hits[j].RuleID
		})
		shown := hits
		if len(shown) > evidenceMaxRuleIDs {
			shown = shown[:evidenceMaxRuleIDs]
		}
		parts := make([]string, 0, len(shown))
		for _, hit := range shown {
			id := evidenceSafeLabel(hit.RuleID)
			if id == "" {
				id = "未命名规则"
			}
			parts = append(parts, fmt.Sprintf("%s（命中 %d 次，拦截 %d 次）", id, hit.Hits, hit.Blocks))
		}
		lines = append(lines, "命中规则："+strings.Join(parts, "；"))
		if len(hits) > len(shown) {
			lines = append(lines, fmt.Sprintf("另有 %d 条命中规则未展开。", len(hits)-len(shown)))
		}
	}
	return Evidence{Title: "近期审查费用与命中", Lines: lines}, nil
}

func evidenceBuildChannels(ctx context.Context) (Evidence, error) {
	const section = "渠道状态"
	if err := evidenceCheckStore(section); err != nil {
		return Evidence{}, err
	}
	channels, err := evidenceLoadChannelRows(ctx)
	if err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	type channelIssue struct {
		id    int
		name  string
		state string
	}
	enabledCount, healthy, tripped, riskStop, resting := 0, 0, 0, 0, 0
	var success, failed int64
	issues := make([]channelIssue, 0, len(channels))
	for _, ch := range channels {
		stats := op.StatsChannelGet(ch.ID)
		success += stats.RequestSuccess
		failed += stats.RequestFailed
		if !ch.Enabled {
			issues = append(issues, channelIssue{id: ch.ID, name: ch.Name, state: "已停用"})
			continue
		}
		enabledCount++
		circuit := balancer.SnapshotChannel(ch.ID)
		protection := balancer.ProtectionState(ch.ID)
		switch {
		case circuit.Tripped:
			tripped++
			issues = append(issues, channelIssue{
				id:    ch.ID,
				name:  ch.Name,
				state: fmt.Sprintf("熔断中（剩余约 %d 秒，打开 %d 个 key）", circuit.RemainingSeconds, circuit.OpenKeys),
			})
		case protection.State == model.ChannelProtectionRiskStop:
			riskStop++
			issues = append(issues, channelIssue{id: ch.ID, name: ch.Name, state: "风险停用"})
		case protection.State == model.ChannelProtectionResting:
			resting++
			issues = append(issues, channelIssue{id: ch.ID, name: ch.Name, state: "保护性休息"})
		default:
			healthy++
		}
	}
	sort.SliceStable(issues, func(i, j int) bool { return issues[i].id < issues[j].id })
	lines := []string{
		fmt.Sprintf("渠道：共 %d 个（启用 %d，停用 %d）", len(channels), enabledCount, len(channels)-enabledCount),
		fmt.Sprintf("运行保护：正常 %d 个，熔断中 %d 个，风险停用 %d 个，保护性休息 %d 个", healthy, tripped, riskStop, resting),
		fmt.Sprintf("渠道累计请求：成功 %d 次，失败 %d 次", success, failed),
	}
	if len(channels) == 0 {
		lines = append(lines, "当前没有配置渠道。")
	}
	if len(issues) > 0 {
		lines = append(lines, fmt.Sprintf("需关注渠道（%d 个）：", len(issues)))
		shown := issues
		if len(shown) > evidenceMaxChannelRows {
			shown = shown[:evidenceMaxChannelRows]
		}
		for _, item := range shown {
			name := evidenceSafeLabel(item.name)
			if name == "" {
				name = "未命名渠道"
			}
			lines = append(lines, fmt.Sprintf("- #%d %s：%s", item.id, name, item.state))
		}
		if len(issues) > len(shown) {
			lines = append(lines, fmt.Sprintf("另有 %d 个渠道未展开。", len(issues)-len(shown)))
		}
	}
	return Evidence{Title: "渠道健康汇总", Lines: lines}, nil
}

func evidenceBuildPrompts(ctx context.Context) (Evidence, error) {
	const section = "提示词规则"
	if err := evidenceCheckStore(section); err != nil {
		return Evidence{}, err
	}
	d := db.GetReadDB()
	var total int64
	if err := d.WithContext(ctx).Model(&model.PromptRule{}).Count(&total).Error; err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	var enabled int64
	if err := d.WithContext(ctx).Model(&model.PromptRule{}).Where("enabled = ?", true).Count(&enabled).Error; err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	var rows []model.PromptRule
	if err := d.WithContext(ctx).Model(&model.PromptRule{}).
		Omit("text").
		Order("sort ASC, id ASC").
		Limit(evidenceMaxPromptRows).
		Find(&rows).Error; err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	lines := []string{fmt.Sprintf("提示词规则：共 %d 条（启用 %d，停用 %d）", total, enabled, total-enabled)}
	if total == 0 {
		lines = append(lines, "当前没有提示词规则。")
	} else {
		for _, row := range rows {
			name := evidenceSafeLabel(row.Name)
			if name == "" {
				name = "未命名规则"
			}
			state := "停用"
			if row.Enabled {
				state = "启用"
			}
			lines = append(lines, fmt.Sprintf("- #%d %s：%s，%s，受众%s，作用域%s",
				row.ID, name, state, evidencePromptPositionLabel(row.Position),
				evidencePromptAudienceLabel(row.Audience), evidencePromptScopeLabel(row)))
		}
		if total > int64(len(rows)) {
			lines = append(lines, fmt.Sprintf("另有 %d 条规则未展开。", total-int64(len(rows))))
		}
	}
	lines = append(lines, "仅展示规则元数据，不包含规则正文。")
	return Evidence{Title: "提示词规则摘要", Lines: lines}, nil
}

func evidencePromptPositionLabel(position model.PromptRulePosition) string {
	switch position {
	case model.PromptRulePositionBefore:
		return "前置注入"
	case model.PromptRulePositionAfter:
		return "后置注入"
	default:
		return "位置未知"
	}
}

func evidencePromptAudienceLabel(audience model.PromptAudience) string {
	switch audience {
	case "", model.PromptAudienceAll:
		return "全部"
	case model.PromptAudienceAdminOnly:
		return "仅管理员"
	default:
		return "未知"
	}
}

func evidencePromptScopeLabel(rule model.PromptRule) string {
	parts := make([]string, 0, 5)
	switch rule.PlanMode {
	case "", model.PromptRulePlanModeAll:
	case model.PromptRulePlanModeSelected:
		parts = append(parts, "限定方案")
	default:
		parts = append(parts, "方案范围未知")
	}
	switch rule.ChannelMode {
	case "", model.PromptRuleChannelModeAll:
	case model.PromptRuleChannelModeInclude:
		parts = append(parts, "包含指定渠道")
	case model.PromptRuleChannelModeExclude:
		parts = append(parts, "排除指定渠道")
	default:
		parts = append(parts, "渠道范围未知")
	}
	switch rule.ModelMode {
	case "", model.PromptRuleModelModeAll:
	case model.PromptRuleModelModeSelected:
		parts = append(parts, "限定模型")
	default:
		parts = append(parts, "模型范围未知")
	}
	if len(rule.PlanChannels) > 0 || len(rule.ExcludePlanIDs) > 0 ||
		len(rule.ExcludeChannelIDs) > 0 || len(rule.ExcludePlanChannels) > 0 {
		parts = append(parts, "含方案渠道限定或排除")
	}
	if len(parts) == 0 {
		return "全部"
	}
	return strings.Join(parts, "、")
}

func evidenceBuildDetection(ctx context.Context) (Evidence, error) {
	const section = "检测任务"
	if err := evidenceCheckStore(section); err != nil {
		return Evidence{}, err
	}
	d := db.GetReadDB()
	var total int64
	if err := d.WithContext(ctx).Model(&model.ModelAuditJob{}).Count(&total).Error; err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	var rows []model.ModelAuditJob
	if err := d.WithContext(ctx).Model(&model.ModelAuditJob{}).
		Omit("options_json").
		Order("id DESC").
		Limit(evidenceMaxDetectionJobs).
		Find(&rows).Error; err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	lines := []string{fmt.Sprintf("检测任务：共 %d 个", total)}
	if total == 0 {
		lines = append(lines, "尚无检测任务记录。")
	} else {
		for _, row := range rows {
			channel := evidenceSafeLabel(row.ChannelName)
			if channel == "" {
				channel = "未指定渠道"
			}
			lines = append(lines, fmt.Sprintf("- 任务 #%d：%s，进度 %d/%d，%s，%s，渠道 %s，创建于 %s",
				row.ID, evidenceAuditJobStatusLabel(row.Status), row.Finished, row.Total,
				evidenceAuditJobKindLabel(row.Kind), evidenceAuditTriggerLabel(row.Trigger),
				channel, evidenceFormatTime(row.CreatedAt)))
		}
		if total > int64(len(rows)) {
			lines = append(lines, fmt.Sprintf("另有 %d 个较早任务未展开。", total-int64(len(rows))))
		}
	}
	lines = append(lines, "仅展示任务元数据，不包含检测报告与错误原文。")
	return Evidence{Title: "最近检测任务概况", Lines: lines}, nil
}

func evidenceAuditJobStatusLabel(status string) string {
	switch status {
	case model.AuditJobQueued:
		return "排队中"
	case model.AuditJobRunning:
		return "检测中"
	case model.AuditJobDone:
		return "已完成"
	case model.AuditJobCanceled:
		return "已取消"
	default:
		return "状态未知"
	}
}

func evidenceAuditJobKindLabel(kind string) string {
	switch kind {
	case "", model.AuditKindProbe:
		return "模型检测"
	case model.AuditKindHlwy:
		return "基准对照"
	case model.AuditKindDrift:
		return "漂移检查"
	default:
		return "其他类型"
	}
}

func evidenceAuditTriggerLabel(trigger string) string {
	switch trigger {
	case "manual":
		return "手动触发"
	case "schedule":
		return "定时触发"
	case "":
		return "触发方式未记录"
	default:
		return "其他触发方式"
	}
}

func evidenceBuildLogs(ctx context.Context) (Evidence, error) {
	const section = "请求日志"
	if err := evidenceCheckStore(section); err != nil {
		return Evidence{}, err
	}
	now := time.Now()
	end := int(now.Unix())
	start := int(now.Add(-evidenceLogWindow).Unix())
	counts, err := op.RelayLogSeverityCounts(ctx, &start, &end, nil)
	if err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	queue, err := op.RelayLogQueueHealthGet()
	if err != nil {
		return Evidence{}, evidenceWrapReadError(section, err)
	}
	persistence := "未开启"
	if queue.PersistenceEnabled {
		persistence = "已开启"
	}
	lines := []string{
		fmt.Sprintf("近 24 小时请求：共 %d 条（成功 %d，预警 %d，错误 %d）",
			counts.Total, counts.Success, counts.Warn, counts.Error),
		fmt.Sprintf("日志落库：%s，待落库 %d/%d 条，累计丢弃 %d 条，写入失败 %d 次",
			persistence, queue.PendingCount, queue.PendingCapacity, queue.DroppedTotal, queue.WriteFailureTotal),
	}
	if !queue.PersistenceEnabled {
		lines = append(lines, "日志持久化未开启，以上统计仅来自当前进程内存日志。")
	}
	lines = append(lines, "仅统计状态与严重程度，未读取请求或响应正文。")
	return Evidence{Title: "近期请求健康汇总", Lines: lines}, nil
}
