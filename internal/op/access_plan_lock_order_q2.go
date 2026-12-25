package op

import (
	"errors"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// lockAccessRouteProfileRowsTx locks route-profile rows in ascending id order.
// A dangling profile reference is treated as an absent row (nothing to lock).
func lockAccessRouteProfileRowsTx(tx *gorm.DB, profileIDs []int) error {
	if !tx.Migrator().HasTable(&model.AccessRouteProfile{}) {
		return nil
	}
	for _, id := range sortedDistinctChannelPlanIDs(profileIDs) {
		if err := lockAccessRouteProfileRowTx(tx, id); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	return nil
}

// lockAccessPlansAndProfilesTx establishes the shared plan -> route-profile
// lock order. Plans sharing any touched route profile are locked too because
// route/member writers mutate profile-level rules/targets across sibling plans.
// All plans are collected before taking any plan row lock so a single high-id
// plan never inverts the ascending plan lock order.
func lockAccessPlansAndProfilesTx(tx *gorm.DB, planIDs []int) ([]int, error) {
	ids := sortedDistinctChannelPlanIDs(planIDs)
	profileSet := make(map[int]struct{})
	addProfiles := func(rows []int) bool {
		added := false
		for _, id := range rows {
			if id <= 0 {
				continue
			}
			if _, ok := profileSet[id]; !ok {
				profileSet[id] = struct{}{}
				added = true
			}
		}
		return added
	}
	profileList := func() []int {
		out := make([]int, 0, len(profileSet))
		for id := range profileSet {
			out = append(out, id)
		}
		return sortedDistinctChannelPlanIDs(out)
	}
	hasPlan := tx.Migrator().HasTable(&model.AccessPlan{})
	if len(ids) > 0 && hasPlan {
		var profileIDs []int
		if err := tx.Model(&model.AccessPlan{}).
			Where("id IN ?", ids).
			Distinct().
			Pluck("route_profile_id", &profileIDs).Error; err != nil {
			return nil, err
		}
		addProfiles(profileIDs)
	}
	if len(profileSet) > 0 && hasPlan {
		var siblingPlanIDs []int
		if err := tx.Model(&model.AccessPlan{}).
			Where("route_profile_id IN ?", profileList()).
			Pluck("id", &siblingPlanIDs).Error; err != nil {
			return nil, err
		}
		ids = sortedDistinctChannelPlanIDs(append(ids, siblingPlanIDs...))
	}
	if err := lockAccessPlanRowsTx(tx, ids); err != nil {
		return nil, err
	}
	// Re-read profiles under the plan row locks; include any profile a plan moved
	// to just before we acquired the row lock.
	if len(ids) > 0 && hasPlan {
		var currentProfiles []int
		if err := tx.Model(&model.AccessPlan{}).
			Where("id IN ?", ids).
			Distinct().
			Pluck("route_profile_id", &currentProfiles).Error; err != nil {
			return nil, err
		}
		addProfiles(currentProfiles)
	}
	if err := lockAccessRouteProfileRowsTx(tx, profileList()); err != nil {
		return nil, err
	}
	return profileList(), nil
}

// lockAccessPlanGraphForChannelTx takes the canonical plan -> profile locks
// before a channel-side membership write locks the channel row. Callers must
// still lock the channel and re-read memberships inside the transaction.
func lockAccessPlanGraphForChannelTx(tx *gorm.DB, channelID int, wantPlanIDs []int) error {
	planIDs := append([]int(nil), wantPlanIDs...)
	if channelID > 0 && tx.Migrator().HasTable(&model.AccessPlanChannel{}) {
		var current []int
		if err := tx.Model(&model.AccessPlanChannel{}).
			Where("channel_id = ?", channelID).
			Pluck("plan_id", &current).Error; err != nil {
			return err
		}
		planIDs = append(planIDs, current...)
	}
	_, err := lockAccessPlansAndProfilesTx(tx, planIDs)
	return err
}

// lockAccessPlanWriteScopeTx locks plans -> profiles -> channels in ascending
// order for writes that touch a known set of plans/profiles/channels.
func lockAccessPlanWriteScopeTx(tx *gorm.DB, planIDs, profileIDs, channelIDs []int) error {
	allPlans := append([]int(nil), planIDs...)
	allProfiles := append([]int(nil), profileIDs...)
	if tx.Migrator().HasTable(&model.AccessPlan{}) && len(allPlans) > 0 {
		var planProfiles []int
		if err := tx.Model(&model.AccessPlan{}).
			Where("id IN ?", sortedDistinctChannelPlanIDs(allPlans)).
			Distinct().
			Pluck("route_profile_id", &planProfiles).Error; err != nil {
			return err
		}
		allProfiles = append(allProfiles, planProfiles...)
	}
	if tx.Migrator().HasTable(&model.AccessRouteRule{}) && len(allProfiles) > 0 {
		var ruleProfiles []int
		if err := tx.Model(&model.AccessRouteRule{}).
			Where("route_profile_id IN ?", sortedDistinctChannelPlanIDs(allProfiles)).
			Distinct().
			Pluck("route_profile_id", &ruleProfiles).Error; err != nil {
			return err
		}
		allProfiles = append(allProfiles, ruleProfiles...)
	}
	allProfiles = sortedDistinctChannelPlanIDs(allProfiles)
	if tx.Migrator().HasTable(&model.AccessPlan{}) && len(allProfiles) > 0 {
		var plans []int
		if err := tx.Model(&model.AccessPlan{}).
			Where("route_profile_id IN ?", allProfiles).
			Pluck("id", &plans).Error; err != nil {
			return err
		}
		allPlans = append(allPlans, plans...)
	}
	if err := lockAccessPlanRowsTx(tx, allPlans); err != nil {
		return err
	}
	if err := lockAccessRouteProfileRowsTx(tx, allProfiles); err != nil {
		return err
	}
	_, err := lockChannelsByIDTx(tx, channelIDs)
	return err
}
