package op

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

var errDispatchDenied = errors.New("relay dispatch no longer authorized")

// RescueDispatchScope contains only server-derived facts about the original route.
// Cached facts may narrow its authority, but can never grant permission to send.
type RescueDispatchScope struct {
	KeyID, UserID, PlanID, RuleID int
	RequestModel, RouteModel      string
	Aliases                       []string
	OriginalTargets               []model.GroupItem
	Explicit, PlanRoute           bool
	OwnerMaster, HadMembers       bool
}

func (s *RescueDispatchScope) FreezeOwnerSource() {
	// Distinguish an inherited master from an originally unassigned/default request:
	// deleting the final owner grant must not turn the former into the latter.
	if !s.Explicit {
		master, ok := userMasterPlanID(s.UserID)
		s.OwnerMaster = ok && master == s.PlanID
	}
}

// CheckDispatch probes route eligibility when there is no prepared request yet.
// channelID == 0 checks only the principal and original plan after a wait.
func (s RescueDispatchScope) CheckDispatch(ctx context.Context, channelID int, wire string, poolFallback bool) error {
	return s.checkDispatch(ctx, channelID, wire, poolFallback, nil)
}

// CheckPreparedDispatch is the send boundary. Check the exact credential used
// to build this request, not a newly selected key or a process-local cache.
func (s RescueDispatchScope) CheckPreparedDispatch(ctx context.Context, channelID int, wire string, poolFallback bool, prepared model.ChannelKey) error {
	if channelID <= 0 || prepared.ChannelID != channelID || prepared.ID <= 0 || !prepared.Enabled || prepared.ChannelKey == "" {
		return errDispatchDenied
	}
	return s.checkDispatch(ctx, channelID, wire, poolFallback, &prepared)
}

func (s RescueDispatchScope) checkDispatch(ctx context.Context, channelID int, wire string, poolFallback bool, prepared *model.ChannelKey) error {
	if s.KeyID <= 0 || s.UserID <= 0 || s.RequestModel == "" {
		return errDispatchDenied
	}
	q := db.GetDB()
	if q == nil {
		return errDispatchDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	opts := &sql.TxOptions{}
	if name := q.Dialector.Name(); name == "postgres" || name == "mysql" {
		opts.Isolation = sql.LevelRepeatableRead
		opts.ReadOnly = true
	}
	return q.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var key model.APIKey
		if err := tx.Select("id", "user_id", "enabled", "expire_at", "revoked_at", "guest", "max_cost", "supported_models").
			Where("id = ? AND user_id = ?", s.KeyID, s.UserID).Take(&key).Error; err != nil {
			return err
		}
		if !key.Enabled || key.IsRevoked() || (key.ExpireAt > 0 && key.ExpireAt < time.Now().Unix()) {
			return errDispatchDenied
		}
		var owner model.User
		if err := tx.Select("id", "status", "role").Take(&owner, s.UserID).Error; err != nil {
			return err
		}
		owner.Normalize() // UserGet normalizes legacy empty status/role on initial auth.
		if !owner.IsActive() || GuestKeyAuthCheck(key, owner) != nil || !s.modelAllowed(key.SupportedModels) {
			return errDispatchDenied
		}
		plan, err := s.checkPlan(tx, owner)
		if err != nil || channelID == 0 {
			return err
		}
		var channel model.Channel
		if err := tx.Select("id", "enabled", "model", "custom_model", "selected_models", "model_mapping", "model_mapping_alias_only").
			Take(&channel, channelID).Error; err != nil {
			return err
		}
		if !channel.Enabled || wire == "" {
			return errDispatchDenied
		}
		if err := s.checkChannel(tx, plan, channel, wire, poolFallback); err != nil || prepared == nil {
			return err
		}
		// Keep credential material out of SQL parameters, diagnostics and errors.
		// Byte comparison in memory also avoids a case-insensitive DB collation.
		var current model.ChannelKey
		err = tx.Select("channel_key").Where("id = ? AND channel_id = ? AND enabled = ?", prepared.ID, channelID, true).
			Take(&current).Error
		if err != nil || subtle.ConstantTimeCompare([]byte(current.ChannelKey), []byte(prepared.ChannelKey)) != 1 {
			return errDispatchDenied
		}
		return nil
	}, opts)
}

func (s RescueDispatchScope) modelAllowed(allowed string) bool {
	if IsModelSupported(allowed, s.RequestModel) {
		return true
	}
	for _, alias := range s.Aliases {
		if IsModelSupported(allowed, alias) {
			return true
		}
	}
	return false
}

