package promptrule

import (
	"context"
	"errors"

	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/op"
	"github.com/zhizhishu/octopus/internal/prompt"
)

type PreviewRequest struct {
	PlanID       int    `json:"plan_id"`
	Model        string `json:"model"`
	ChannelID    int    `json:"channel_id"`
	IsAdmin      bool   `json:"is_admin"`
	ClientSystem string `json:"client_system"`
}

func ruleWriteError(err error) error {
	if err == nil {
		return nil
	}
	kind := Unavailable
	if errors.Is(err, op.ErrPromptRuleNotFound) || errors.Is(err, op.ErrPromptRuleInvalid) || errors.Is(err, op.ErrPromptRuleReorder) {
		kind = Invalid
	}
	return &serviceError{kind: kind, message: err.Error(), cause: err}
}

func (s *Service) List(ctx context.Context) ([]model.PromptRule, error) {
	return op.PromptRuleList(ctx)
}

func (s *Service) Create(ctx context.Context, rule *model.PromptRule) error {
	return ruleWriteError(op.PromptRuleCreate(rule, ctx))
}

func (s *Service) Update(ctx context.Context, rule *model.PromptRule) error {
	return ruleWriteError(op.PromptRuleUpdate(rule, ctx))
}

func (s *Service) Delete(ctx context.Context, id int) error {
	return ruleWriteError(op.PromptRuleDelete(id, ctx))
}

func (s *Service) Toggle(ctx context.Context, id int, enabled bool) error {
	return ruleWriteError(op.PromptRuleToggle(id, enabled, ctx))
}

func (s *Service) Reorder(ctx context.Context, ids []int) error {
	return ruleWriteError(op.PromptRuleReorder(ids, ctx))
}

// IsAdmin is only a simulated matching scope, never an authorization decision.
func (s *Service) Preview(ctx context.Context, req PreviewRequest) (prompt.PreviewResult, error) {
	rules, err := op.PromptRuleList(ctx)
	if err != nil {
		return prompt.PreviewResult{}, err
	}
	scope := prompt.Scope{
		PlanID:       req.PlanID,
		RequestModel: req.Model,
		ChannelID:    req.ChannelID,
		IsAdmin:      req.IsAdmin,
	}
	return prompt.Preview(rules, scope, req.ClientSystem), nil
}
