package op

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// ChannelKeyUpdate applies a cache-only restriction, not an administrator edit.
func ChannelKeyUpdate(key model.ChannelKey) error {
	if key.ID == 0 || key.ChannelID == 0 {
		return fmt.Errorf("invalid channel key")
	}
	updateLiveChannelKey(key, func(current *model.ChannelKey) {
		current.Enabled = current.Enabled && key.Enabled
	})
	return nil
}

// ChannelKeyRecordUse records runtime key status and cost increments atomically.
func ChannelKeyRecordUse(key model.ChannelKey, statusCode int, usedAt int64, costDelta float64) error {
	return recordKeyUse(key, statusCode, usedAt, costDelta, statusCode == 401)
}

// ChannelKeyRecordFailure persists the real status. Only upstream credential
// rejections set the cross-request auth quarantine, never a generic 403.
func ChannelKeyRecordFailure(key model.ChannelKey, statusCode int, usedAt int64, credential bool) error {
	return recordKeyUse(key, statusCode, usedAt, 0, credential)
}

func recordKeyUse(key model.ChannelKey, statusCode int, usedAt int64, costDelta float64, credential bool) error {
	if key.ID == 0 || key.ChannelID == 0 {
		return fmt.Errorf("invalid channel key")
	}
	updateLiveChannelKey(key, func(current *model.ChannelKey) {
		current.StatusCode = statusCode
		current.LastUseTimeStamp = usedAt
		current.TotalCost += costDelta
		// Quarantine bookkeeping: a 401 means the key itself is bad (invalid/revoked),
		// so record why + when for operator visibility (and persistence across restart).
		// Any healthy 2xx clears it — the key self-heals after the auth re-probe.
		switch {
		case credential:
			current.DisabledReason = fmt.Sprintf("auth error %d (key likely invalid/revoked)", statusCode)
			if current.DisabledAt == 0 {
				current.DisabledAt = usedAt
			}
			current.LastAuthErrorAt = usedAt
		case statusCode >= 200 && statusCode < 300:
			current.DisabledReason = ""
			current.DisabledAt = 0
			current.LastAuthErrorAt = 0
		}
	})
	return nil
}

// ChannelKeyHardDisable immediately disables a key whose upstream gave strong
// dead-credential evidence. It updates the shared in-memory channel cache first
// (borrowed from axonhub internal/server/biz/channel_auto_disable.go's
// disable-then-refresh-cache shape) and marks the row dirty for the normal
// ChannelKeySaveDB flush; routing reads the cache, so the key stops being selected
// without waiting for persistence.
func ChannelKeyHardDisable(key model.ChannelKey, reason string, at int64) error {
	if key.ID == 0 || key.ChannelID == 0 {
		return fmt.Errorf("invalid channel key")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "strong auth error (key/account disabled upstream)"
	}
	if !updateLiveChannelKey(key, func(current *model.ChannelKey) {
		current.Enabled = false
		current.StatusCode = 401
		current.LastUseTimeStamp = at
		current.DisabledReason = reason
		if current.DisabledAt == 0 {
			current.DisabledAt = at
		}
		current.LastAuthErrorAt = at
	}) {
		return nil
	}
	// Persist only this explicit disable, never an enabled bit copied from a
	// periodic snapshot. An in-flight response for a rotated key is not evidence
	// against its replacement, and a deleted key must not be recreated.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return db.WriteExec(ctx, func(conn *gorm.DB) error {
		return conn.Model(&model.ChannelKey{}).
			Where("id = ? AND channel_id = ? AND channel_key = ? AND credential_generation = ? AND enabled = ?", key.ID, key.ChannelID, key.ChannelKey, key.CredentialGeneration, true).
			UpdateColumn("enabled", false).Error
	})
}

func sameChannelKeyIdentity(a, b model.ChannelKey) bool {
	return a.ID == b.ID && a.ChannelID == b.ChannelID && a.ChannelKey == b.ChannelKey &&
		a.CredentialGeneration == b.CredentialGeneration
}

