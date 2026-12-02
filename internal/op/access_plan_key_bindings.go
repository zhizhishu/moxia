package op

import (
	"context"
	"fmt"
	"sort"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
)

func APIKeyAccessPlanSet(apiKeyID int, planIDs []int, defaultPlanID int, ctx context.Context) error {
	if apiKeyID <= 0 {
		return fmt.Errorf("invalid API key id")
	}
	if err := ensureAPIKeyExists(apiKeyID, ctx); err != nil {
		return err
	}
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil {
		return err
	}
	uniqueIDs := make([]int, 0, len(planIDs)+1)
	seen := make(map[int]struct{}, len(planIDs)+1)
	for _, id := range planIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if defaultPlanID > 0 {
		if _, ok := seen[defaultPlanID]; !ok {
			uniqueIDs = append(uniqueIDs, defaultPlanID)
		}
	}
	if len(uniqueIDs) == 0 {
		return fmt.Errorf("at least one access plan is required")
	}
	// 不猜默认档：没点名就进「待配置」（没有默认），不拿列表第一个顶上。
	if err := ensureAccessPlanCache(ctx); err != nil {
		return err
	}
	allowedPlanIDs, restricted, err := userAllowedAccessPlanIDSet(apiKey.UserID, ctx)
	if err != nil {
		return err
	}
	for _, id := range uniqueIDs {
		plan, ok := accessPlanCache.Get(id)
		if !ok || !plan.Enabled {
			return fmt.Errorf("access plan %d not found or disabled", id)
		}
		if restricted {
			if _, ok := allowedPlanIDs[id]; !ok {
				return fmt.Errorf("access plan %q is not available for API key owner", plan.Slug)
			}
		}
	}

	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Where("api_key_id = ?", apiKeyID).Delete(&model.APIKeyAccessPlan{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	rows := make([]model.APIKeyAccessPlan, 0, len(uniqueIDs))
	for _, id := range uniqueIDs {
		rows = append(rows, model.APIKeyAccessPlan{
			APIKeyID:     apiKeyID,
			AccessPlanID: id,
			IsDefault:    id == defaultPlanID,
		})
	}
	if err := tx.Create(&rows).Error; err != nil {
		tx.Rollback()
		return err
	}
	// 管理员亲手设了子集：这把 Key 从「跟随主人主档」转成显式绑定，以后主人换主档不重写它。
	if err := tx.Model(&model.APIKey{}).Where("id = ?", apiKeyID).
		Update("access_plan_follows_user", false).Error; err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit().Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func APIKeyAccessPlanBindDefaultIfEmpty(apiKeyID int, ctx context.Context) error {
	if apiKeyID <= 0 {
		return fmt.Errorf("invalid API key id")
	}
	if err := ensureAPIKeyExists(apiKeyID, ctx); err != nil {
		return err
	}
	if err := ensureAccessPlanCache(ctx); err != nil {
		return err
	}
	if bindings, ok := apiKeyAccessPlanCache.Get(apiKeyID); ok && len(bindings) > 0 {
		return nil
	}
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil {
		return err
	}
	plan, err := accessPlanDefaultForUser(apiKey.UserID, ctx)
	if err != nil || plan == nil {
		// 主人没有确认的主档（未指派 / 待确认）：不物化绑定，也不拿站点默认冒充授权。
		return err
	}
	row := model.APIKeyAccessPlan{
		APIKeyID:     apiKeyID,
		AccessPlanID: plan.ID,
		IsDefault:    true,
	}
	if err := db.GetDB().WithContext(ctx).Create(&row).Error; err != nil {
		return err
	}
	return accessPlanRefreshCache(ctx)
}

func apiKeyForAccessPlanBinding(apiKeyID int, ctx context.Context) (model.APIKey, error) {
	if apiKey, ok := apiKeyCache.Get(apiKeyID); ok {
		return apiKey, nil
	}
	var apiKey model.APIKey
	if err := db.GetDB().WithContext(ctx).First(&apiKey, apiKeyID).Error; err != nil {
		return model.APIKey{}, fmt.Errorf("API key not found")
	}
	return apiKey, nil
}

// keyPlanBindings 是这把 Key **真正生效**的方案绑定，纯读，绝不写库。
//
// 顺序：
//  1. Key 自己的绑定（存在且非空）——显式绑定与已物化的跟随绑定都走这条；
//  2. 主人已确认的唯一主档——空绑定的 Key（迁移前的遗留、手工导入）按主人授权只读推导；
//  3. 主人没有任何绑定 / 主档待确认——返回 (nil, true)：有主人但没有可用主档，
//     选档不能拿站点默认去冒充授权（第 2 笔的严格路由在这里回 403）；
//  4. 无主 Key（user_id = 0，历史夹具）按站点默认推导，仅为保持存量行为。
//
// hasBindings=false 只表示「这把 Key 不属于任何档案体系」（apiKeyID <= 0 的内部直调），
// 调用方按无 Key 语义处理。
func keyPlanBindings(apiKeyID int, ctx context.Context) ([]model.APIKeyAccessPlan, bool, error) {
	if apiKeyID <= 0 {
		return nil, false, nil
	}
	if bindings, ok := apiKeyAccessPlanCache.Get(apiKeyID); ok && len(bindings) > 0 {
		return bindings, true, nil
	}
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil {
		return nil, false, err
	}
	if apiKey.UserID > 0 {
		if master, ok := userMasterPlanID(apiKey.UserID); ok {
			return []model.APIKeyAccessPlan{{
				APIKeyID:     apiKeyID,
				AccessPlanID: master,
				IsDefault:    true,
			}}, true, nil
		}
		return nil, true, nil
	}
	if plan, err := accessPlanDefault(ctx); err == nil && plan != nil {
		return []model.APIKeyAccessPlan{{
			APIKeyID:     apiKeyID,
			AccessPlanID: plan.ID,
			IsDefault:    true,
		}}, true, nil
	}
	return nil, false, nil
}

// ownerHasNoAccessPlan 报告这把 Key 的主人存在、但一张授权都没有（未指派注册）。
// 无主 Key（user_id = 0）与查不到的 Key 都返回 false：保持存量行为，由调用方按原样处理。
func ownerHasNoAccessPlan(apiKeyID int, ctx context.Context) bool {
	apiKey, err := apiKeyForAccessPlanBinding(apiKeyID, ctx)
	if err != nil || apiKey.UserID <= 0 {
		return false
	}
	bindings, ok := userAccessPlanCache.Get(apiKey.UserID)
	return !ok || len(bindings) == 0
}

func ensureAPIKeyExists(apiKeyID int, ctx context.Context) error {
	if apiKeyID <= 0 {
		return fmt.Errorf("invalid API key id")
	}
	if _, ok := apiKeyCache.Get(apiKeyID); ok {
		return nil
	}
	var count int64
	if err := db.GetDB().WithContext(ctx).Model(&model.APIKey{}).Where("id = ?", apiKeyID).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return fmt.Errorf("API key not found")
	}
	return nil
}

func attachAPIKeyAccessPlans(apiKey *model.APIKey) {
	if apiKey == nil || apiKey.ID <= 0 {
		return
	}
	bindings, ok := apiKeyAccessPlanCache.Get(apiKey.ID)
	if !ok || len(bindings) == 0 {
		return
	}
	sort.Slice(bindings, func(i, j int) bool {
		if bindings[i].IsDefault != bindings[j].IsDefault {
			return bindings[i].IsDefault
		}
		return bindings[i].AccessPlanID < bindings[j].AccessPlanID
	})
	apiKey.AccessPlanIDs = make([]int, 0, len(bindings))
	apiKey.AccessPlans = make([]model.AccessPlan, 0, len(bindings))
	apiKey.DefaultAccessPlanID = 0
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok {
			continue
		}
		apiKey.AccessPlanIDs = append(apiKey.AccessPlanIDs, binding.AccessPlanID)
		apiKey.AccessPlans = append(apiKey.AccessPlans, plan)
		if binding.IsDefault {
			apiKey.DefaultAccessPlanID = binding.AccessPlanID
		}
	}
}

func enabledBindings(bindings []model.APIKeyAccessPlan) []model.APIKeyAccessPlan {
	if len(bindings) == 0 {
		return nil
	}
	result := make([]model.APIKeyAccessPlan, 0, len(bindings))
	for _, binding := range bindings {
		plan, ok := accessPlanCache.Get(binding.AccessPlanID)
		if !ok || !plan.Enabled {
			continue
		}
		result = append(result, binding)
	}
	return result
}
