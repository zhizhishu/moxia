package op

import (
	"context"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func refreshChannelsAfterAccessPlanWrite(ctx context.Context, ids []int) {
	for _, channelID := range sortedDistinctChannelPlanIDs(ids) {
		if err := channelRefreshCacheByID(channelID, ctx); err != nil {
			markChannelSyncPending(channelID, err)
		}
	}
}

func routeProfileTargetChannelIDsTx(tx *gorm.DB, ruleIDs []int) ([]int, error) {
	if len(ruleIDs) == 0 || !tx.Migrator().HasTable(&model.AccessRouteTarget{}) {
		return nil, nil
	}
	var channels []int
	if err := tx.Model(&model.AccessRouteTarget{}).
		Where("route_rule_id IN ?", ruleIDs).
		Distinct().
		Pluck("channel_id", &channels).Error; err != nil {
		return nil, err
	}
	return sortedDistinctChannelPlanIDs(channels), nil
}

func accessRouteProfileDeleteQ2(id int, ctx context.Context) error {
	var affected []int
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if tx.Migrator().HasTable(&model.AccessPlan{}) {
			var planIDs []int
			if err := tx.Model(&model.AccessPlan{}).
				Where("route_profile_id = ?", id).
				Pluck("id", &planIDs).Error; err != nil {
				return err
			}
			if err := lockAccessPlanWriteScopeTx(tx, planIDs, []int{id}, nil); err != nil {
				return err
			}
		} else if err := lockAccessRouteProfileRowsTx(tx, []int{id}); err != nil {
			return err
		}
		var ruleIDs []int
		if tx.Migrator().HasTable(&model.AccessRouteRule{}) {
			if err := tx.Model(&model.AccessRouteRule{}).
				Where("route_profile_id = ?", id).
				Pluck("id", &ruleIDs).Error; err != nil {
				return err
			}
		}
		channels, err := routeProfileTargetChannelIDsTx(tx, ruleIDs)
		if err != nil {
			return err
		}
		if _, err := lockChannelsByIDTx(tx, channels); err != nil {
			return err
		}
		// Re-read under the shared plan/profile/channel locks before deleting.
		if err := tx.Model(&model.AccessRouteRule{}).
			Where("route_profile_id = ?", id).
			Pluck("id", &ruleIDs).Error; err != nil {
			return err
		}
		moreChannels, err := routeProfileTargetChannelIDsTx(tx, ruleIDs)
		if err != nil {
			return err
		}
		affected = sortedDistinctChannelPlanIDs(append(channels, moreChannels...))
		if _, err := lockChannelsByIDTx(tx, affected); err != nil {
			return err
		}
		if len(ruleIDs) > 0 {
			if err := tx.Where("route_rule_id IN ?", ruleIDs).Delete(&model.AccessRouteTarget{}).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("route_profile_id = ?", id).Delete(&model.AccessRouteRule{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&model.AccessRouteProfile{}, id).Error; err != nil {
			return err
		}
		_, err = bumpChannelRevisionsTx(tx, affected)
		return err
	}); err != nil {
		return err
	}
	refreshChannelsAfterAccessPlanWrite(ctx, affected)
	return accessPlanRefreshCache(ctx)
}

func accessRouteRuleDeleteQ2(id int, ctx context.Context) error {
	var affected []int
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		var rule model.AccessRouteRule
		if err := tx.Select("id", "route_profile_id").First(&rule, id).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil
			}
			return err
		}
		if err := lockAccessPlanWriteScopeTx(tx, nil, []int{rule.RouteProfileID}, nil); err != nil {
			return err
		}
		var current model.AccessRouteRule
		if err := tx.Select("id", "route_profile_id").First(&current, id).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return nil
			}
			return err
		}
		if current.RouteProfileID != rule.RouteProfileID {
			rule = current
			if err := lockAccessPlanWriteScopeTx(tx, nil, []int{rule.RouteProfileID}, nil); err != nil {
				return err
			}
		}
		channels, err := routeProfileTargetChannelIDsTx(tx, []int{id})
		if err != nil {
			return err
		}
		if _, err := lockChannelsByIDTx(tx, channels); err != nil {
			return err
		}
		moreChannels, err := routeProfileTargetChannelIDsTx(tx, []int{id})
		if err != nil {
			return err
		}
		affected = sortedDistinctChannelPlanIDs(append(channels, moreChannels...))
		if _, err := lockChannelsByIDTx(tx, affected); err != nil {
			return err
		}
		if err := tx.Where("route_rule_id = ?", id).Delete(&model.AccessRouteTarget{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&model.AccessRouteRule{}, id).Error; err != nil {
			return err
		}
		_, err = bumpChannelRevisionsTx(tx, affected)
		return err
	}); err != nil {
		return err
	}
	refreshChannelsAfterAccessPlanWrite(ctx, affected)
	return accessPlanRefreshCache(ctx)
}