// Complete against a currently published member, never a request's obsolete
// copy. Serialize both caches under the channel shard and never insert a key.
func updateLiveChannelKey(key model.ChannelKey, change func(*model.ChannelKey)) bool {
	changed := false
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	channelCache.Update(key.ChannelID, func(ch model.Channel, exists bool) (model.Channel, bool) {
		if !exists {
			return ch, false
		}
		for i, live := range ch.Keys {
			if !sameChannelKeyIdentity(live, key) {
				continue
			}
			next := live
			channelKeyCache.Update(key.ID, func(indexed model.ChannelKey, exists bool) (model.ChannelKey, bool) {
				if !exists || !sameChannelKeyIdentity(indexed, live) {
					return indexed, exists
				}
				change(&next)
				changed = true
				// A refresh may be between its two publications. Runtime feedback
				// must not widen either view or undo an index administrator field.
				nextIndex := next
				nextIndex.Enabled = indexed.Enabled && next.Enabled
				nextIndex.Remark = indexed.Remark
				return nextIndex, true
			})
			if changed {
				keys := make([]model.ChannelKey, len(ch.Keys))
				copy(keys, ch.Keys)
				keys[i] = next
				ch.Keys = keys
			}
			break
		}
		return ch, true
	})
	if changed {
		markChannelKeyDirty(key.ID)
	}
	return changed
}

// Re-check currently published membership before flushing an index snapshot.
func currentChannelKeyForFlush(id int) (model.ChannelKey, bool) {
	indexed, ok := channelKeyCache.Get(id)
	if !ok {
		return model.ChannelKey{}, false
	}
	ch, ok := channelCache.Get(indexed.ChannelID)
	if ok {
		for _, live := range ch.Keys {
			if sameChannelKeyIdentity(live, indexed) {
				return live, true
			}
		}
	}
	return model.ChannelKey{}, false
}

// channelKeyForFlushSnapshot reads the channel/key index under the same lock that
// publishes both snapshots, so a flush can never observe the transient empty key
// index between Del/Set or between two ReplaceAll publications.
func channelKeyForFlushSnapshot(id int) (model.ChannelKey, bool) {
	callChannelKeyFlushBeforeSnapshotLockHook()
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	return currentChannelKeyForFlush(id)
}

func markChannelKeyDirty(id int) {
	if id <= 0 {
		return
	}
	channelKeyCacheNeedUpdateLock.Lock()
	channelKeyMutationSeq++
	channelKeyCacheNeedUpdate[id] = channelKeyMutationSeq
	if len(channelKeyActiveRefreshStarts) > 0 {
		channelKeyLastMutation[id] = channelKeyMutationSeq
	} else {
		clear(channelKeyLastMutation)
	}
	channelKeyCacheNeedUpdateLock.Unlock()
}

// clearChannelKeysDirty drops pending runtime writes for keys whose runtime
// counters were deliberately reset or whose identity was retired by an admin
// commit. The subsequent cache refresh must publish the committed DB values,
// not merge the pre-reset cache values back in.
func clearChannelKeysDirty(ids []int) {
	if len(ids) == 0 {
		return
	}
	channelKeyCacheNeedUpdateLock.Lock()
	defer channelKeyCacheNeedUpdateLock.Unlock()
	for _, id := range ids {
		if id > 0 {
			delete(channelKeyCacheNeedUpdate, id)
		}
	}
}

// snapshotChannelKeyDirty copies the dirty set so cache publication can decide
// which same-identity keys still carry unpersisted runtime increments.
func snapshotChannelKeyDirty() map[int]struct{} {
	channelKeyCacheNeedUpdateLock.Lock()
	defer channelKeyCacheNeedUpdateLock.Unlock()
	out := make(map[int]struct{}, len(channelKeyCacheNeedUpdate))
	for id := range channelKeyCacheNeedUpdate {
		out[id] = struct{}{}
	}
	return out
}

// captureChannelKeyRefreshBaseline records the runtime mutation sequence and
// the currently dirty keys before a cache refresh starts its SELECT. Anything
// dirty now, or mutated after this point, must be merged into the refreshed
// snapshot even if a concurrent flush clears the dirty marker before publish.
var channelKeyActiveRefreshStarts = make(map[uint64]int)

func captureChannelKeyRefreshBaseline() (uint64, map[int]struct{}) {
	channelKeyCacheNeedUpdateLock.Lock()
	defer channelKeyCacheNeedUpdateLock.Unlock()
	dirty := make(map[int]struct{}, len(channelKeyCacheNeedUpdate))
	for id := range channelKeyCacheNeedUpdate {
		dirty[id] = struct{}{}
	}
	channelKeyActiveRefreshStarts[channelKeyMutationSeq]++
	return channelKeyMutationSeq, dirty
}

