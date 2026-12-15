package op

import (
	"context"
	"sort"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// AccessPlanSyncEnabledChannels reconciles channel targets for every access plan
// that has a route profile, regardless of plan enabled state or AutoSyncChannels.
// AutoSyncChannels remains an API-compatible field and does not gate this path.
//
// For each existing route rule it:
//   - removes targets whose channel is disabled or no longer serves the model
//   - deduplicates same-rule/same-channel rows, keeping the lowest target ID
//   - updates surviving UpstreamModel to the current served name
//   - adds missing targets, but only for the plan's explicit member channels
//   - spread: all desired priorities = 1 and PriorityOverridden = false. A rule left with
//     zero targets keeps its overridden flag: there is no number left to normalize, and that
//     flag is the only "hand-tuned" marker the closing prune pass respects.
//   - fill-first without override: priorities 1..N by ascending channel ID
//   - fill-first with override: preserves survivor order and appends after max priority
//   - once EVERY plan has been processed: deletes rules that are left with zero targets and
//     carry no customization at all (bare dead shells — see access_plan_sync_prune.go).
//     Any prompt / billing / fallback / hand-tuned-priority customization keeps the rule.
//
// 显式成员是这条同步的硬边界：没有 (plan_id, channel_id) 成员关系的渠道，同步**一行目标都不建**。
// 「渠道启用了 + 模型对得上」不等于「这个方案要它」—— 按那个口径补行，等于把全站渠道默认塞进
// 每个方案（VIP 的请求能打到只有 SVIP 才该用的渠道）。没勾选的渠道只留给管理员逐档确认。
// 旧的自动目标行不因「不是成员」被删（没有可靠来源，删掉等于替管理员改存量路由），但停用/删除/
// 不再服务该模型的渠道仍按原口径清理。
//
// Missing rules are created from served request models using the global
// route_mode_override default (spread or fill_first), again only for channels the
// plan explicitly lists as members — a model served solely by non-member channels
// never grows a rule here.
func AccessPlanSyncEnabledChannels(ctx context.Context) error {
	if err := ensureAccessPlanCache(ctx); err != nil {
		return err
	}

	allChannels := channelCache.GetAll()
	// Fail-safe: an empty channel cache almost certainly means it isn't loaded yet, and
	// reconciling against "zero channels" would nuke every route target.
	if len(allChannels) == 0 {
		// ...but "the last channel was just deleted" also looks like an empty cache, and that
		// case must still clean up after itself. Ask the database, the only authority on
		// whether the empty cache is stale or the truth:
		//   channels exist + empty cache → cache not loaded yet → keep the old no-op;
		//   no channels in the DB        → the pool really is empty → run the pass so the dead
		//                                  shells left behind by the delete get pruned.
		var persistedChannels int64
		if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Count(&persistedChannels).Error; err != nil {
			return err
		}
		if persistedChannels > 0 {
			return nil
		}
	}

	enabledByID := make(map[int]map[string]servedModel)
	hiddenByID := make(map[int]map[string]struct{})
	for _, ch := range allChannels {
		if ch.Enabled {
			enabledByID[ch.ID] = channelServedModels(ch)
			hiddenByID[ch.ID] = model.ChannelHiddenOriginalModelSet(&ch)
		}
	}
	// An existing rule's spelling takes precedence over the canonical alias.
	forRule := func(id int, request, key string) (servedModel, bool) {
		sm, ok := enabledByID[id][key]
		request = model.CleanOneMillionCapabilityModelName(request)
		if ok && request != sm.request && len(allChannels[id].ModelMapping) > 0 {
			wire, serves := channelWireModel(allChannels[id], request)
			return servedModel{request, wire}, serves
		}
		return sm, ok
	}

	channelIDs := make([]int, 0, len(enabledByID))
	for id := range enabledByID {
		channelIDs = append(channelIDs, id)
	}
	sort.Ints(channelIDs)

	overrideRaw, _ := SettingGetString(model.SettingKeyRouteModeOverride)
	// Route-target default mirrors the relay's "spread unless overridden" contract:
	// empty/unknown → spread (round-robin); only an explicit fill_first override
	// concentrates onto the priority order.
	globalDefaultMode := model.GroupModeSpread
	switch strings.ToLower(strings.TrimSpace(overrideRaw)) {
	case "spread":
		globalDefaultMode = model.GroupModeSpread
	case "fill_first":
		globalDefaultMode = model.GroupModeFillFirst
	}

	// 显式成员快照：没有这一行的渠道不得被同步补进目标侧（见上方注释）。
	membersByPlan, err := accessPlanMemberChannelIDsByPlan(db.GetDB().WithContext(ctx))
	if err != nil {
		return err
	}

	tx := db.GetDB().WithContext(ctx).Begin()
	if err := tx.Error; err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
			panic(r)
		}
	}()

	changed := false

	planMap := accessPlanCache.GetAll()
	plans := make([]model.AccessPlan, 0, len(planMap))
	for _, p := range planMap {
		plans = append(plans, p)
	}
	sort.Slice(plans, func(i, j int) bool {
		return plans[i].ID < plans[j].ID
	})
	for _, plan := range plans {
		if plan.RouteProfile == nil || plan.RouteProfileID <= 0 {
			continue
		}
		// 这个档的成员集合。空集合 = 一个渠道都没勾选过：同步只能做清理，不能新建目标行。
		members := membersByPlan[plan.ID]

		// 规则连同它的目标行必须从**本事务**里读（Preload Targets），不能照抄调用开始前的缓存
		// 快照：同一个路由档案可能被多个方案共用，前一个档的 pass 刚建过规则/目标行时，兄弟档
		// 拿着旧快照会以为「还没有」，于是重复插一条同 (route_profile_id, request_model) 的规则或
		// 同 (route_rule_id, channel_id) 的目标行 —— 两者都撞唯一索引，整遍同步直接失败。
		rules := make([]model.AccessRouteRule, 0, len(plan.RouteProfile.Rules))
		if err := tx.Preload("Targets").
			Where("route_profile_id = ?", plan.RouteProfileID).
			Find(&rules).Error; err != nil {
			tx.Rollback()
			return err
		}
		sort.Slice(rules, func(i, j int) bool {
			return rules[i].ID < rules[j].ID
		})

		existingRuleModels := make(map[string]struct{}, len(rules))

		for _, rule := range rules {
			ruleModel := strings.ToLower(model.CleanOneMillionCapabilityModelName(rule.RequestModel))
			if ruleModel == "" {
				continue
			}
			existingRuleModels[ruleModel] = struct{}{}

			targets := make([]model.AccessRouteTarget, len(rule.Targets))
			copy(targets, rule.Targets)
			sort.Slice(targets, func(i, j int) bool {
				return targets[i].ID < targets[j].ID
			})

			var survivors []model.AccessRouteTarget
			seenChannel := make(map[int]bool)
			paused := false
			for _, t := range targets {
				_, hidden := hiddenByID[t.ChannelID][ruleModel]
				if hidden && strings.EqualFold(model.CleanOneMillionCapabilityModelName(t.UpstreamModel), ruleModel) {
					// Keep direct rows out of both dedup and priority normalization.
					// A distinct B -> C alias can still serve this same rule.
					paused = true
					if t.Enabled {
						if err := tx.Model(&t).Update("enabled", false).Error; err != nil {
							tx.Rollback()
							return err
						}
						changed = true
					}
					continue
				}
				if _, serves := forRule(t.ChannelID, rule.RequestModel, ruleModel); !serves || seenChannel[t.ChannelID] {
					if err := tx.Delete(&model.AccessRouteTarget{}, t.ID).Error; err != nil {
						tx.Rollback()
						return err
					}
					changed = true
					continue
				}
				seenChannel[t.ChannelID] = true
				survivors = append(survivors, t)
			}
			// Delete duplicates first, so changing the lowest-ID survivor's
			// upstream cannot collide with a higher-ID row on the unique key.
			for _, t := range survivors {
				sm, _ := forRule(t.ChannelID, rule.RequestModel, ruleModel)
				if t.UpstreamModel != sm.upstream {
					if err := tx.Model(&model.AccessRouteTarget{}).Where("id = ?", t.ID).Update("upstream_model", sm.upstream).Error; err != nil {
						tx.Rollback()
						return err
					}
					changed = true
				}
			}

			if rule.Mode == model.GroupModeSpread {
				if rule.PriorityOverridden && len(survivors) > 0 && !paused {
					if err := tx.Model(&model.AccessRouteRule{}).Where("id = ?", rule.ID).Update("priority_overridden", false).Error; err != nil {
						tx.Rollback()
						return err
					}
					changed = true
				}
				for _, s := range survivors {
					if s.Priority != 1 {
						if err := tx.Model(&model.AccessRouteTarget{}).Where("id = ?", s.ID).Update("priority", 1).Error; err != nil {
							tx.Rollback()
							return err
						}
						changed = true
					}
				}
			}
			// 分层轮询(6, IsSpreadFamily) 与纯轮询(1) 一样按「新渠道进最低层」补渠道，但绝不重排/清零既有数字：
			// 那些数字是管理员在画布上显式设的分层，被同步抹掉就等于按钮失效（用户 2026-09-30 要求）。
			if rule.Mode.IsSpreadFamily() {
				for _, chID := range channelIDs {
					if !members[chID] {
						// 档外渠道：一行都不建。
						continue
					}
					sm, serves := forRule(chID, rule.RequestModel, ruleModel)
					if !serves || seenChannel[chID] {
						continue
					}
					newTarget := model.AccessRouteTarget{
						RouteRuleID:   rule.ID,
						ChannelID:     chID,
						UpstreamModel: sm.upstream,
						Priority:      1,
						Weight:        1,
						Enabled:       true,
					}
					if err := tx.Create(&newTarget).Error; err != nil {
						tx.Rollback()
						return err
					}
					changed = true
				}
			} else {
				if !rule.PriorityOverridden {
					desiredChIDs := make([]int, 0)
					for _, chID := range channelIDs {
						if !members[chID] {
							continue
						}
						if _, serves := forRule(chID, rule.RequestModel, ruleModel); serves {
							desiredChIDs = append(desiredChIDs, chID)
						}
					}
					desiredPriority := make(map[int]int, len(desiredChIDs))
					for idx, chID := range desiredChIDs {
						desiredPriority[chID] = idx + 1
					}
					for _, s := range survivors {
						if !members[s.ChannelID] {
							// 非成员的存量目标行不改数字：desiredPriority 里没有它（取到的 expected 会是 0），
							// 跟着重排就把它写成 0 号优先级了。
							continue
						}
						expected := desiredPriority[s.ChannelID]
						if s.Priority != expected {
							if err := tx.Model(&model.AccessRouteTarget{}).Where("id = ?", s.ID).Update("priority", expected).Error; err != nil {
								tx.Rollback()
								return err
							}
							changed = true
						}
					}
					for _, chID := range desiredChIDs {
						if seenChannel[chID] {
							continue
						}
						sm, _ := forRule(chID, rule.RequestModel, ruleModel)
						newTarget := model.AccessRouteTarget{
							RouteRuleID:   rule.ID,
							ChannelID:     chID,
							UpstreamModel: sm.upstream,
							Priority:      desiredPriority[chID],
							Weight:        1,
							Enabled:       true,
						}
						if err := tx.Create(&newTarget).Error; err != nil {
							tx.Rollback()
							return err
						}
						changed = true
					}
				} else {
					hasSurvivor := len(survivors) > 0
					nextPriority := 1
					if hasSurvivor {
						maxP := survivors[0].Priority
						for _, s := range survivors[1:] {
							if s.Priority > maxP {
								maxP = s.Priority
							}
						}
						nextPriority = maxP + 1
					}
					for _, chID := range channelIDs {
						if !members[chID] {
							continue
						}
						sm, serves := forRule(chID, rule.RequestModel, ruleModel)
						if !serves || seenChannel[chID] {
							continue
						}
						newTarget := model.AccessRouteTarget{
							RouteRuleID:   rule.ID,
							ChannelID:     chID,
							UpstreamModel: sm.upstream,
							Priority:      nextPriority,
							Weight:        1,
							Enabled:       true,
						}
						nextPriority++
						if err := tx.Create(&newTarget).Error; err != nil {
							tx.Rollback()
							return err
						}
						changed = true
					}
				}
			}
		}

		missingModels := make(map[string]string)
		for _, chID := range channelIDs {
			if !members[chID] {
				continue
			}
			for mKey, sm := range enabledByID[chID] {
				if _, exists := existingRuleModels[mKey]; exists {
					continue
				}
				if _, seen := missingModels[mKey]; !seen {
					missingModels[mKey] = sm.request
				}
			}
		}

		missingKeys := make([]string, 0, len(missingModels))
		for k := range missingModels {
			missingKeys = append(missingKeys, k)
		}
		sort.Strings(missingKeys)

		for _, mKey := range missingKeys {
			reqModel := missingModels[mKey]
			// 先算出这个模型在成员里的渠道，再建规则：没有任何成员渠道服务该模型时，
			// 连规则都不该长出来（空规则会让画布多一个永远无候选的桶）。
			var ruleChIDs []int
			for _, chID := range channelIDs {
				if !members[chID] {
					continue
				}
				if _, serves := forRule(chID, reqModel, mKey); serves {
					ruleChIDs = append(ruleChIDs, chID)
				}
			}
			if len(ruleChIDs) == 0 {
				continue
			}
			newRule := model.AccessRouteRule{
				RouteProfileID:     plan.RouteProfileID,
				RequestModel:       reqModel,
				Mode:               globalDefaultMode,
				PriorityOverridden: false,
				FallbackMode:       model.AccessRouteFallbackReturnGroup,
				BillingModelSource: model.AccessBillingModelSourceRequest,
				PromptOverrideMode: model.PromptOverrideModeBefore,
			}
			if err := tx.Create(&newRule).Error; err != nil {
				tx.Rollback()
				return err
			}
			changed = true

			for idx, chID := range ruleChIDs {
				sm, _ := forRule(chID, reqModel, mKey)
				p := 1
				if globalDefaultMode != model.GroupModeSpread {
					p = idx + 1
				}
				newTarget := model.AccessRouteTarget{
					RouteRuleID:   newRule.ID,
					ChannelID:     chID,
					UpstreamModel: sm.upstream,
					Priority:      p,
					Weight:        1,
					Enabled:       true,
				}
				if err := tx.Create(&newTarget).Error; err != nil {
					tx.Rollback()
					return err
				}
			}
		}
	}

	// 0 目标空壳清理：必须放在**所有**方案都处理完之后（同一路由档案可能被多个方案共用，兄弟档
	// 还要用的目标行/规则不能被前一个档的收尾误删），并且读事务内的写后状态而不是缓存快照。
	if pruned, err := pruneBareEmptyAccessRouteRulesTx(tx, plans); err != nil {
		tx.Rollback()
		return err
	} else if pruned {
		changed = true
	}

	if err := tx.Commit().Error; err != nil {
		return err
	}
	if changed {
		return accessPlanRefreshCache(ctx)
	}
	return nil
}

