package op

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/snapshot"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/cache"
	"github.com/zhizhishu/moxia/internal/utils/xstrings"
	"gorm.io/gorm"
)

var channelCache = snapshot.Channels

var channelKeyCache = cache.New[int, model.ChannelKey](16)

var channelKeyCacheNeedUpdate = make(map[int]struct{})

var channelKeyCacheNeedUpdateLock sync.Mutex

// ErrChannelQueueSettings：渠道排队旋钮本身不合法（负数或 QueueSize>0 无并发上限），handler 据此回 400。
var ErrChannelQueueSettings = errors.New("channel queue settings are invalid")

func ChannelList(ctx context.Context) ([]model.Channel, error) {
	channels := make([]model.Channel, 0, channelCache.Len())
	for _, channel := range channelCache.GetAll() {
		channels = append(channels, channel)
	}
	return channels, nil
}

func ChannelCreate(channel *model.Channel, ctx context.Context) error {
	normalizeChannelCreateModels(channel)
	if !model.ValidPromptOverrideMode(channel.PromptOverrideMode) {
		return fmt.Errorf("invalid prompt override mode")
	}
	model.NormalizePromptOverride(&channel.PromptOverrideEnabled, &channel.PromptOverrideMode, channel.SystemPromptOverride)
	wantEnabled := channel.Enabled
	disabledKeys := make([]int, 0)
	for i, k := range channel.Keys {
		if !k.Enabled {
			disabledKeys = append(disabledKeys, i)
		}
	}
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(channel).Error; err != nil {
			return err
		}
		if !wantEnabled {
			if err := persistDisabledAfterCreate(tx, &model.Channel{}, []int{channel.ID}); err != nil {
				return err
			}
			channel.Enabled = false
		}
		keyIDs := make([]int, 0, len(disabledKeys))
		for _, i := range disabledKeys {
			keyIDs = append(keyIDs, channel.Keys[i].ID)
			channel.Keys[i].Enabled = false
		}
		return persistDisabledAfterCreate(tx, &model.ChannelKey{}, keyIDs)
	}); err != nil {
		return err
	}
	channelCache.Set(channel.ID, *channel)
	for _, k := range channel.Keys {
		if k.ID != 0 {
			channelKeyCache.Set(k.ID, k)
		}
	}
	return nil
}

func normalizeChannelCreateModels(channel *model.Channel) {
	if channel == nil {
		return
	}
	rawSelectedModels := append([]string(nil), channel.SelectedModels...)
	rawLegacyModels := xstrings.SplitTrimCompact(",", channel.Model, channel.CustomModel)
	channel.ModelMapping = model.NormalizeModelMapping(channel.ModelMapping)
	channel.DiscoveredModels = model.NormalizeChannelModelNames(channel.DiscoveredModels)
	if len(channel.SelectedModels) > 0 {
		channel.SelectedModels = model.NormalizeChannelModelNames(channel.SelectedModels)
		channel.Model = strings.Join(channel.SelectedModels, ",")
		channel.CustomModel = ""
	} else {
		channel.SelectedModels = model.ChannelSelectedModelNames(*channel)
	}
	if channel.Type == outbound.OutboundTypeAnthropic &&
		(model.ModelNamesWantAnthropicContext1M(rawSelectedModels) ||
			model.ModelNamesWantAnthropicContext1M(rawLegacyModels)) {
		channel.AnthropicContext1M = true
	}
}

func channelSelectionAfterLegacyUpdate(oldChannel model.Channel, req *model.ChannelUpdateRequest) []string {
	if req == nil {
		return model.ChannelSelectedModelNames(oldChannel)
	}
	nextModel := oldChannel.Model
	if req.Model != nil {
		nextModel = *req.Model
	}
	nextCustomModel := oldChannel.CustomModel
	if req.CustomModel != nil {
		nextCustomModel = *req.CustomModel
	}
	return model.SplitChannelModelCSV(nextModel, nextCustomModel)
}

func ChannelBaseUrlUpdate(channelID int, baseUrl []model.BaseUrl) error {
	ch, ok := channelCache.Get(channelID)
	if !ok {
		return fmt.Errorf("channel not found")
	}
	// Copy to decouple callers from internal cache storage.
	if baseUrl == nil {
		ch.BaseUrls = nil
	} else {
		cp := make([]model.BaseUrl, len(baseUrl))
		copy(cp, baseUrl)
		ch.BaseUrls = cp
	}
	channelCache.Set(channelID, ch)
	return nil
}

func ChannelEnabled(id int, enabled bool, ctx context.Context) error {
	oldChannel, ok := channelCache.Get(id)
	if !ok {
		return fmt.Errorf("channel not found")
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", id).Update("enabled", enabled).Error; err != nil {
		return err
	}
	oldChannel.Enabled = enabled
	channelCache.Set(id, oldChannel)
	return nil
}

func ChannelDel(id int, ctx context.Context) error {
	ch, ok := channelCache.Get(id)
	if !ok {
		return fmt.Errorf("channel not found")
	}

	// 开启事务
	tx := db.GetDB().WithContext(ctx).Begin()
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	// 删除渠道 keys
	if err := tx.Where("channel_id = ?", id).Delete(&model.ChannelKey{}).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to delete channel keys: %w", err)
	}

	// 删除统计数据
	if err := tx.Where("channel_id = ?", id).Delete(&model.StatsChannel{}).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to delete channel stats: %w", err)
	}

	// 删除渠道
	if err := tx.Delete(&model.Channel{}, id).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to delete channel: %w", err)
	}

	if err := tx.Commit().Error; err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	// 删除缓存
	channelCache.Del(id)
	for _, k := range ch.Keys {
		if k.ID != 0 {
			channelKeyCache.Del(k.ID)
		}
	}
	StatsChannelDel(id)

	return nil
}

func ChannelLLMList(ctx context.Context) ([]model.LLMChannel, error) {
	models := []model.LLMChannel{}
	for _, channel := range channelCache.GetAll() {
		modelNames := model.ChannelSelectedModelNames(channel)
		for _, modelName := range modelNames {
			if modelName == "" {
				continue
			}
			models = append(models, model.LLMChannel{
				Name:        modelName,
				Enabled:     channel.Enabled,
				ChannelID:   channel.ID,
				ChannelName: channel.Name,
				ChannelType: channel.Type,
			})
		}
	}
	return models, nil
}

func ChannelGet(id int, ctx context.Context) (*model.Channel, error) {
	channel, ok := channelCache.Get(id)
	if !ok {
		return nil, fmt.Errorf("channel not found")
	}
	return &channel, nil
}
