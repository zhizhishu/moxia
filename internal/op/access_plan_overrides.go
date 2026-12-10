package op

import (
	"context"
	"fmt"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func validatePromptOverrideMode(mode model.PromptOverrideMode) error {
	if model.ValidPromptOverrideMode(mode) {
		return nil
	}
	return fmt.Errorf("invalid prompt override mode")
}

// keepPlanPrompt copies the stored system prompt columns onto a plan being saved from the
// 方案 page, which no longer edits prompts.
func keepPlanPrompt(plan *model.AccessPlan, existing model.AccessPlan) {
	plan.SystemPromptOverride = existing.SystemPromptOverride
	plan.PromptOverrideMode = existing.PromptOverrideMode
	plan.PromptOverrideEnabled = existing.PromptOverrideEnabled
	plan.PromptAudience = existing.PromptAudience
}

// keepPlanRequestLimit copies the stored 请求次数限制 columns onto a plan being saved from
// the 方案 page, which writes them only through AccessPlanUpdateRequestLimits.
func keepPlanRequestLimit(plan *model.AccessPlan, existing model.AccessPlan) {
	plan.RequestLimitRequests = existing.RequestLimitRequests
	plan.RequestLimitSuccess = existing.RequestLimitSuccess
	plan.RequestLimitTPM = existing.RequestLimitTPM
	plan.RequestLimitMaxConcurrent = existing.RequestLimitMaxConcurrent
}

// AccessPlanUpdateRequestLimits writes only a plan's 请求次数限制 override (方案页行内四列：
// 请求数 / 成功数 / TPM / 最大并发). Routing, billing and every other column are left exactly as
// stored; nil = 不改这一项。负数与越界值在这里被拒绝（不做静默收敛成 0/不限）。
func AccessPlanUpdateRequestLimits(planID int, requests, success, tpm, maxConcurrent *int, ctx context.Context) (model.AccessPlan, error) {
	if planID <= 0 {
		return model.AccessPlan{}, fmt.Errorf("invalid access plan id")
	}
	var existing model.AccessPlan
	if err := db.GetDB().WithContext(ctx).First(&existing, planID).Error; err != nil {
		return model.AccessPlan{}, err
	}
	cols := map[string]any{}
	if requests != nil {
		cols["request_limit_requests"] = *requests
	}
	if success != nil {
		cols["request_limit_success"] = *success
	}
	if tpm != nil {
		cols["request_limit_tpm"] = *tpm
	}
	if maxConcurrent != nil {
		cols["request_limit_max_concurrent"] = *maxConcurrent
	}
	if len(cols) == 0 {
		return accessPlanGetCached(planID, ctx)
	}
	if err := ValidateAccessPlanRequestLimits(valueOrZero(requests), valueOrZero(success), valueOrZero(tpm), valueOrZero(maxConcurrent)); err != nil {
		return model.AccessPlan{}, err
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("id = ?", planID).Updates(cols).Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(planID, ctx)
}

func valueOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// keepRulePrompt is keepPlanPrompt for a route rule.
func keepRulePrompt(rule *model.AccessRouteRule, existing model.AccessRouteRule) {
	rule.SystemPromptOverride = existing.SystemPromptOverride
	rule.PromptOverrideMode = existing.PromptOverrideMode
	rule.PromptOverrideEnabled = existing.PromptOverrideEnabled
	rule.PromptAudience = existing.PromptAudience
}

func promptPatchColumns(patch model.PromptOverridePatch, text string, mode model.PromptOverrideMode, enabled bool, audience model.PromptAudience) (map[string]any, error) {
	text, mode, enabled, err := patch.Apply(text, mode, enabled)
	if err != nil {
		return nil, err
	}
	if patch.PromptAudience != nil {
		if !model.ValidPromptAudience(*patch.PromptAudience) || *patch.PromptAudience == "" {
			return nil, fmt.Errorf("invalid prompt audience")
		}
		audience = *patch.PromptAudience
	}
	if audience == "" {
		audience = model.PromptAudienceAll
	}
	return map[string]any{
		"system_prompt_override":  text,
		"prompt_override_mode":    mode,
		"prompt_override_enabled": enabled,
		"prompt_audience":         audience,
	}, nil
}

// AccessPlanUpdatePrompt writes only a plan's system prompt columns (提示词 page).
// Routing, billing and every other column are left exactly as stored.
func AccessPlanUpdatePrompt(planID int, patch model.PromptOverridePatch, ctx context.Context) (model.AccessPlan, error) {
	if planID <= 0 {
		return model.AccessPlan{}, fmt.Errorf("invalid access plan id")
	}
	var existing model.AccessPlan
	if err := db.GetDB().WithContext(ctx).First(&existing, planID).Error; err != nil {
		return model.AccessPlan{}, err
	}
	cols, err := promptPatchColumns(patch, existing.SystemPromptOverride, existing.PromptOverrideMode, existing.PromptOverrideEnabled, existing.PromptAudience)
	if err != nil {
		return model.AccessPlan{}, err
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("id = ?", planID).Updates(cols).Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(planID, ctx)
}

// AccessRouteRuleUpdatePrompt writes only a route rule's system prompt columns.
func AccessRouteRuleUpdatePrompt(ruleID int, patch model.PromptOverridePatch, ctx context.Context) error {
	if ruleID <= 0 {
		return fmt.Errorf("invalid route rule id")
	}
	var existing model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).First(&existing, ruleID).Error; err != nil {
		return err
	}
	cols, err := promptPatchColumns(patch, existing.SystemPromptOverride, existing.PromptOverrideMode, existing.PromptOverrideEnabled, existing.PromptAudience)
	if err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessRouteRule{}).Where("id = ?", ruleID).Updates(cols).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

// AccessPlanUpdateRoutePrompt writes the system prompt of one route (a plan's request model)
// from the 提示词 page. Rule ids change every time the 方案 page saves the route table, so the
// route is addressed by plan + request model. Only the three prompt columns are written.
func AccessPlanUpdateRoutePrompt(planID int, requestModel string, patch model.PromptOverridePatch, ctx context.Context) (model.AccessPlan, error) {
	plan, err := accessPlanLoadForWrite(planID, ctx)
	if err != nil {
		return model.AccessPlan{}, err
	}
	key := strings.ToLower(model.CleanOneMillionCapabilityModelName(strings.TrimSpace(requestModel)))
	if key == "" {
		return model.AccessPlan{}, fmt.Errorf("request_model is required")
	}
	var rules []model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).Where("route_profile_id = ?", plan.RouteProfileID).Find(&rules).Error; err != nil {
		return model.AccessPlan{}, err
	}
	for _, rule := range rules {
		if strings.ToLower(model.CleanOneMillionCapabilityModelName(rule.RequestModel)) != key {
			continue
		}
		if err := AccessRouteRuleUpdatePrompt(rule.ID, patch, ctx); err != nil {
			return model.AccessPlan{}, err
		}
		return accessPlanGetCached(planID, ctx)
	}
	return model.AccessPlan{}, fmt.Errorf("route %q not found in this plan", requestModel)
}