// Only newly unhidden, still selected direct rows on this channel may wake.
// With a single enabled bit, this deliberately includes prior manual stops
// on those same direct rows. Alias targets and unrelated stops are untouched.
func restoreUnhiddenTargetsTx(tx *gorm.DB, old, next model.Channel) (bool, error) {
	unhidden := model.ChannelHiddenOriginalModelSet(&old)
	for key := range model.ChannelHiddenOriginalModelSet(&next) {
		delete(unhidden, key)
	}
	if len(unhidden) == 0 || old.ID != next.ID || !tx.Migrator().HasTable(&model.AccessRouteTarget{}) {
		return false, nil
	}
	selected := normalizeRouteChannelModels(model.ChannelSelectedModelNames(next)...)
	var rows []struct {
		ID            int
		RequestModel  string
		UpstreamModel string
	}
	if err := tx.Table("access_route_targets AS t").
		Select("t.id, r.request_model, t.upstream_model").
		Joins("JOIN access_route_rules AS r ON r.id = t.route_rule_id").
		Where("t.channel_id = ? AND t.enabled = ?", next.ID, false).Scan(&rows).Error; err != nil {
		return false, err
	}
	var ids []int
	for _, row := range rows {
		key := strings.ToLower(model.CleanOneMillionCapabilityModelName(row.RequestModel))
		_, restore := unhidden[key]
		_, allowed := selected[key]
		if restore && allowed && strings.EqualFold(key, model.CleanOneMillionCapabilityModelName(row.UpstreamModel)) {
			ids = append(ids, row.ID)
		}
	}
	if len(ids) == 0 {
		return false, nil
	}
	result := tx.Model(&model.AccessRouteTarget{}).
		Where("channel_id = ? AND id IN ? AND enabled = ?", next.ID, ids, false).Update("enabled", true)
	return result.RowsAffected > 0, result.Error
}