// releaseChannelKeyRefreshBaseline drops the in-flight refresh marker and prunes
// historical mutation entries that no active refresh can still need.
func releaseChannelKeyRefreshBaseline(startSeq uint64) {
	channelKeyCacheNeedUpdateLock.Lock()
	defer channelKeyCacheNeedUpdateLock.Unlock()
	if count := channelKeyActiveRefreshStarts[startSeq]; count > 1 {
		channelKeyActiveRefreshStarts[startSeq] = count - 1
	} else {
		delete(channelKeyActiveRefreshStarts, startSeq)
	}
	minStart := channelKeyMutationSeq
	if len(channelKeyActiveRefreshStarts) > 0 {
		minStart = ^uint64(0)
		for seq := range channelKeyActiveRefreshStarts {
			if seq < minStart {
				minStart = seq
			}
		}
	}
	for id, seq := range channelKeyLastMutation {
		if seq <= minStart {
			delete(channelKeyLastMutation, id)
		}
	}
}

func snapshotChannelKeyMergeSet(startSeq uint64, startDirty map[int]struct{}) map[int]struct{} {
	callChannelKeyRefreshBeforePublishHook()
	channelKeyCacheNeedUpdateLock.Lock()
	defer channelKeyCacheNeedUpdateLock.Unlock()
	out := make(map[int]struct{}, len(startDirty)+len(channelKeyCacheNeedUpdate))
	for id := range startDirty {
		out[id] = struct{}{}
	}
	for id := range channelKeyCacheNeedUpdate {
		out[id] = struct{}{}
	}
	for id, seq := range channelKeyLastMutation {
		if seq > startSeq {
			out[id] = struct{}{}
		}
	}
	return out
}

func snapshotChannelKeyDirtyVersions() map[int]uint64 {
	channelKeyCacheNeedUpdateLock.Lock()
	defer channelKeyCacheNeedUpdateLock.Unlock()
	out := make(map[int]uint64, len(channelKeyCacheNeedUpdate))
	for id, version := range channelKeyCacheNeedUpdate {
		out[id] = version
	}
	return out
}

func clearChannelKeyDirtyIfUnchanged(id int, version uint64) {
	channelKeyCacheNeedUpdateLock.Lock()
	if current, ok := channelKeyCacheNeedUpdate[id]; ok && current == version {
		delete(channelKeyCacheNeedUpdate, id)
	}
	channelKeyCacheNeedUpdateLock.Unlock()
}

// ChannelKeySaveDB 将运行时更新过的 ChannelKey 缓存写入数据库。
func ChannelKeySaveDB(ctx context.Context) error {
	callChannelKeyFlushBeforeLockHook()
	channelKeyFlushMu.Lock()
	defer channelKeyFlushMu.Unlock()
	versions := snapshotChannelKeyDirtyVersions()
	if len(versions) == 0 {
		return nil
	}
	keyIDs := make([]int, 0, len(versions))
	for id := range versions {
		keyIDs = append(keyIDs, id)
	}
	sort.Ints(keyIDs)

	// Snapshot the current runtime state inside the writer, never insert a missing row.
	// Admin-owned fields (credentials, remarks, enabled) are deliberately omitted.
	// Dirty markers stay in place until the corresponding snapshot commits, so a
	// concurrent refresh keeps merging the live runtime instead of publishing the
	// pre-flush DB row.
	for _, id := range keyIDs {
		version := versions[id]
		k, ok := channelKeyForFlushSnapshot(id)
		if !ok {
			// The key is no longer present in the published cache: its identity was
			// retired (deleted or rotated). Clearing the marker is safe only now.
			clearChannelKeyDirtyIfUnchanged(id, version)
			continue
		}
		callChannelKeyFlushSnapshotReadHook(id)
		err := db.WriteTx(ctx, func(tx *gorm.DB) error {
			// Identity-scoped update: a row rotated/deleted concurrently matches 0 rows
			// and stays untouched (confirmed retired), while a real DB failure returns
			// an error and keeps the dirty marker for retry.
			return tx.Model(&model.ChannelKey{}).Where("id = ? AND channel_id = ? AND channel_key = ? AND credential_generation = ?", id, k.ChannelID, k.ChannelKey, k.CredentialGeneration).
				UpdateColumns(map[string]any{
					"status_code": k.StatusCode, "last_use_time_stamp": k.LastUseTimeStamp,
					"total_cost": k.TotalCost, "disabled_reason": k.DisabledReason,
					"disabled_at": k.DisabledAt, "last_auth_error_at": k.LastAuthErrorAt,
				}).Error
		})
		if err != nil {
			return err
		}
		// Only clear the marker if no newer runtime mutation arrived while the
		// snapshot was being persisted; a newer mutation stays dirty for the next flush.
		clearChannelKeyDirtyIfUnchanged(id, version)
	}
	return nil
}

func remarkChannelKeysDirty(ids []int) {
	for _, id := range ids {
		markChannelKeyDirty(id)
	}
}
