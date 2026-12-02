package op

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
)

func AccessRouteProfileList(ctx context.Context) ([]model.AccessRouteProfile, error) {
	profiles := []model.AccessRouteProfile{}
	if err := db.GetDB().WithContext(ctx).Preload("Rules.Targets").Find(&profiles).Error; err != nil {
		return nil, err
	}
	sort.Slice(profiles, func(i, j int) bool {
		return profiles[i].ID < profiles[j].ID
	})
	return profiles, nil
}

func AccessRouteProfileCreate(profile *model.AccessRouteProfile, ctx context.Context) error {
	profile.Name = strings.TrimSpace(profile.Name)
	if profile.Name == "" {
		return fmt.Errorf("route profile name is required")
	}
	if err := db.GetDB().WithContext(ctx).Omit("Rules").Create(profile).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteProfileUpdate(profile *model.AccessRouteProfile, ctx context.Context) error {
	if profile.ID <= 0 {
		return fmt.Errorf("invalid route profile id")
	}
	profile.Name = strings.TrimSpace(profile.Name)
	if profile.Name == "" {
		return fmt.Errorf("route profile name is required")
	}
	if err := db.GetDB().WithContext(ctx).Omit("Rules").Save(profile).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteProfileDelete(id int, ctx context.Context) error {
	tx := db.GetDB().WithContext(ctx).Begin()
	var ruleIDs []int
	if err := tx.Model(&model.AccessRouteRule{}).Where("route_profile_id = ?", id).Pluck("id", &ruleIDs).Error; err != nil {
		tx.Rollback()
		return err
	}
	if len(ruleIDs) > 0 {
		if err := tx.Where("route_rule_id IN ?", ruleIDs).Delete(&model.AccessRouteTarget{}).Error; err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Where("route_profile_id = ?", id).Delete(&model.AccessRouteRule{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Delete(&model.AccessRouteProfile{}, id).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteRuleCreate(rule *model.AccessRouteRule, ctx context.Context) error {
	normalizeAccessRouteRule(rule)
	if err := validateAccessRouteRule(rule); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Omit("Targets").Create(rule).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteRuleUpdate(rule *model.AccessRouteRule, ctx context.Context) error {
	if rule.ID <= 0 {
		return fmt.Errorf("invalid route rule id")
	}
	// 同方案保存：路由规则保存不改系统提示词（改提示词走 AccessRouteRuleUpdatePrompt）。
	var existing model.AccessRouteRule
	if err := db.GetDB().WithContext(ctx).First(&existing, rule.ID).Error; err != nil {
		return err
	}
	keepRulePrompt(rule, existing)
	normalizeAccessRouteRule(rule)
	if err := validateAccessRouteRule(rule); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Omit("Targets").Save(rule).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteRuleDelete(id int, ctx context.Context) error {
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Where("route_rule_id = ?", id).Delete(&model.AccessRouteTarget{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Delete(&model.AccessRouteRule{}, id).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteTargetCreate(target *model.AccessRouteTarget, ctx context.Context) error {
	normalizeAccessRouteTarget(target)
	if err := validateAccessRouteTarget(target); err != nil {
		return err
	}
	wantDisabled := !target.Enabled
	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Error; err != nil {
		return err
	}
	if err := tx.Create(target).Error; err != nil {
		tx.Rollback()
		return err
	}
	// 管理员把一个渠道显式加到某条规则上，就是一条显式成员关系：同一个事务里记进成员表。
	// 不反向加成员，同步（AccessPlanSyncEnabledChannels）就会把它当成档外渠道，一行都不建。
	if err := addAccessPlanMemberForRouteRuleTx(tx, target.RouteRuleID, target.ChannelID); err != nil {
		tx.Rollback()
		return err
	}
	if wantDisabled {
		target.Enabled = false
		if err := restoreDisabledRouteTargets(tx, []model.AccessRouteTarget{*target}, []int{0}); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteTargetUpdate(target *model.AccessRouteTarget, ctx context.Context) error {
	if target.ID <= 0 {
		return fmt.Errorf("invalid route target id")
	}
	normalizeAccessRouteTarget(target)
	if err := validateAccessRouteTarget(target); err != nil {
		return err
	}
	if err := db.GetDB().WithContext(ctx).Save(target).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteTargetDelete(id int, ctx context.Context) error {
	if err := db.GetDB().WithContext(ctx).Delete(&model.AccessRouteTarget{}, id).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func accessRouteProfileGetOrCreate(name string, ctx context.Context) (model.AccessRouteProfile, error) {
	var profile model.AccessRouteProfile
	err := db.GetDB().WithContext(ctx).Where("name = ?", name).First(&profile).Error
	if err == nil {
		return profile, nil
	}
	profile = model.AccessRouteProfile{Name: name}
	if err := db.GetDB().WithContext(ctx).Create(&profile).Error; err != nil {
		if findErr := db.GetDB().WithContext(ctx).Where("name = ?", name).First(&profile).Error; findErr == nil {
			return profile, nil
		}
		return model.AccessRouteProfile{}, err
	}
	return profile, nil
}

func normalizeAccessRouteRule(rule *model.AccessRouteRule) {
	if rule == nil {
		return
	}
	rule.RequestModel = model.CleanOneMillionCapabilityModelName(rule.RequestModel)
	rule.BillingModelOverride = model.CleanOneMillionCapabilityModelName(rule.BillingModelOverride)
	rule.SystemPromptOverride = strings.TrimSpace(rule.SystemPromptOverride)
	if rule.Mode == 0 {
		rule.Mode = model.GroupModeFailover
	}
	if rule.BillingModelSource == "" {
		rule.BillingModelSource = model.AccessBillingModelSourceRequest
	}
	if rule.FallbackMode == "" {
		rule.FallbackMode = model.AccessRouteFallbackGroup
	}
	model.NormalizePromptOverride(&rule.PromptOverrideEnabled, &rule.PromptOverrideMode, rule.SystemPromptOverride)
}

func validateAccessRouteRule(rule *model.AccessRouteRule) error {
	if rule == nil {
		return fmt.Errorf("route rule is required")
	}
	if rule.RouteProfileID <= 0 {
		return fmt.Errorf("route profile id is required")
	}
	if rule.RequestModel == "" {
		return fmt.Errorf("request model is required")
	}
	switch rule.BillingModelSource {
	case model.AccessBillingModelSourceRequest, model.AccessBillingModelSourceUpstream, model.AccessBillingModelSourceOverride:
	default:
		return fmt.Errorf("invalid billing model source")
	}
	switch rule.FallbackMode {
	case model.AccessRouteFallbackGroup, model.AccessRouteFallbackReturnGroup, model.AccessRouteFallbackNone:
	default:
		return fmt.Errorf("invalid fallback mode")
	}
	if err := validatePromptOverrideMode(rule.PromptOverrideMode); err != nil {
		return err
	}
	return nil
}

func normalizeAccessRouteTarget(target *model.AccessRouteTarget) {
	if target == nil {
		return
	}
	target.RequestModel = model.CleanOneMillionCapabilityModelName(target.RequestModel)
	target.UpstreamModel = model.CleanOneMillionCapabilityModelName(target.UpstreamModel)
	target.BillingModelOverride = model.CleanOneMillionCapabilityModelName(target.BillingModelOverride)
	target.SystemPromptOverride = strings.TrimSpace(target.SystemPromptOverride)
	if target.Weight <= 0 {
		target.Weight = 1
	} else if target.Weight > 1000 {
		target.Weight = 1000
	}
	model.NormalizePromptOverride(&target.PromptOverrideEnabled, &target.PromptOverrideMode, target.SystemPromptOverride)
}

func validateAccessRouteTarget(target *model.AccessRouteTarget) error {
	if target == nil {
		return fmt.Errorf("route target is required")
	}
	if target.RouteRuleID <= 0 {
		return fmt.Errorf("route rule id is required")
	}
	if target.ChannelID <= 0 {
		return fmt.Errorf("channel id is required")
	}
	if target.UpstreamModel == "" {
		return fmt.Errorf("upstream model is required")
	}
	return nil
}
