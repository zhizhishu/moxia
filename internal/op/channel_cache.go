package op

import (
	"context"
	"strings"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/transformer/outbound"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"github.com/zhizhishu/octopus/internal/utils/xstrings"
)

func channelRefreshCache(ctx context.Context) error {
	channels := []model.Channel{}
	if err := db.GetDB().WithContext(ctx).
		Preload("Keys").
		Preload("Stats").
		Find(&channels).Error; err != nil {
		log.Warnf("failed to get channels: %v", err)
		return err
	}
	channelSnapshot := make(map[int]model.Channel, len(channels))
	keySnapshot := make(map[int]model.ChannelKey)
	for _, channel := range channels {
		normalizeChannelRuntimeModels(&channel)
		channelSnapshot[channel.ID] = channel
		for _, k := range channel.Keys {
			if k.ID != 0 {
				keySnapshot[k.ID] = k
			}
		}
	}
	channelCache.ReplaceAll(channelSnapshot)
	channelKeyCache.ReplaceAll(keySnapshot)
	channelKeyCacheNeedUpdateLock.Lock()
	channelKeyCacheNeedUpdate = make(map[int]struct{})
	channelKeyCacheNeedUpdateLock.Unlock()
	return nil
}

func channelRefreshCacheByID(id int, ctx context.Context) error {
	if old, ok := channelCache.Get(id); ok {
		for _, k := range old.Keys {
			if k.ID != 0 {
				channelKeyCache.Del(k.ID)
			}
		}
	}
	var channel model.Channel
	if err := db.GetDB().WithContext(ctx).
		Preload("Keys").
		Preload("Stats").
		First(&channel, id).Error; err != nil {
		return err
	}
	normalizeChannelRuntimeModels(&channel)
	channelCache.Set(channel.ID, channel)
	for _, k := range channel.Keys {
		if k.ID != 0 {
			channelKeyCache.Set(k.ID, k)
		}
	}
	return nil
}

func normalizeChannelRuntimeModels(channel *model.Channel) {
	if channel == nil {
		return
	}
	rawSelected := append([]string(nil), channel.SelectedModels...)
	rawLegacy := xstrings.SplitTrimCompact(",", channel.Model, channel.CustomModel)
	channel.DiscoveredModels = model.NormalizeChannelModelNames(channel.DiscoveredModels)
	if len(channel.SelectedModels) > 0 {
		channel.SelectedModels = model.NormalizeChannelModelNames(channel.SelectedModels)
	} else {
		channel.SelectedModels = model.ChannelSelectedModelNames(*channel)
	}
	channel.Model = strings.Join(channel.SelectedModels, ",")
	channel.CustomModel = ""
	if channel.Type == outbound.OutboundTypeAnthropic &&
		(model.ModelNamesWantAnthropicContext1M(rawSelected) || model.ModelNamesWantAnthropicContext1M(rawLegacy)) {
		channel.AnthropicContext1M = true
	}
}
