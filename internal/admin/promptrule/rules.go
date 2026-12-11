package promptrule

import (
	"context"
	"errors"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/policyscope"
	"github.com/zhizhishu/moxia/internal/prompt"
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

// List 列全部规则：返回给前端的副本里 nil 作用域切片统一成 []（响应渲染 []
// 而不是 null）。copy 出来的元素各有自己的切片头，所以这里只改副本，不碰 op 返回的那份。
func (s *Service) List(ctx context.Context) ([]model.PromptRule, error) {
	rules, err := op.PromptRuleList(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.PromptRule, len(rules))
	copy(out, rules)
	for i := range out {
		out[i].PlanChannels = nonNilPlanChannels(out[i].PlanChannels)
		out[i].ExcludePlanIDs = nonNilIDs(out[i].ExcludePlanIDs)
		out[i].ExcludeChannelIDs = nonNilIDs(out[i].ExcludeChannelIDs)
		out[i].ExcludePlanChannels = nonNilPlanChannels(out[i].ExcludePlanChannels)
	}
	return out, nil
}

func (s *Service) Create(ctx context.Context, rule *model.PromptRule) error {
	normalizeRulePolicyScope(rule)
	return ruleWriteError(op.PromptRuleCreate(rule, ctx))
}

func (s *Service) Update(ctx context.Context, rule *model.PromptRule) error {
	normalizeRulePolicyScope(rule)
	return ruleWriteError(op.PromptRuleUpdate(rule, ctx))
}

// normalizeRulePolicyScope 把四个新作用域字段归一后再写库（去重复、去非正数、
// 丢半对），归一后为空一律存空切片：库里/响应里是 []，不是 null。
func normalizeRulePolicyScope(rule *model.PromptRule) {
	if rule == nil {
		return
	}
	rule.PlanChannels = nonNilPlanChannels(policyscope.NormalizePlanChannels(rule.PlanChannels))
	rule.ExcludePlanIDs = nonNilIDs(policyscope.NormalizeIDs(rule.ExcludePlanIDs))
	rule.ExcludeChannelIDs = nonNilIDs(policyscope.NormalizeIDs(rule.ExcludeChannelIDs))
	rule.ExcludePlanChannels = nonNilPlanChannels(policyscope.NormalizePlanChannels(rule.ExcludePlanChannels))
}

// nonNilIDs / nonNilPlanChannels 只把 nil 换成空切片，非空切片原样返回。
func nonNilIDs(ids []int) []int {
	if ids == nil {
		return []int{}
	}
	return ids
}

func nonNilPlanChannels(pairs []policyscope.PlanChannelTarget) []policyscope.PlanChannelTarget {
	if pairs == nil {
		return []policyscope.PlanChannelTarget{}
	}
	return pairs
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
