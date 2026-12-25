package op

import (
	"context"
	"strings"
	"sync"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/xstrings"
)

// channelCachePublishMu serializes publication of the channel snapshot and the
// derived key snapshot. Refresh/probe results only replace a cached channel when
// their committed ConfigRevision/CredentialGeneration is not older than the
// published row, so a slow async refresh can never overwrite a newer commit.
var channelCachePublishMu sync.Mutex

func channelSnapshotNewerOrEqual(candidate, current model.Channel) bool {
	if candidate.ConfigRevision != current.ConfigRevision {
		return candidate.ConfigRevision > current.ConfigRevision
	}
	return candidate.CredentialGeneration >= current.CredentialGeneration
}

// preserveMeasuredBaseURLDelays keeps cache-only probe measurements for URLs that
// still exist after a commit/refresh (the DB stores the URL list, delays are runtime).
func preserveMeasuredBaseURLDelays(fetched *model.Channel, existing model.Channel) {
	if fetched == nil || len(fetched.BaseUrls) == 0 || len(existing.BaseUrls) == 0 {
		return
	}
	delays := make(map[string]int, len(existing.BaseUrls))
	for _, item := range existing.BaseUrls {
		if item.URL != "" && item.Delay > 0 {
			delays[item.URL] = item.Delay
		}
	}
	for i := range fetched.BaseUrls {
		if fetched.BaseUrls[i].Delay != 0 {
			continue
		}
		if delay, ok := delays[fetched.BaseUrls[i].URL]; ok {
			fetched.BaseUrls[i].Delay = delay
		}
	}
}

func publishChannelSnapshotLocked(channel model.Channel) bool {
	if current, ok := channelCache.Get(channel.ID); ok && !channelSnapshotNewerOrEqual(channel, current) {
		return false
	}
	if old, ok := channelCache.Get(channel.ID); ok {
		for _, k := range old.Keys {
			if k.ID != 0 {
				channelKeyCache.Del(k.ID)
			}
		}
	}
	channelCache.Set(channel.ID, channel)
	for _, k := range channel.Keys {
		if k.ID != 0 {
			channelKeyCache.Set(k.ID, k)
		}
	}
	return true
}

func channelRefreshCache(ctx context.Context) error {
	channels := []model.Channel{}
	if err := db.GetDB().WithContext(ctx).
		Preload("Keys").
		Preload("Stats").
		Find(&channels).Error; err != nil {
		log.Warnf("failed to get channels: %v", err)
		return err
	}
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	// Merge against the currently published snapshot: a channel commit that landed
	// between the SELECT above and this lock has a newer revision and must win.
	current := channelCache.GetAll()
	merged := make(map[int]model.Channel, len(channels))
	keySnapshot := make(map[int]model.ChannelKey)
	for _, channel := range channels {
		if existing, ok := current[channel.ID]; ok {
			if !channelSnapshotNewerOrEqual(channel, existing) {
				channel = existing
			} else {
				preserveMeasuredBaseURLDelays(&channel, existing)
			}
		}
		normalizeChannelRuntimeModels(&channel)
		merged[channel.ID] = channel
		for _, k := range channel.Keys {
			if k.ID != 0 {
				keySnapshot[k.ID] = k
			}
		}
	}
	// Preserve cache-only rows created concurrently after the SELECT? No: deleted
	// rows absent from DB are intentionally removed, but channels newer than the
	// SELECT are preserved only if still present in current and absent from query
	// (i.e. created after the snapshot started).
	for id, existing := range current {
		if _, seen := merged[id]; seen {
			continue
		}
		if existing.ConfigRevision > 0 {
			// A row that did not exist when the query ran could have been created
			// concurrently; check whether it is still in the DB before dropping.
			var count int64
			if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", id).Count(&count).Error; err == nil && count > 0 {
				merged[id] = existing
				for _, k := range existing.Keys {
					if k.ID != 0 {
						keySnapshot[k.ID] = k
					}
				}
			}
		}
	}
	channelCache.ReplaceAll(merged)
	channelKeyCache.ReplaceAll(keySnapshot)
	channelKeyCacheNeedUpdateLock.Lock()
	channelKeyCacheNeedUpdate = make(map[int]struct{})
	channelKeyCacheNeedUpdateLock.Unlock()
	return nil
}

func channelRefreshCacheByID(id int, ctx context.Context) error {
	var channel model.Channel
	if err := db.GetDB().WithContext(ctx).
		Preload("Keys").
		Preload("Stats").
		First(&channel, id).Error; err != nil {
		return err
	}
	normalizeChannelRuntimeModels(&channel)
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	if existing, ok := channelCache.Get(id); ok {
		preserveMeasuredBaseURLDelays(&channel, existing)
	}
	publishChannelSnapshotLocked(channel)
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
