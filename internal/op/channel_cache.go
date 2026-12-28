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

// Deletion tombstones are bumped under channelCachePublishMu after a channel
// delete commits. A refresh captures the tombstone sequence BEFORE its SELECT
// and drops any snapshot that raced a delete, so a late SELECT cannot publish
// a deleted row back into the cache. Re-creating the same id publishes a new
// entity after the tombstone; that new entity is marked and preserved even when
// an older full refresh finishes later.
type channelDeleteTombstone struct {
	seq       uint64
	recreated bool
}

var channelCacheDeleteSeq uint64
var channelCacheDeleteTombstones = make(map[int]channelDeleteTombstone)

func captureChannelDeleteSeq() uint64 {
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	return channelCacheDeleteSeq
}

func captureChannelDeleteTombstone(id int) channelDeleteTombstone {
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	return channelCacheDeleteTombstones[id]
}

// markChannelCacheRecreatedLocked records that a live entity with this id was
// published after its delete tombstone. Caller holds channelCachePublishMu.
func markChannelCacheRecreatedLocked(id int) {
	if ts, ok := channelCacheDeleteTombstones[id]; ok && !ts.recreated {
		ts.recreated = true
		channelCacheDeleteTombstones[id] = ts
	}
}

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

// mergeUnpersistedKeyRuntime keeps runtime-only counters/status that were
// recorded in the cache but not flushed to DB yet. The identity check requires
// the exact same key row (id/channel/material/generation): a rotated key is a
// different credential and must start clean, while a sibling key in the same
// channel keeps its unpersisted usage across another key's rotation/refresh.
func mergeUnpersistedKeyRuntime(fetched, live model.ChannelKey, dirty bool) model.ChannelKey {
	if !dirty || !sameChannelKeyIdentity(fetched, live) {
		return fetched
	}
	fetched.StatusCode = live.StatusCode
	fetched.LastUseTimeStamp = live.LastUseTimeStamp
	fetched.TotalCost = live.TotalCost
	fetched.DisabledReason = live.DisabledReason
	fetched.DisabledAt = live.DisabledAt
	fetched.LastAuthErrorAt = live.LastAuthErrorAt
	return fetched
}

func mergeChannelUnpersistedKeyRuntime(fetched model.Channel, existing model.Channel, dirty map[int]struct{}) model.Channel {
	if len(fetched.Keys) == 0 || len(dirty) == 0 {
		return fetched
	}
	liveByID := make(map[int]model.ChannelKey, len(existing.Keys))
	for _, key := range existing.Keys {
		if key.ID != 0 {
			liveByID[key.ID] = key
		}
	}
	keys := make([]model.ChannelKey, len(fetched.Keys))
	copy(keys, fetched.Keys)
	for i := range keys {
		live, ok := liveByID[keys[i].ID]
		if !ok {
			continue
		}
		_, isDirty := dirty[keys[i].ID]
		keys[i] = mergeUnpersistedKeyRuntime(keys[i], live, isDirty)
	}
	fetched.Keys = keys
	return fetched
}

func publishChannelSnapshotLocked(channel model.Channel) bool {
	return publishChannelSnapshotLockedWithDirty(channel, snapshotChannelKeyDirty())
}

func publishChannelSnapshotLockedWithDirty(channel model.Channel, dirty map[int]struct{}) bool {
	old, exists := channelCache.Get(channel.ID)
	if exists && !channelSnapshotNewerOrEqual(channel, old) {
		return false
	}
	if exists {
		channel = mergeChannelUnpersistedKeyRuntime(channel, old, dirty)
	}
	unlock := LockChannelCredentialCommit()
	defer unlock()
	channelCache.Set(channel.ID, channel)
	callChannelCachePublishStageHook("key_index_cleared")
	keepKeyIDs := make(map[int]struct{}, len(channel.Keys))
	for _, k := range channel.Keys {
		if k.ID != 0 {
			keepKeyIDs[k.ID] = struct{}{}
			channelKeyCache.Set(k.ID, k)
		}
	}
	if exists {
		// Publish new/rotated key rows first, then remove retired IDs: readers
		// outside the publish lock never observe a persisted key ID missing.
		for _, k := range old.Keys {
			if k.ID == 0 {
				continue
			}
			if _, keep := keepKeyIDs[k.ID]; !keep {
				channelKeyCache.Del(k.ID)
			}
		}
		notifyChannelCredentialTransition(old, channel)
	}
	if !exists || old.Enabled != channel.Enabled || old.Name != channel.Name {
		signalRouteCanvasChange()
	}
	return true
}

