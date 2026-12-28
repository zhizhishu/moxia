package op

import (
	"context"
	"fmt"
	"sort"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
)

func accessPlanRefreshCache(ctx context.Context) error {
	if err := accessPlanEnsureSeedDefaults(ctx); err != nil {
		return err
	}
	plans := []model.AccessPlan{}
	if err := db.GetDB().WithContext(ctx).
		Preload("RouteProfile.Rules.Targets").
		Preload("BillingProfile.ModelRules").
		Find(&plans).Error; err != nil {
		return err
	}
	byID := make(map[int]model.AccessPlan, len(plans))
	bySlug := make(map[string]int, len(plans))
	// 成员渠道快照：一次读完 access_plan_channels，按 plan ID 摊成升序 []int 挂到每个方案上
	// （没有成员的方案是空切片而不是 nil，前端不必再判 nil）。
	membersByPlan, err := accessPlanMemberChannelIDsByPlan(db.GetDB().WithContext(ctx))
	if err != nil {
		return err
	}
	for _, plan := range plans {
		flattenAccessPlan(&plan)
		plan.MemberChannelIDs = sortedAccessPlanMemberChannelIDs(membersByPlan[plan.ID])
		byID[plan.ID] = plan
		bySlug[plan.Slug] = plan.ID
	}

	bindings := []model.APIKeyAccessPlan{}
	if err := db.GetDB().WithContext(ctx).Find(&bindings).Error; err != nil {
		return err
	}
	byAPIKeyID := make(map[int][]model.APIKeyAccessPlan)
	for _, binding := range bindings {
		byAPIKeyID[binding.APIKeyID] = append(byAPIKeyID[binding.APIKeyID], binding)
	}

	userBindings := []model.UserAccessPlan{}
	if err := db.GetDB().WithContext(ctx).Find(&userBindings).Error; err != nil {
		return err
	}
	byUserID := make(map[int][]model.UserAccessPlan)
	for _, binding := range userBindings {
		byUserID[binding.UserID] = append(byUserID[binding.UserID], binding)
	}

	accessPlanCache.ReplaceAll(byID)
	accessPlanSlugCache.ReplaceAll(bySlug)
	apiKeyAccessPlanCache.ReplaceAll(byAPIKeyID)
	userAccessPlanCache.ReplaceAll(byUserID)
	signalRouteCanvasChange()
	return nil
}

func accessPlanEnsureSeedDefaults(ctx context.Context) error {
	var existingCount int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Count(&existingCount).Error; err != nil {
		return err
	}
	if existingCount > 0 {
		return accessPlanEnsureDefault(ctx)
	}

	defaults := []struct {
		Slug        string
		DisplayName string
		Sort        int
		IsDefault   bool
	}{
		{Slug: "vip", DisplayName: "VIP", Sort: 10, IsDefault: true},
		{Slug: "svip", DisplayName: "SVIP", Sort: 20},
		{Slug: "ssvip", DisplayName: "SSVIP", Sort: 30},
	}

	for _, item := range defaults {
		routeProfile, err := accessRouteProfileGetOrCreate(item.Slug+" route profile", ctx)
		if err != nil {
			return err
		}
		billingProfile, err := accessBillingProfileGetOrCreate(item.Slug+" billing profile", ctx)
		if err != nil {
			return err
		}
		var count int64
		if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("slug = ?", item.Slug).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		plan := model.AccessPlan{
			Slug:             item.Slug,
			DisplayName:      item.DisplayName,
			Sort:             item.Sort,
			Enabled:          true,
			IsDefault:        item.IsDefault,
			RouteProfileID:   routeProfile.ID,
			BillingProfileID: billingProfile.ID,
		}
		if err := db.GetDB().WithContext(ctx).Create(&plan).Error; err != nil {
			var raced model.AccessPlan
			if findErr := db.GetDB().WithContext(ctx).Where("slug = ?", item.Slug).First(&raced).Error; findErr == nil {
				continue
			}
			return err
		}
	}
	return accessPlanEnsureDefault(ctx)
}

func accessPlanGetCached(id int, ctx context.Context) (model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	plan, ok := accessPlanCache.Get(id)
	if !ok {
		return model.AccessPlan{}, fmt.Errorf("access plan not found")
	}
	return plan, nil
}

