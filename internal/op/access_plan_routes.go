package op

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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
	lockPlanWrite()
	defer unlockPlanWrite()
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
	lockPlanWrite()
	defer unlockPlanWrite()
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
	lockPlanWrite()
	defer unlockPlanWrite()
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
	lockPlanWrite()
	defer unlockPlanWrite()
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
	lockPlanWrite()
	defer unlockPlanWrite()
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
	lockPlanWrite()
	defer unlockPlanWrite()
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
	lockPlanWrite()
	defer unlockPlanWrite()
	normalizeAccessRouteTarget(target)
	if err := validateAccessRouteTarget(target); err != nil {
		return err
	}
	wantDisabled := !target.Enabled
	tx := db.GetDB().WithContext(ctx).Begin()
	if tx.Error != nil {
		return tx.Error
	}
	var rule model.AccessRouteRule
	if err := tx.Select("id", "route_profile_id").First(&rule, target.RouteRuleID).Error; err != nil {
		tx.Rollback()
		return err
	}
	var planIDs []int
	if err := tx.Model(&model.AccessPlan{}).Where("route_profile_id = ?", rule.RouteProfileID).Pluck("id", &planIDs).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := lockAccessPlanRowsTx(tx, planIDs); err != nil {
		tx.Rollback()
		return err
	}
	if err := lockAccessRouteProfileRowTx(tx, rule.RouteProfileID); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := lockChannelsByIDTx(tx, []int{target.ChannelID}); err != nil {
		tx.Rollback()
		return err
	}
	// Re-read the rule after taking the shared profile/plan locks; a concurrent
	// route-table replacement may have recreated/deleted it while we waited.
	if err := tx.Select("id", "route_profile_id").First(&rule, target.RouteRuleID).Error; err != nil {
		tx.Rollback()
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
	if _, err := bumpChannelRevisionsTx(tx, []int{target.ChannelID}); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	if err := channelRefreshCacheByID(target.ChannelID, ctx); err != nil {
		markChannelSyncPending(target.ChannelID, err)
	}
	return accessPlanRefreshCache(ctx)
}

func lockRouteTargetsWriteScopeTx(tx *gorm.DB, routeRuleIDs []int, channelIDs []int) error {
	uniqueRules := make([]int, 0, len(routeRuleIDs))
	seenRules := make(map[int]struct{}, len(routeRuleIDs))
	for _, id := range routeRuleIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seenRules[id]; ok {
			continue
		}
		seenRules[id] = struct{}{}
		uniqueRules = append(uniqueRules, id)
	}
	profileIDs := make([]int, 0, len(uniqueRules))
	if len(uniqueRules) > 0 {
		var rules []model.AccessRouteRule
		if err := tx.Select("id", "route_profile_id").Where("id IN ?", uniqueRules).Find(&rules).Error; err != nil {
			return err
		}
		for _, rule := range rules {
			if rule.RouteProfileID > 0 {
				profileIDs = append(profileIDs, rule.RouteProfileID)
			}
		}
	}
	profileIDs = sortedDistinctChannelPlanIDs(profileIDs)
	planIDs := make([]int, 0)
	if len(profileIDs) > 0 {
		if err := tx.Model(&model.AccessPlan{}).Where("route_profile_id IN ?", profileIDs).Pluck("id", &planIDs).Error; err != nil {
			return err
		}
	}
	if err := lockAccessPlanRowsTx(tx, planIDs); err != nil {
		return err
	}
	for _, profileID := range profileIDs {
		if err := lockAccessRouteProfileRowTx(tx, profileID); err != nil {
			return err
		}
	}
	_, err := lockChannelsByIDTx(tx, channelIDs)
	return err
}

func AccessRouteTargetUpdate(target *model.AccessRouteTarget, ctx context.Context) error {
	lockPlanWrite()
	defer unlockPlanWrite()
	if target.ID <= 0 {
		return fmt.Errorf("invalid route target id")
	}
	normalizeAccessRouteTarget(target)
	if err := validateAccessRouteTarget(target); err != nil {
		return err
	}
	var affected []int
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		var snapshot model.AccessRouteTarget
		loadErr := tx.Select("id", "route_rule_id", "channel_id").First(&snapshot, target.ID).Error
		if loadErr != nil && loadErr != gorm.ErrRecordNotFound {
			return loadErr
		}
		ruleIDs := []int{target.RouteRuleID}
		if loadErr == nil {
			ruleIDs = append(ruleIDs, snapshot.RouteRuleID)
			if snapshot.ChannelID > 0 {
				affected = append(affected, snapshot.ChannelID)
			}
		}
		if target.ChannelID > 0 {
			affected = append(affected, target.ChannelID)
		}
		affected = sortedDistinctChannelPlanIDs(affected)
		if err := lockRouteTargetsWriteScopeTx(tx, ruleIDs, affected); err != nil {
			return err
		}
		if err := tx.Save(target).Error; err != nil {
			return err
		}
		_, err := bumpChannelRevisionsTx(tx, affected)
		return err
	}); err != nil {
		return err
	}
	for _, id := range affected {
		if err := channelRefreshCacheByID(id, ctx); err != nil {
			markChannelSyncPending(id, err)
		}
	}
	return accessPlanRefreshCache(ctx)
}

func AccessRouteTargetDelete(id int, ctx context.Context) error {
	lockPlanWrite()
	defer unlockPlanWrite()
	var affected []int
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		var snapshot model.AccessRouteTarget
		loadErr := tx.Select("id", "route_rule_id", "channel_id").First(&snapshot, id).Error
		if loadErr != nil {
			if loadErr == gorm.ErrRecordNotFound {
				return nil
			}
			return loadErr
		}
		if snapshot.ChannelID > 0 {
			affected = []int{snapshot.ChannelID}
		}
		if err := lockRouteTargetsWriteScopeTx(tx, []int{snapshot.RouteRuleID}, affected); err != nil {
			return err
		}
		// Re-check existence under the shared write scope before deleting.
		var current model.AccessRouteTarget
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, id).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				affected = nil
				return nil
			}
			return err
		}
		if current.ChannelID > 0 && (len(affected) == 0 || affected[0] != current.ChannelID) {
			affected = sortedDistinctChannelPlanIDs(append(affected, current.ChannelID))
		}
		if err := tx.Delete(&model.AccessRouteTarget{}, id).Error; err != nil {
			return err
		}
		_, err := bumpChannelRevisionsTx(tx, affected)
		return err
	}); err != nil {
		return err
	}
	for _, channelID := range affected {
		if err := channelRefreshCacheByID(channelID, ctx); err != nil {
			markChannelSyncPending(channelID, err)
		}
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
