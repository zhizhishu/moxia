// Package account owns account and access-plan administration orchestration.
// Persistence, shared state and transaction boundaries remain in op.
package account

import (
	"context"
	"errors"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

// Invalid distinguishes request failures from persistence failures without HTTP.
type Invalid struct{ Cause error }

func (e *Invalid) Error() string { return e.Cause.Error() }
func (e *Invalid) Unwrap() error { return e.Cause }

func IsInvalid(err error) bool {
	var target *Invalid
	return errors.As(err, &target)
}

// SavePlan preserves the legacy sequence of independent writes. A later failure
// does not roll back an earlier limits or plan write.
func SavePlan(ctx context.Context, plan *model.AccessPlan, patch model.PromptOverridePatch, requests, success, tpm, maxConcurrent *int) error {
	if requests != nil || success != nil || tpm != nil || maxConcurrent != nil {
		if _, err := op.AccessPlanUpdateRequestLimits(plan.ID, requests, success, tpm, maxConcurrent, ctx); err != nil {
			return &Invalid{Cause: err}
		}
	}
	if err := op.AccessPlanUpdate(plan, ctx); err != nil {
		return err
	}
	if !patch.Empty() {
		updated, err := op.AccessPlanUpdatePrompt(plan.ID, patch, ctx)
		if err != nil {
			return &Invalid{Cause: err}
		}
		plan.SystemPromptOverride = updated.SystemPromptOverride
		plan.PromptOverrideMode = updated.PromptOverrideMode
		plan.PromptOverrideEnabled = updated.PromptOverrideEnabled
	}
	return nil
}

func SaveRouteRule(ctx context.Context, rule *model.AccessRouteRule, patch model.PromptOverridePatch) error {
	if err := op.AccessRouteRuleUpdate(rule, ctx); err != nil {
		return err
	}
	if !patch.Empty() {
		if err := op.AccessRouteRuleUpdatePrompt(rule.ID, patch, ctx); err != nil {
			return &Invalid{Cause: err}
		}
		rule.SystemPromptOverride, rule.PromptOverrideMode, rule.PromptOverrideEnabled, _ = patch.Apply(rule.SystemPromptOverride, rule.PromptOverrideMode, rule.PromptOverrideEnabled)
	}
	return nil
}

func BindKeyPlans(ctx context.Context, apiKeyID int, planIDs []int, defaultPlanID int) (model.APIKey, error) {
	if err := op.APIKeyAccessPlanSet(apiKeyID, planIDs, defaultPlanID, ctx); err != nil {
		return model.APIKey{}, err
	}
	return op.APIKeyGet(apiKeyID, ctx)
}

// LegacyQuotaPatch only writes the fields exposed by the legacy quota endpoint.
func LegacyQuotaPatch(req model.UserQuotaUpdateRequest) model.UserPatchRequest {
	reason := "直接改成（/user/quota）"
	return model.UserPatchRequest{
		ID:                 req.ID,
		Balance:            &req.Balance,
		BalanceReason:      &reason,
		MonthlyLimit:       &req.MonthlyLimit,
		MonthlyUsed:        &req.MonthlyUsed,
		MonthlyExpireAt:    &req.MonthlyExpireAt,
		MonthlyResetAt:     &req.MonthlyResetAt,
		DailyLimit:         req.DailyLimit,
		DailyQuota:         req.DailyQuota,
		DailyUsed:          req.DailyUsed,
		MonthlyExpireAtISO: &req.MonthlyExpireAtISO,
		MonthlyResetAtISO:  &req.MonthlyResetAtISO,
		NextResetAtISO:     &req.NextResetAtISO,
	}
}
