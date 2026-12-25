package op

import (
	"context"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func AccessPlanUpdateRouteTargets(accessPlanID int, targets []model.AccessRouteTarget, ctx context.Context) (model.AccessPlan, error) {
	lockPlanWrite()
	defer unlockPlanWrite()
	plan, err := accessPlanLoadForWrite(accessPlanID, ctx)
	if err != nil {
		return model.AccessPlan{}, err
	}

	var affectedChannels []int
	err = db.WriteTx(ctx, func(tx *gorm.DB) error {
		// Re-read and lock the plan + shared route profile inside the transaction;
		// a pre-lock snapshot may be stale on PostgreSQL concurrent writers.
		if _, err := lockAccessPlansAndProfilesTx(tx, []int{accessPlanID}); err != nil {
			return err
		}
		lockedPlan, err := lockAccessPlanRowTx(tx, accessPlanID)
		if err != nil {
			return err
		}
		plan = lockedPlan
		// Lock every channel touched by this plan write in ascending ID order before
		// mutating shared membership/route tables (same order as channel CAS writes).
		preMembers, preErr := accessPlanMemberChannelIDsTx(tx, plan.ID)
		if preErr != nil {
			return preErr
		}
		preTargetChs, preErr := accessPlanProfileTargetChannelIDsTx(tx, plan.RouteProfileID)
		if preErr != nil {
			return preErr
		}
		preLockIDs := make([]int, 0, len(preMembers)+len(preTargetChs)+len(targets))
		for id := range preMembers {
			preLockIDs = append(preLockIDs, id)
		}
		for id := range preTargetChs {
			preLockIDs = append(preLockIDs, id)
		}
		for _, target := range targets {
			if target.ChannelID > 0 {
				preLockIDs = append(preLockIDs, target.ChannelID)
			}
		}
		if _, err := lockChannelsByIDTx(tx, preLockIDs); err != nil {
			return err
		}
		// Re-read memberships/targets after locking channels so a concurrently added
		// row is never dropped without a revision bump.
		preMembers, preErr = accessPlanMemberChannelIDsTx(tx, plan.ID)
		if preErr != nil {
			return preErr
		}
		preTargetChs, preErr = accessPlanProfileTargetChannelIDsTx(tx, plan.RouteProfileID)
		if preErr != nil {
			return preErr
		}
		oldProfileTargetChs := preTargetChs
		for id := range preMembers {
			preLockIDs = append(preLockIDs, id)
		}
		for id := range preTargetChs {
			preLockIDs = append(preLockIDs, id)
		}
		if _, err := lockChannelsByIDTx(tx, preLockIDs); err != nil {
			return err
		}
		var existingRules []model.AccessRouteRule
		if err := tx.Where("route_profile_id = ?", plan.RouteProfileID).Find(&existingRules).Error; err != nil {
			return err
		}
		existingRuleByModel := make(map[string]model.AccessRouteRule, len(existingRules))
		for _, rule := range existingRules {
			existingRuleByModel[strings.ToLower(model.CleanOneMillionCapabilityModelName(rule.RequestModel))] = rule
		}

		var ruleIDs []int
		if err := tx.Model(&model.AccessRouteRule{}).Where("route_profile_id = ?", plan.RouteProfileID).Pluck("id", &ruleIDs).Error; err != nil {
			return err
		}
		if len(ruleIDs) > 0 {
			if err := tx.Where("route_rule_id IN ?", ruleIDs).Delete(&model.AccessRouteTarget{}).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("route_profile_id = ?", plan.RouteProfileID).Delete(&model.AccessRouteRule{}).Error; err != nil {
			return err
		}

		type routeBucket struct {
			rule         model.AccessRouteRule
			targets      []model.AccessRouteTarget
			seenChannels map[int]bool
		}
		buckets := make(map[string]*routeBucket)
		order := make([]string, 0)

		modeByKey := make(map[string]model.GroupMode)
		for _, target := range targets {
			cleanRequest := model.CleanOneMillionCapabilityModelName(strings.TrimSpace(target.RequestModel))
			cleanUpstream := model.CleanOneMillionCapabilityModelName(target.UpstreamModel)
			if cleanRequest == "" || target.ChannelID <= 0 || cleanUpstream == "" {
				continue
			}
			key := strings.ToLower(cleanRequest)
			if _, decided := modeByKey[key]; decided {
				continue
			}
			if target.Mode != 0 {
				modeByKey[key] = target.Mode
			}
		}

		for _, target := range targets {
			target.AccessPlanID = accessPlanID
			normalizeAccessRouteTarget(&target)
			requestModel := strings.TrimSpace(target.RequestModel)
			cleanRequest := model.CleanOneMillionCapabilityModelName(requestModel)
			if cleanRequest == "" || target.ChannelID <= 0 || target.UpstreamModel == "" {
				continue
			}
			key := strings.ToLower(cleanRequest)
			bucket, ok := buckets[key]
			if !ok {
				mode := modeByKey[key]
				if mode == 0 {
					if existing, ok := existingRuleByModel[key]; ok {
						mode = existing.Mode
					}
				}
				if mode == 0 {
					mode = model.GroupModeFillFirst
				}
				rule := model.AccessRouteRule{
					RouteProfileID:        plan.RouteProfileID,
					RequestModel:          cleanRequest,
					Mode:                  mode,
					BillingModelSource:    target.BillingModelSource,
					BillingModelOverride:  model.CleanOneMillionCapabilityModelName(target.BillingModelOverride),
					FallbackMode:          target.FallbackMode,
					SystemPromptOverride:  strings.TrimSpace(target.SystemPromptOverride),
					PromptOverrideMode:    target.PromptOverrideMode,
					PromptOverrideEnabled: target.PromptOverrideEnabled,
					PromptAudience:        target.PromptAudience,
				}
				if existing, ok := existingRuleByModel[key]; ok {
					keepRulePrompt(&rule, existing)
				}
				normalizeAccessRouteRule(&rule)
				bucket = &routeBucket{
					rule:         rule,
					seenChannels: make(map[int]bool),
				}
				buckets[key] = bucket
				order = append(order, key)
			}

			if bucket.seenChannels[target.ChannelID] {
				continue
			}
			bucket.seenChannels[target.ChannelID] = true

			p := target.Priority
			if bucket.rule.Mode == model.GroupModeSpread {
				p = 1
			} else if p < 1 {
				p = 1
			}

			bucket.targets = append(bucket.targets, model.AccessRouteTarget{
				ChannelID:     target.ChannelID,
				UpstreamModel: target.UpstreamModel,
				Priority:      p,
				Weight:        target.Weight,
				Enabled:       target.Enabled,
			})
		}

		for _, key := range order {
			bucket := buckets[key]
			if bucket.rule.Mode == model.GroupModeSpread {
				bucket.rule.PriorityOverridden = false
			} else {
				bucket.rule.PriorityOverridden = true
			}

			if err := tx.Create(&bucket.rule).Error; err != nil {
				return err
			}
			for i := range bucket.targets {
				bucket.targets[i].RouteRuleID = bucket.rule.ID
			}
			if len(bucket.targets) > 0 {
				disabled := disabledRouteTargetIndexes(bucket.targets)
				if err := tx.Create(&bucket.targets).Error; err != nil {
					return err
				}
				if err := restoreDisabledRouteTargets(tx, bucket.targets, disabled); err != nil {
					return err
				}
			}
		}

		existingMembers, err := accessPlanMemberChannelIDsTx(tx, plan.ID)
		if err != nil {
			return err
		}
		memberChannels := make([]int, 0, len(existingMembers)+len(targets))
		for channelID := range existingMembers {
			memberChannels = append(memberChannels, channelID)
			affectedChannels = append(affectedChannels, channelID)
		}
		// Old profile targets were deleted above (shared profile full replace):
		// they must stay in the revision bump set even though they no longer exist
		// in the post-mutation target query.
		for channelID := range oldProfileTargetChs {
			affectedChannels = append(affectedChannels, channelID)
		}
		for _, key := range order {
			for _, target := range buckets[key].targets {
				memberChannels = append(memberChannels, target.ChannelID)
				affectedChannels = append(affectedChannels, target.ChannelID)
			}
		}
		if err := replaceAccessPlanMembersTx(tx, plan.ID, memberChannels); err != nil {
			return err
		}
		_, err = bumpChannelRevisionsTx(tx, affectedChannels)
		return err
	})
	if err != nil {
		return model.AccessPlan{}, err
	}
	for _, id := range sortedDistinctChannelPlanIDs(affectedChannels) {
		if err := channelRefreshCacheByID(id, ctx); err != nil {
			markChannelSyncPending(id, err)
		}
	}
	if err := accessPlanRefreshCache(ctx); err != nil {
		return model.AccessPlan{}, err
	}
	return accessPlanGetCached(accessPlanID, ctx)
}
