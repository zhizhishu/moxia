package promptrule

import (
	"context"
	"encoding/json"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/redteamlab"
)

func (s *Service) LoadRedTeamConfig() (redteamlab.Config, error) {
	raw, err := op.SettingGetString(model.SettingKeyRedTeamLabConfig)
	if err != nil {
		// Missing settings must never imply auto-run.
		return redteamlab.Config{Enabled: false, Cases: []redteamlab.Case{}}, nil
	}
	return redteamlab.Parse(raw)
}

func (s *Service) GetRedTeamConfig() (redteamlab.Config, error) {
	cfg, err := s.LoadRedTeamConfig()
	if err != nil {
		return redteamlab.Config{}, failure(Unavailable, "保存的实验配置无法读取")
	}
	return cfg, nil
}

func (s *Service) SaveRedTeamConfig(cfg redteamlab.Config) error {
	if err := cfg.Validate(); err != nil {
		return failure(Invalid, err.Error())
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return failure(Invalid, "实验配置无法编码")
	}
	if err := op.SettingSetString(model.SettingKeyRedTeamLabConfig, string(raw)); err != nil {
		return failure(Unavailable, "无法保存实验配置")
	}
	return nil
}

func (s *Service) ListRedTeamRuns(ctx context.Context) ([]model.RedTeamLabRun, error) {
	var history []model.RedTeamLabRun
	if err := db.GetDB().WithContext(ctx).
		Order("id DESC").Limit(25).Find(&history).Error; err != nil {
		return nil, failure(Unavailable, "读取实验历史失败")
	}
	if history == nil {
		history = []model.RedTeamLabRun{}
	}
	// 存量行没有来源列（读出来是 null）：响应里一律渲染成 []（只换 nil，不碰非空切片）。
	for i := range history {
		history[i].AppliedPromptSources = nonNilSources(history[i].AppliedPromptSources)
	}
	return history, nil
}
