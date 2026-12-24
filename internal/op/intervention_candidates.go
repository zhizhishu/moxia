package op

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

var ErrInterventionRevoked = errors.New("origin authorization is no longer available")

// InterventionOrigin carries only server-derived identity and actual first-route pairs.
// Do not store the incoming request, credentials, or mutable channel objects in the registry.
type InterventionOrigin struct {
	UserID, APIKeyID, PlanID, RuleID int
	Explicit, UsedRule, HadMembers   bool
	OwnerMaster                      bool
	RequestModel, RouteModel         string
	Pairs                            []InterventionPair
}

type InterventionPair struct {
	ChannelID int
	ModelName string
}

type InterventionKey struct {
	ID     int    `json:"id"`
	Remark string `json:"remark,omitempty"`
}

type InterventionChannel struct {
	ChannelID   int               `json:"channel_id"`
	ChannelName string            `json:"channel_name"`
	ModelName   string            `json:"model_name"`
	Keys        []InterventionKey `json:"keys"`
}

// Read only the model/alias fields needed for eligibility; no channel credential is loaded.
const interventionChannelFields = "id, name, model, custom_model, selected_models, model_mapping, model_mapping_alias_only"

// Record the same owner-master source the first route used; an origin plan is
// an identity, not a new authorization to consult a different default later.
func InterventionOwnerMaster(userID, planID int) bool {
	master, ok := userMasterPlanID(userID)
	return ok && planID > 0 && master == planID
}