func channelRefreshCache(ctx context.Context) error {
	startSeq := captureChannelDeleteSeq()
	startKeySeq, startDirtyKeys := captureChannelKeyRefreshBaseline()
	defer releaseChannelKeyRefreshBaseline(startKeySeq)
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
	dirty := snapshotChannelKeyMergeSet(startKeySeq, startDirtyKeys)
	previousKeys := make(map[int]model.ChannelKey)
	for _, existing := range current {
		for _, k := range existing.Keys {
			if k.ID != 0 {
				previousKeys[k.ID] = k
			}
		}
	}
	merged := make(map[int]model.Channel, len(channels))
	keySnapshot := make(map[int]model.ChannelKey)
	for _, channel := range channels {
		ts, hasTombstone := channelCacheDeleteTombstones[channel.ID]
		if hasTombstone && ts.seq > startSeq {
			continue
		}
		if hasTombstone {
			// The SELECT started after this delete tombstone and still returned a row:
			// the same id was re-created as a new entity.
			markChannelCacheRecreatedLocked(channel.ID)
		}
		if existing, ok := current[channel.ID]; ok {
			if !channelSnapshotNewerOrEqual(channel, existing) {
				channel = existing
			} else {
				preserveMeasuredBaseURLDelays(&channel, existing)
				channel = mergeChannelUnpersistedKeyRuntime(channel, existing, dirty)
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
		if ts, hasTombstone := channelCacheDeleteTombstones[id]; hasTombstone && ts.seq > startSeq {
			if !ts.recreated {
				continue
			}
			// A new entity was published after the tombstone while this older full
			// refresh was in flight. Keep the new channel instead of letting the
			// pre-delete snapshot erase it.
			merged[id] = existing
			for _, k := range existing.Keys {
				if k.ID != 0 {
					keySnapshot[k.ID] = k
				}
			}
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
	publishChannelSetLocked(merged, keySnapshot, current)
	// Keep only still-dirty same-identity keys; entries added/cleared by a
	// concurrent flush are already reflected in the live cache and DB.
	channelKeyCacheNeedUpdateLock.Lock()
	nextDirty := make(map[int]uint64, len(channelKeyCacheNeedUpdate))
	for id, version := range channelKeyCacheNeedUpdate {
		nextKey, ok := keySnapshot[id]
		if !ok {
			continue
		}
		prevKey, ok := previousKeys[id]
		if !ok || !sameChannelKeyIdentity(nextKey, prevKey) {
			continue
		}
		nextDirty[id] = version
	}
	channelKeyCacheNeedUpdate = nextDirty
	channelKeyCacheNeedUpdateLock.Unlock()
	return nil
}

func channelRefreshCacheByID(id int, ctx context.Context) error {
	startTombstone := captureChannelDeleteTombstone(id)
	startKeySeq, startDirtyKeys := captureChannelKeyRefreshBaseline()
	defer releaseChannelKeyRefreshBaseline(startKeySeq)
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
	if channelCacheDeleteTombstones[id].seq != startTombstone.seq {
		// A delete committed after our SELECT started: this row is a stale
		// snapshot of the deleted identity and must not be republished.
		return nil
	}
	if startTombstone.seq > 0 {
		// The SELECT started after the delete and found a row with the same id:
		// it belongs to the re-created entity.
		markChannelCacheRecreatedLocked(id)
	}
	if existing, ok := channelCache.Get(id); ok {
		preserveMeasuredBaseURLDelays(&channel, existing)
	}
	dirty := snapshotChannelKeyMergeSet(startKeySeq, startDirtyKeys)
	publishChannelSnapshotLockedWithDirty(channel, dirty)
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
