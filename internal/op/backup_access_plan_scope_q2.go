package op

import (
	"fmt"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// importedAccessScopeQ2 is the union of old and new ownership touched by an
// incremental backup import. It drives both the shared plan -> profile ->
// channel lock order and the channel revision bump set.
type importedAccessScopeQ2 struct {
	planIDs    map[int]struct{}
	profileIDs map[int]struct{}
	channelIDs map[int]struct{}
}

func newImportedAccessScopeQ2() importedAccessScopeQ2 {
	return importedAccessScopeQ2{
		planIDs:    make(map[int]struct{}),
		profileIDs: make(map[int]struct{}),
		channelIDs: make(map[int]struct{}),
	}
}

func (s *importedAccessScopeQ2) addPlan(id int) {
	if id > 0 {
		s.planIDs[id] = struct{}{}
	}
}

func (s *importedAccessScopeQ2) addProfile(id int) {
	if id > 0 {
		s.profileIDs[id] = struct{}{}
	}
}

func (s *importedAccessScopeQ2) addChannel(id int) {
	if id > 0 {
		s.channelIDs[id] = struct{}{}
	}
}

func (s importedAccessScopeQ2) planList() []int {
	out := make([]int, 0, len(s.planIDs))
	for id := range s.planIDs {
		out = append(out, id)
	}
	return sortedDistinctChannelPlanIDs(out)
}

func (s importedAccessScopeQ2) profileList() []int {
	out := make([]int, 0, len(s.profileIDs))
	for id := range s.profileIDs {
		out = append(out, id)
	}
	return sortedDistinctChannelPlanIDs(out)
}

func (s importedAccessScopeQ2) channelList() []int {
	out := make([]int, 0, len(s.channelIDs))
	for id := range s.channelIDs {
		out = append(out, id)
	}
	return sortedDistinctChannelPlanIDs(out)
}

func collectImportedAccessScopeQ2(tx *gorm.DB, dump *model.DBDump) (importedAccessScopeQ2, error) {
	scope := newImportedAccessScopeQ2()
	if tx == nil || dump == nil {
		return scope, nil
	}
	hasPlan := tx.Migrator().HasTable(&model.AccessPlan{})
	hasRule := tx.Migrator().HasTable(&model.AccessRouteRule{})
	hasTarget := tx.Migrator().HasTable(&model.AccessRouteTarget{})
	hasMember := tx.Migrator().HasTable(&model.AccessPlanChannel{})

	for _, row := range dump.AccessRouteProfiles {
		scope.addProfile(row.ID)
	}
	for _, row := range dump.AccessRouteRules {
		scope.addProfile(row.RouteProfileID)
	}
	for _, row := range dump.AccessPlans {
		scope.addPlan(row.ID)
		scope.addProfile(row.RouteProfileID)
	}
	for _, row := range dump.AccessPlanChannels {
		scope.addPlan(row.PlanID)
		scope.addChannel(row.ChannelID)
	}
	for _, row := range dump.UserAccessPlans {
		scope.addPlan(row.AccessPlanID)
	}
	for _, row := range dump.APIKeyAccessPlans {
		scope.addPlan(row.AccessPlanID)
	}
	for _, row := range dump.AccessRouteTargets {
		scope.addChannel(row.ChannelID)
	}

	planChannelIDs := make([]int, 0, len(dump.AccessPlanChannels))
	for _, row := range dump.AccessPlanChannels {
		if row.ID > 0 {
			planChannelIDs = append(planChannelIDs, row.ID)
		}
	}
	if hasMember && len(planChannelIDs) > 0 {
		var oldRows []model.AccessPlanChannel
		if err := tx.Select("id", "plan_id", "channel_id").
			Where("id IN ?", sortedDistinctChannelPlanIDs(planChannelIDs)).
			Find(&oldRows).Error; err != nil {
			return scope, fmt.Errorf("read old access plan memberships: %w", err)
		}
		for _, row := range oldRows {
			scope.addPlan(row.PlanID)
			scope.addChannel(row.ChannelID)
		}
	}

	routeTargetIDs := make([]int, 0, len(dump.AccessRouteTargets))
	newTargetRuleIDs := make([]int, 0, len(dump.AccessRouteTargets))
	for _, row := range dump.AccessRouteTargets {
		if row.ID > 0 {
			routeTargetIDs = append(routeTargetIDs, row.ID)
		}
		if row.RouteRuleID > 0 {
			newTargetRuleIDs = append(newTargetRuleIDs, row.RouteRuleID)
		}
	}
	oldTargetRuleIDs := make([]int, 0)
	if hasTarget && len(routeTargetIDs) > 0 {
		var oldTargets []model.AccessRouteTarget
		if err := tx.Select("id", "route_rule_id", "channel_id").
			Where("id IN ?", sortedDistinctChannelPlanIDs(routeTargetIDs)).
			Find(&oldTargets).Error; err != nil {
			return scope, fmt.Errorf("read old route targets: %w", err)
		}
		for _, row := range oldTargets {
			scope.addChannel(row.ChannelID)
			if row.RouteRuleID > 0 {
				oldTargetRuleIDs = append(oldTargetRuleIDs, row.RouteRuleID)
			}
		}
	}

	ruleIDs := make([]int, 0, len(dump.AccessRouteRules)+len(oldTargetRuleIDs)+len(newTargetRuleIDs))
	for _, row := range dump.AccessRouteRules {
		if row.ID > 0 {
			ruleIDs = append(ruleIDs, row.ID)
		}
	}
	ruleIDs = append(ruleIDs, oldTargetRuleIDs...)
	ruleIDs = append(ruleIDs, newTargetRuleIDs...)
	ruleIDs = sortedDistinctChannelPlanIDs(ruleIDs)
	if hasRule && len(ruleIDs) > 0 {
		var oldRules []model.AccessRouteRule
		if err := tx.Select("id", "route_profile_id").
			Where("id IN ?", ruleIDs).
			Find(&oldRules).Error; err != nil {
			return scope, fmt.Errorf("read old route rules: %w", err)
		}
		for _, row := range oldRules {
			scope.addProfile(row.RouteProfileID)
		}
	}

	planIDs := scope.planList()
	if hasPlan && len(planIDs) > 0 {
		var oldPlans []model.AccessPlan
		if err := tx.Select("id", "route_profile_id").
			Where("id IN ?", planIDs).
			Find(&oldPlans).Error; err != nil {
			return scope, fmt.Errorf("read old access plans: %w", err)
		}
		for _, row := range oldPlans {
			scope.addProfile(row.RouteProfileID)
		}
	}

	// Old memberships of every touched plan (including plans moved by row id).
	if hasMember && len(scope.planIDs) > 0 {
		var channels []int
		if err := tx.Model(&model.AccessPlanChannel{}).
			Where("plan_id IN ?", scope.planList()).
			Distinct().
			Pluck("channel_id", &channels).Error; err != nil {
			return scope, fmt.Errorf("read old plan member channels: %w", err)
		}
		for _, id := range channels {
			scope.addChannel(id)
		}
	}

	// Targets under rules belonging to touched profiles, plus sibling plans and
	// their members (shared route-profile writes span all of them).
	if hasRule && hasTarget && len(scope.profileIDs) > 0 {
		var profileRuleIDs []int
		if err := tx.Model(&model.AccessRouteRule{}).
			Where("route_profile_id IN ?", scope.profileList()).
			Pluck("id", &profileRuleIDs).Error; err != nil {
			return scope, fmt.Errorf("read route rules in touched profiles: %w", err)
		}
		if len(profileRuleIDs) > 0 {
			var channels []int
			if err := tx.Model(&model.AccessRouteTarget{}).
				Where("route_rule_id IN ?", sortedDistinctChannelPlanIDs(profileRuleIDs)).
				Distinct().
				Pluck("channel_id", &channels).Error; err != nil {
				return scope, fmt.Errorf("read target channels in touched profiles: %w", err)
			}
			for _, id := range channels {
				scope.addChannel(id)
			}
		}
	}
	if hasPlan && len(scope.profileIDs) > 0 {
		var siblingPlanIDs []int
		if err := tx.Model(&model.AccessPlan{}).
			Where("route_profile_id IN ?", scope.profileList()).
			Pluck("id", &siblingPlanIDs).Error; err != nil {
			return scope, fmt.Errorf("read sibling plans: %w", err)
		}
		for _, id := range siblingPlanIDs {
			scope.addPlan(id)
		}
		if hasMember && len(siblingPlanIDs) > 0 {
			var channels []int
			if err := tx.Model(&model.AccessPlanChannel{}).
				Where("plan_id IN ?", sortedDistinctChannelPlanIDs(siblingPlanIDs)).
				Distinct().
				Pluck("channel_id", &channels).Error; err != nil {
				return scope, fmt.Errorf("read sibling member channels: %w", err)
			}
			for _, id := range channels {
				scope.addChannel(id)
			}
		}
	}
	return scope, nil
}

func lockImportedAccessScopeQ2(tx *gorm.DB, scope importedAccessScopeQ2) error {
	if err := lockAccessPlanRowsTx(tx, scope.planList()); err != nil {
		return err
	}
	if err := lockAccessRouteProfileRowsTx(tx, scope.profileList()); err != nil {
		return err
	}
	_, err := lockChannelsByIDTx(tx, scope.channelList())
	return err
}
