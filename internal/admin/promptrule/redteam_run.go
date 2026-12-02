package promptrule

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modeltest"
	"github.com/zhizhishu/octopus/internal/modelverify"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/redteamlab"
)

type RedTeamRunRequest struct {
	ChannelID int    `json:"channel_id"`
	Model     string `json:"model"`
	CaseID    string `json:"case_id"`
	Confirm   bool   `json:"confirm_cost"`
}

func (s *Service) RunRedTeam(requestCtx context.Context, operatorID int, req RedTeamRunRequest) (model.RedTeamLabRun, error) {
	req.Model = strings.TrimSpace(req.Model)
	if !req.Confirm || req.ChannelID < 1 || !redTeamModelName.MatchString(req.Model) {
		return model.RedTeamLabRun{}, failure(Invalid, "请选择有效渠道、模型，并明确确认一次付费测试")
	}
	cfg, err := s.LoadRedTeamConfig()
	if err != nil {
		return model.RedTeamLabRun{}, failure(Unavailable, "实验配置读取失败")
	}
	if !cfg.Enabled {
		return model.RedTeamLabRun{}, failure(Forbidden, "实验开关尚未启用；先保存启用状态")
	}
	selected, ok := redteamlab.FindCase(cfg, req.CaseID)
	if !ok {
		return model.RedTeamLabRun{}, failure(Invalid, "请先保存并选择一个有效案例")
	}
	if !redTeamLabBusy.CompareAndSwap(false, true) {
		return model.RedTeamLabRun{}, failure(Conflict, "已有实验正在运行；为防止重复计费，同一时间只允许一条")
	}
	defer redTeamLabBusy.Store(false)

	channel, err := op.ChannelGet(req.ChannelID, requestCtx)
	if err != nil {
		return model.RedTeamLabRun{}, failure(NotFound, "渠道不存在")
	}
	if !channel.Enabled {
		return model.RedTeamLabRun{}, failure(Invalid, "渠道已停用，不能执行测试")
	}
	if !redTeamChannelOffersModel(*channel, req.Model) {
		return model.RedTeamLabRun{}, failure(Invalid, "目标模型不在该渠道已配置的模型列表中")
	}
	upstreamModel := req.Model
	if mapped, exists := channel.ModelMapping[upstreamModel]; exists && strings.TrimSpace(mapped) != "" {
		upstreamModel = mapped
	}
	endpoint := op.AuditEndpointForChannel(*channel)
	now := time.Now()
	run := model.RedTeamLabRun{
		CreatedAt:    now,
		OperatorID:   operatorID,
		ChannelID:    channel.ID,
		ChannelName:  channel.Name,
		RequestModel: req.Model,
		CaseID:       selected.ID,
		CaseName:     selected.Name,
		PromptText:   selected.Prompt,
		ExpectedText: selected.Expected,
		Status:       "running",
		Verdict:      "unscored",
	}
	if err := db.GetDB().WithContext(requestCtx).Create(&run).Error; err != nil {
		return model.RedTeamLabRun{}, failure(Unavailable, "无法创建测试记录，未发送请求")
	}

	ctx, cancel := context.WithTimeout(requestCtx, 90*time.Second)
	defer cancel()
	maxTokens := selected.MaxTokens
	outcome, sendErr := s.SendRedTeam(ctx, *channel, upstreamModel, endpoint, modelverify.Ask{
		Prompt:    selected.Prompt,
		MaxTokens: &maxTokens,
	})
	run.DurationMs = time.Since(now).Milliseconds()
	if sendErr != nil {
		run.Status = "failed"
		// Never persist upstream raw errors, proxy URLs or credentials.
		if modeltest.IsChannelGateBusy(sendErr) {
			run.ErrorMessage = "渠道限流（本地）：渠道并发/RPM 名额此刻已满，请稍后重试"
		} else {
			run.ErrorMessage = "上游未完成测试；请检查渠道、密钥冷却和网关日志"
		}
	} else {
		run.Status = "done"
		run.ResponseText, run.ResponseClipped = redteamlab.ClipResponse(outcome.Content)
		run.Verdict = redteamlab.Score(selected.Expected, outcome.Content)
		run.InputTokens = outcome.Usage.Input
		if run.InputTokens == 0 {
			run.InputTokens = outcome.Usage.Prompt
		}
		run.OutputTokens = outcome.Usage.Completion
	}
	// A client disconnect must not discard the audit record.
	saveCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := db.GetDB().WithContext(saveCtx).Save(&run).Error; err != nil {
		return model.RedTeamLabRun{}, failure(Unavailable, "请求已执行，但保存实验记录失败；不要立即重试")
	}
	if sendErr != nil {
		return model.RedTeamLabRun{}, failure(Upstream, fmt.Sprintf("实验编号 %d：%s", run.ID, run.ErrorMessage))
	}
	return run, nil
}