func accessPlanLoadForWrite(id int, ctx context.Context) (model.AccessPlan, error) {
	if id <= 0 {
		return model.AccessPlan{}, fmt.Errorf("invalid access plan id")
	}
	var plan model.AccessPlan
	if err := db.GetDB().WithContext(ctx).First(&plan, id).Error; err != nil {
		return model.AccessPlan{}, err
	}
	if err := ensureAccessPlanProfiles(&plan, ctx); err != nil {
		return model.AccessPlan{}, err
	}
	if err := db.GetDB().WithContext(ctx).
		Model(&model.AccessPlan{}).
		Where("id = ?", plan.ID).
		Select("route_profile_id", "billing_profile_id").
		Updates(&model.AccessPlan{RouteProfileID: plan.RouteProfileID, BillingProfileID: plan.BillingProfileID}).Error; err != nil {
		return model.AccessPlan{}, err
	}
	return plan, nil
}

func ensureAccessPlanCache(ctx context.Context) error {
	if accessPlanCache.Len() > 0 {
		return nil
	}
	return accessPlanRefreshCache(ctx)
}

func accessPlanDefault(ctx context.Context) (*model.AccessPlan, error) {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return nil, err
	}
	plans := make([]model.AccessPlan, 0, accessPlanCache.Len())
	for _, plan := range accessPlanCache.GetAll() {
		if plan.Enabled {
			plans = append(plans, plan)
		}
	}
	if len(plans) == 0 {
		return nil, nil
	}
	sortAccessPlans(plans)
	for _, plan := range plans {
		if plan.IsDefault {
			return copyAccessPlan(plan), nil
		}
	}
	return copyAccessPlan(plans[0]), nil
}

func accessPlanEnsureDefault(ctx context.Context) error {
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("enabled = ? AND is_default = ?", true, true).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	var plan model.AccessPlan
	if err := db.GetDB().WithContext(ctx).Where("enabled = ?", true).Order("sort ASC, id ASC").First(&plan).Error; err != nil {
		return nil
	}
	return db.GetDB().WithContext(ctx).Model(&model.AccessPlan{}).Where("id = ?", plan.ID).Update("is_default", true).Error
}

func copyAccessPlan(plan model.AccessPlan) *model.AccessPlan {
	p := plan
	return &p
}

func flattenAccessPlan(plan *model.AccessPlan) {
	if plan == nil {
		return
	}
	plan.DefaultMultiplier = 1
	plan.BillingRules = nil
	plan.RouteTargets = nil
	if plan.BillingProfile != nil {
		if plan.BillingProfile.DefaultMultiplier > 0 {
			plan.DefaultMultiplier = plan.BillingProfile.DefaultMultiplier
		}
		plan.BillingRules = make([]model.AccessBillingModelRule, 0, len(plan.BillingProfile.ModelRules))
		for _, rule := range plan.BillingProfile.ModelRules {
			rule.AccessPlanID = plan.ID
			plan.BillingRules = append(plan.BillingRules, rule)
		}
	}
	if plan.RouteProfile != nil {
		for _, rule := range plan.RouteProfile.Rules {
			normalizeAccessRouteRule(&rule)
			for _, target := range rule.Targets {
				target.AccessPlanID = plan.ID
				target.RequestModel = rule.RequestModel
				target.Mode = rule.Mode
				target.BillingModelSource = rule.BillingModelSource
				target.BillingModelOverride = rule.BillingModelOverride
				target.FallbackMode = rule.FallbackMode
				target.SystemPromptOverride = rule.SystemPromptOverride
				target.PromptOverrideMode = rule.PromptOverrideMode
				target.PromptOverrideEnabled = rule.PromptOverrideEnabled
				target.PromptAudience = rule.PromptAudience
				target.PriorityOverridden = rule.PriorityOverridden
				normalizeAccessRouteTarget(&target)
				plan.RouteTargets = append(plan.RouteTargets, target)
			}
		}
	}
}

func sortAccessPlans(plans []model.AccessPlan) {
	sort.Slice(plans, func(i, j int) bool {
		if plans[i].Sort != plans[j].Sort {
			return plans[i].Sort < plans[j].Sort
		}
		return plans[i].ID < plans[j].ID
	})
}