func (s RescueDispatchScope) checkPlan(tx *gorm.DB, owner model.User) (model.AccessPlan, error) {
	var plan model.AccessPlan
	var keys []model.APIKeyAccessPlan
	if err := tx.Select("access_plan_id", "is_default").Where("api_key_id = ?", s.KeyID).Find(&keys).Error; err != nil {
		return plan, err
	}
	var grants []model.UserAccessPlan
	if err := tx.Select("access_plan_id", "is_default").Where("user_id = ?", s.UserID).Find(&grants).Error; err != nil {
		return plan, err
	}
	if s.PlanID == 0 {
		var count int64
		if err := tx.Model(&plan).Where("enabled = ?", true).Count(&count).Error; err != nil {
			return plan, err
		}
		if s.Explicit || len(keys) != 0 || len(grants) != 0 || count != 0 {
			return plan, errDispatchDenied
		}
		return plan, nil
	}
	if err := tx.Select("id", "route_profile_id", "enabled", "is_default").Take(&plan, s.PlanID).Error; err != nil {
		return plan, err
	}
	if !plan.Enabled {
		return plan, errDispatchDenied
	}
	ownerGranted, master, defaults := false, 0, 0
	for _, row := range grants {
		ownerGranted = ownerGranted || row.AccessPlanID == s.PlanID
		if row.IsDefault {
			master, defaults = row.AccessPlanID, defaults+1
		}
	}
	if s.Explicit {
		if !ownerGranted && !(len(grants) == 0 && owner.IsAdmin()) {
			return plan, errDispatchDenied
		}
		for _, row := range keys {
			if row.AccessPlanID == s.PlanID {
				return plan, nil
			}
		}
		return plan, errDispatchDenied
	}
	// A new explicit binding cannot expand a request admitted on the pool fallback.
	if len(keys) != 0 {
		return plan, errDispatchDenied
	}
	if s.OwnerMaster {
		if defaults == 1 && master == s.PlanID {
			return plan, nil
		}
		return plan, errDispatchDenied
	}
	if len(grants) != 0 || !plan.IsDefault {
		return plan, errDispatchDenied
	}
	return plan, nil
}

func (s RescueDispatchScope) checkChannel(tx *gorm.DB, plan model.AccessPlan, ch model.Channel, wire string, fallback bool) error {
	fold := func(v string) string { return strings.ToLower(model.CleanOneMillionCapabilityModelName(v)) }
	var rules []model.AccessRouteRule
	if plan.RouteProfileID > 0 {
		if err := tx.Select("id", "request_model", "fallback_mode").Where("route_profile_id = ?", plan.RouteProfileID).
			Find(&rules).Error; err != nil {
			return err
		}
	}
	var rule *model.AccessRouteRule
	for i := range rules {
		if fold(rules[i].RequestModel) == fold(s.RouteModel) {
			rule = &rules[i]
			break
		}
	}
	if s.RuleID != 0 && (rule == nil || rule.ID != s.RuleID) {
		return errDispatchDenied
	}
	// Original and current permission both have to allow spilling out of a rule.
	// A rule disappearing cannot become a pool grant. Newly added rules also bind.
	if fallback && s.PlanRoute {
		// An automatic spill must not become a route around a removed plan
		// member. The original rule must still authorize at least one original
		// target; an original channel itself is never reclassified as pool-only.
		live := false
		for _, item := range s.OriginalTargets {
			if item.ChannelID == ch.ID {
				fallback = false
				break
			}
			if live {
				continue
			}
			var origin model.Channel
			err := tx.Select("id", "enabled", "model", "custom_model", "selected_models", "model_mapping", "model_mapping_alias_only").
				Take(&origin, item.ChannelID).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if origin.Enabled {
				err = s.checkChannel(tx, plan, origin, item.ModelName, false)
				if err != nil && !errors.Is(err, errDispatchDenied) {
					return err
				}
				live = err == nil
			}
		}
		if fallback && !live {
			return errDispatchDenied
		}
	}
	if s.Explicit || (s.PlanRoute && !fallback) || (rule != nil && (!fallback || rule.FallbackMode == model.AccessRouteFallbackNone)) {
		if rule == nil {
			return errDispatchDenied
		}
		var targets []model.AccessRouteTarget
		if err := tx.Select("upstream_model").Where("route_rule_id = ? AND channel_id = ? AND enabled = ?", rule.ID, ch.ID, true).
			Find(&targets).Error; err != nil {
			return err
		}
		for _, target := range targets {
			if fold(target.UpstreamModel) != fold(wire) {
				continue
			}
			// No cache: check available wire names and hidden-original aliases using
			// the same spelling rules as routeTargetVisible.
			selected := normalizeRouteChannelModels(model.ChannelSelectedModelNames(ch)...)
			if _, ok := selected[fold(wire)]; !ok {
				continue
			}
			if _, hidden := model.ChannelHiddenOriginalModelSet(&ch)[fold(rule.RequestModel)]; hidden {
				mapped, ok := model.ModelMappingLookup(ch.ModelMapping, rule.RequestModel)
				if !ok || fold(mapped) != fold(wire) || fold(rule.RequestModel) == fold(wire) {
					continue
				}
			}
			members, err := accessPlanMemberChannelIDsTx(tx, plan.ID)
			if err != nil {
				return err
			}
			if members[ch.ID] || (!s.HadMembers && len(members) == 0) {
				return nil
			}
		}
		return errDispatchDenied
	}
	current, ok := channelWireModel(ch, s.RouteModel)
	if !ok || fold(current) != fold(wire) {
		return errDispatchDenied
	}
	return nil
}
