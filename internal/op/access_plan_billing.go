package op

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
)

func AccessBillingProfileList(ctx context.Context) ([]model.AccessBillingProfile, error) {
	profiles := []model.AccessBillingProfile{}
	if err := db.GetDB().WithContext(ctx).Preload("ModelRules").Find(&profiles).Error; err != nil {
		return nil, err
	}
	sort.Slice(profiles, func(i, j int) bool {
		return profiles[i].ID < profiles[j].ID
	})
	return profiles, nil
}

func AccessBillingProfileCreate(profile *model.AccessBillingProfile, ctx context.Context) error {
	normalizeAccessBillingProfile(profile)
	if err := validateAccessBillingProfile(profile); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Omit("ModelRules").Create(profile).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingProfileUpdate(profile *model.AccessBillingProfile, ctx context.Context) error {
	if profile.ID <= 0 {
		return fmt.Errorf("invalid billing profile id")
	}
	normalizeAccessBillingProfile(profile)
	if err := validateAccessBillingProfile(profile); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Omit("ModelRules").Save(profile).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingProfileDelete(id int, ctx context.Context) error {
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Where("billing_profile_id = ?", id).Delete(&model.AccessBillingModelRule{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Delete(&model.AccessBillingProfile{}, id).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingModelRuleCreate(rule *model.AccessBillingModelRule, ctx context.Context) error {
	normalizeAccessBillingModelRule(rule)
	if err := validateAccessBillingModelRule(rule); err != nil {
		return err
	}
	wantDisabled := !rule.Enabled
	if err := db.GetDB().WithContext(ctx).Create(rule).Error; err != nil {
		return err
	}
	if wantDisabled {
		rule.Enabled = false
		if err := restoreDisabledBillingRules(db.GetDB().WithContext(ctx), []model.AccessBillingModelRule{*rule}, []int{0}); err != nil {
			return err
		}
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingModelRuleUpdate(rule *model.AccessBillingModelRule, ctx context.Context) error {
	if rule.ID <= 0 {
		return fmt.Errorf("invalid billing model rule id")
	}
	normalizeAccessBillingModelRule(rule)
	if err := validateAccessBillingModelRule(rule); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Save(rule).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessBillingModelRuleDelete(id int, ctx context.Context) error {
	if err := db.GetDB().WithContext(ctx).Delete(&model.AccessBillingModelRule{}, id).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessPlanUpdateBillingRules(accessPlanID int, defaultMultiplier float64, rules []model.AccessBillingModelRule, ctx context.Context) (model.AccessPlan, error) {
	plan, err := accessPlanLoadForWrite(accessPlanID, ctx)
	if err != nil {
		return model.AccessPlan{}, err
	}
	if defaultMultiplier <= 0 {
		defaultMultiplier = 1
	}

	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Model(&model.AccessBillingProfile{}).
		Where("id = ?", plan.BillingProfileID).
		Update("default_multiplier", defaultMultiplier).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}
	if err := tx.Where("billing_profile_id = ?", plan.BillingProfileID).Delete(&model.AccessBillingModelRule{}).Error; err != nil {
		tx.Rollback()
		return model.AccessPlan{}, err
	}

	newRules := make([]model.AccessBillingModelRule, 0, len(rules))
	seen := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		rule.BillingProfileID = plan.BillingProfileID
		normalizeAccessBillingModelRule(&rule)
		if rule.ModelName == "" {
			continue
		}
		key := strings.ToLower(rule.ModelName)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		newRules = append(newRules, rule)
	}
	if len(newRules) > 0 {
		disabled := disabledBillingRuleIndexes(newRules)
		if err := tx.Create(&newRules).Error; err != nil {
			tx.Rollback()
			return model.AccessPlan{}, err
		}
		if err := restoreDisabledBillingRules(tx, newRules, disabled); err != nil {
			tx.Rollback()
			return model.AccessPlan{}, err
		}
	}
	if err := tx.Commit().Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(accessPlanID, ctx)
}

func accessBillingProfileGetOrCreate(name string, ctx context.Context) (model.AccessBillingProfile, error) {
	var profile model.AccessBillingProfile
	err := db.GetDB().WithContext(ctx).Where("name = ?", name).First(&profile).Error
	if err == nil {
		return profile, nil
	}
	profile = model.AccessBillingProfile{Name: name, DefaultMultiplier: 1}
	if err := db.GetDB().WithContext(ctx).Create(&profile).Error; err != nil {
		if findErr := db.GetDB().WithContext(ctx).Where("name = ?", name).First(&profile).Error; findErr == nil {
			return profile, nil
		}
		return model.AccessBillingProfile{}, err
	}
	return profile, nil
}

func normalizeAccessBillingProfile(profile *model.AccessBillingProfile) {
	if profile == nil {
		return
	}
	profile.Name = strings.TrimSpace(profile.Name)
	if profile.DefaultMultiplier <= 0 {
		profile.DefaultMultiplier = 1
	}
}

func validateAccessBillingProfile(profile *model.AccessBillingProfile) error {
	if profile == nil {
		return fmt.Errorf("billing profile is required")
	}
	if profile.Name == "" {
		return fmt.Errorf("billing profile name is required")
	}
	return nil
}

func normalizeAccessBillingModelRule(rule *model.AccessBillingModelRule) {
	if rule == nil {
		return
	}
	rule.ModelName = model.CleanOneMillionCapabilityModelName(rule.ModelName)
	if rule.Multiplier <= 0 {
		rule.Multiplier = 1
	}
}

func validateAccessBillingModelRule(rule *model.AccessBillingModelRule) error {
	if rule == nil {
		return fmt.Errorf("billing model rule is required")
	}
	if rule.BillingProfileID <= 0 {
		return fmt.Errorf("billing profile id is required")
	}
	if rule.ModelName == "" {
		return fmt.Errorf("model name is required")
	}
	return nil
}