func InterventionCandidates(ctx context.Context, origin InterventionOrigin) ([]InterventionChannel, error) {
	if origin.APIKeyID <= 0 || origin.UserID <= 0 || origin.RouteModel == "" || len(origin.Pairs) == 0 {
		return nil, ErrInterventionRevoked
	}
	var result []InterventionChannel
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		plan, held, err := interventionPlan(tx, origin)
		if err != nil {
			return err
		}
		pairs, useTargets, err := interventionTargets(tx, origin, plan, held)
		if err != nil {
			return err
		}
		ids := make([]int, 0, len(origin.Pairs))
		for _, pair := range origin.Pairs {
			ids = append(ids, pair.ChannelID)
		}
		var channels []model.Channel
		if err := tx.Select(interventionChannelFields).Where("enabled = ? AND id IN ?", true, ids).Find(&channels).Error; err != nil {
			return err
		}
		byID := make(map[int]model.Channel, len(channels))
		for _, ch := range channels {
			byID[ch.ID] = ch
		}
		var keys []model.ChannelKey
		if err := tx.Select("id, channel_id, remark").Where("enabled = ? AND channel_id IN ?", true, ids).Order("id").Find(&keys).Error; err != nil {
			return err
		}
		keysByID := make(map[int][]InterventionKey)
		for _, k := range keys {
			// Local quarantine may precede its persistence; it may narrow, never expand the DB set.
			live, ok := channelKeyCache.Get(k.ID)
			if !ok || !live.Enabled || live.ChannelID != k.ChannelID {
				continue
			}
			keysByID[k.ChannelID] = append(keysByID[k.ChannelID], InterventionKey{ID: k.ID, Remark: k.Remark})
		}
		seen := make(map[InterventionPair]bool)
		for _, p := range origin.Pairs {
			ch, ok := byID[p.ChannelID]
			if !ok || seen[p] || len(keysByID[p.ChannelID]) == 0 {
				continue
			}
			if useTargets {
				if !pairs[InterventionPair{ChannelID: p.ChannelID, ModelName: strings.ToLower(p.ModelName)}] {
					continue
				}
			} else if wire, ok := channelWireModel(ch, origin.RouteModel); !ok || !strings.EqualFold(wire, p.ModelName) {
				continue
			}
			seen[p] = true
			result = append(result, InterventionChannel{p.ChannelID, ch.Name, p.ModelName, keysByID[ch.ID]})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func interventionPlan(tx *gorm.DB, origin InterventionOrigin) (model.AccessPlan, bool, error) {
	var plan model.AccessPlan
	var key model.APIKey
	err := tx.Select("id, user_id, enabled, expire_at, revoked_at, guest, supported_models, max_cost").
		Where("id = ? AND user_id = ? AND enabled = ?", origin.APIKeyID, origin.UserID, true).Take(&key).Error
	if err != nil || key.IsRevoked() || (key.ExpireAt > 0 && key.ExpireAt < time.Now().Unix()) {
		return plan, false, ErrInterventionRevoked
	}
	var owner model.User
	if err := tx.Select("id, status, role").First(&owner, origin.UserID).Error; err != nil {
		return plan, false, ErrInterventionRevoked
	}
	owner.Normalize()
	if !owner.IsActive() ||
		GuestKeyAuthCheck(key, owner) != nil || (!IsModelSupported(key.SupportedModels, origin.RequestModel) && !IsModelSupported(key.SupportedModels, origin.RouteModel)) {
		return plan, false, ErrInterventionRevoked
	}
	var own []model.APIKeyAccessPlan
	var grants []model.UserAccessPlan
	if err := tx.Where("api_key_id = ?", key.ID).Find(&own).Error; err != nil {
		return plan, false, err
	}
	if err := tx.Where("user_id = ?", owner.ID).Find(&grants).Error; err != nil {
		return plan, false, err
	}
	want := origin.PlanID
	if want > 0 {
		if err := tx.Select("id, is_default, route_profile_id").Where("enabled = ?", true).First(&plan, want).Error; err != nil {
			return plan, false, ErrInterventionRevoked
		}
	}
	if len(own) > 0 {
		// Explicit origin is tied to the grant, not today's default. Conversely,
		// an inferred request cannot borrow an intervening explicit binding.
		if want <= 0 || !origin.Explicit {
			return plan, false, ErrInterventionRevoked
		}
		hasKey, hasUser := false, len(grants) == 0 && owner.IsAdmin()
		for _, b := range own {
			hasKey = hasKey || b.AccessPlanID == want
		}
		for _, g := range grants {
			hasUser = hasUser || g.AccessPlanID == want
		}
		if !hasKey || !hasUser {
			return plan, false, ErrInterventionRevoked
		}
		return plan, true, nil
	}
	if origin.Explicit {
		return plan, false, ErrInterventionRevoked
	}
	// Unbound keys follow the owner's confirmed master; a changed master is not
	// permission to move an in-flight request to another plan.
	if origin.OwnerMaster {
		defaults := 0
		for _, g := range grants {
			if g.IsDefault {
				defaults++
				if g.AccessPlanID != want {
					return plan, false, ErrInterventionRevoked
				}
			}
		}
		if defaults != 1 {
			return plan, false, ErrInterventionRevoked
		}
	} else if len(grants) != 0 || (want > 0 && !plan.IsDefault) {
		return plan, false, ErrInterventionRevoked
	} else if want == 0 {
		var active int64
		if err := tx.Model(&model.AccessPlan{}).Where("enabled = ?", true).Count(&active).Error; err != nil || active != 0 {
			return plan, false, ErrInterventionRevoked
		}
	}
	return plan, false, nil
}

// A targeted origin may never promote its request to the fallback pool. A pool
// origin with a newly matching rule is restricted by that rule, never broadened by it.
func interventionTargets(tx *gorm.DB, o InterventionOrigin, plan model.AccessPlan, held bool) (map[InterventionPair]bool, bool, error) {
	if o.UsedRule && o.RuleID <= 0 {
		return nil, true, ErrInterventionRevoked
	}
	only := o.UsedRule || o.Explicit || held
	targets := make(map[InterventionPair]bool)
	var rules []model.AccessRouteRule
	if plan.RouteProfileID > 0 {
		if err := tx.Select("id, request_model, fallback_mode").Where("route_profile_id = ?", plan.RouteProfileID).Order("id").Find(&rules).Error; err != nil {
			return nil, true, err
		}
	}
	for _, rule := range rules {
		request := model.CleanOneMillionCapabilityModelName(rule.RequestModel)
		if !strings.EqualFold(request, model.CleanOneMillionCapabilityModelName(o.RouteModel)) {
			continue
		}
		if o.RuleID != 0 && rule.ID != o.RuleID {
			return nil, true, ErrInterventionRevoked
		}
		// A route that originally fell back through this exact rule retains its
		// pool source only while fallback is still allowed. A newly appearing
		// rule on an old naked pool always narrows it, even with no live target.
		if !only && o.RuleID != 0 && rule.FallbackMode != model.AccessRouteFallbackNone {
			return nil, false, nil
		}
		var rows []model.AccessRouteTarget
		if err := tx.Select("channel_id, upstream_model").Where("route_rule_id = ? AND enabled = ?", rule.ID, true).Find(&rows).Error; err != nil {
			return nil, true, err
		}
		ids := make([]int, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ChannelID)
		}
		var channels []model.Channel
		if len(ids) > 0 {
			if err := tx.Select(interventionChannelFields).Where("enabled = ? AND id IN ?", true, ids).Find(&channels).Error; err != nil {
				return nil, true, err
			}
		}
		members, err := accessPlanMemberChannelIDsTx(tx, plan.ID)
		if err != nil {
			return nil, true, err
		}
		byID := make(map[int]model.Channel, len(channels))
		for _, ch := range channels {
			byID[ch.ID] = ch
		}
		for _, row := range rows {
			ch, ok := byID[row.ChannelID]
			wire := model.CleanOneMillionCapabilityModelName(row.UpstreamModel)
			if !ok {
				continue
			}
			if _, ok := normalizeRouteChannelModels(model.ChannelSelectedModelNames(ch)...)[strings.ToLower(wire)]; !ok {
				continue
			}
			if _, hidden := model.ChannelHiddenOriginalModelSet(&ch)[strings.ToLower(request)]; hidden {
				mapped, ok := channelWireModel(ch, request)
				if !ok || !strings.EqualFold(mapped, wire) {
					continue
				}
			}
			if (!o.HadMembers && len(members) == 0) || members[ch.ID] {
				targets[InterventionPair{ch.ID, strings.ToLower(wire)}] = true
			}
		}
		return targets, true, nil
	}
	if o.RuleID != 0 {
		return nil, true, ErrInterventionRevoked
	}
	return targets, only, nil
}
