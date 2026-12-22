package op

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// ChannelKeyUpdate 仅更新 ChannelKey 的内存缓存（不落库），并标记为需要在 SaveCache 时写入数据库。
func ChannelKeyUpdate(key model.ChannelKey) error {
	if key.ID == 0 || key.ChannelID == 0 {
		return fmt.Errorf("invalid channel key")
	}
	if err := channelKeyCacheSet(key); err != nil {
		return err
	}
	markChannelKeyDirty(key.ID)
	return nil
}

// ChannelKeyRecordUse records runtime key status and cost increments atomically.
func ChannelKeyRecordUse(key model.ChannelKey, statusCode int, usedAt int64, costDelta float64) error {
	if key.ID == 0 || key.ChannelID == 0 {
		return fmt.Errorf("invalid channel key")
	}
	updated, _ := channelKeyCache.Update(key.ID, func(current model.ChannelKey, exists bool) (model.ChannelKey, bool) {
		if !exists {
			current = key
		}
		current.StatusCode = statusCode
		current.LastUseTimeStamp = usedAt
		current.TotalCost += costDelta
		// Quarantine bookkeeping: a 401 means the key itself is bad (invalid/revoked),
		// so record why + when for operator visibility (and persistence across restart).
		// Any healthy 2xx clears it — the key self-heals after the auth re-probe.
		switch {
		case statusCode == 401:
			current.DisabledReason = "auth error 401 (key likely invalid/revoked)"
			if current.DisabledAt == 0 {
				current.DisabledAt = usedAt
			}
			current.LastAuthErrorAt = usedAt
		case statusCode >= 200 && statusCode < 300:
			current.DisabledReason = ""
			current.DisabledAt = 0
			current.LastAuthErrorAt = 0
		}
		return current, true
	})
	if err := channelCacheSetKey(key.ChannelID, updated); err != nil {
		return err
	}
	markChannelKeyDirty(key.ID)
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
	stale := false
	updated, _ := channelKeyCache.Update(key.ID, func(current model.ChannelKey, exists bool) (model.ChannelKey, bool) {
		if !exists || current.ChannelID != key.ChannelID || current.ChannelKey != key.ChannelKey {
			stale = true
			return current, exists
		}
		current.Enabled = false
		current.StatusCode = 401
		current.LastUseTimeStamp = at
		current.DisabledReason = reason
		if current.DisabledAt == 0 {
			current.DisabledAt = at
		}
		current.LastAuthErrorAt = at
		return current, true
	})
	if stale {
		return nil
	}
	if err := channelCacheSetKey(key.ChannelID, updated); err != nil {
		return err
	}
	markChannelKeyDirty(key.ID)
	// Persist only this explicit disable, never an enabled bit copied from a
	// periodic snapshot. An in-flight response for a rotated key is not evidence
	// against its replacement, and a deleted key must not be recreated.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return db.WriteExec(ctx, func(conn *gorm.DB) error {
		return conn.Model(&model.ChannelKey{}).
			Where("id = ? AND channel_id = ? AND channel_key = ? AND enabled = ?", key.ID, key.ChannelID, key.ChannelKey, true).
			UpdateColumn("enabled", false).Error
	})
}

func channelKeyCacheSet(key model.ChannelKey) error {
	if err := channelCacheSetKey(key.ChannelID, key); err != nil {
		return err
	}
	channelKeyCache.Set(key.ID, key)
	return nil
}

func channelCacheSetKey(channelID int, key model.ChannelKey) error {
	_, ok := channelCache.Update(channelID, func(ch model.Channel, exists bool) (model.Channel, bool) {
		if !exists {
			return ch, false
		}
		keys := make([]model.ChannelKey, len(ch.Keys))
		copy(keys, ch.Keys)
		found := false
		for i := range keys {
			if keys[i].ID == key.ID {
				keys[i] = key
				found = true
				break
			}
		}
		if !found {
			keys = append(keys, key)
		}
		ch.Keys = keys
		return ch, true
	})
	if !ok {
		return fmt.Errorf("channel not found")
	}
	return nil
}

func markChannelKeyDirty(id int) {
	channelKeyCacheNeedUpdateLock.Lock()
	channelKeyCacheNeedUpdate[id] = struct{}{}
	channelKeyCacheNeedUpdateLock.Unlock()
}

// ChannelKeySaveDB 将运行时更新过的 ChannelKey 缓存写入数据库。
func ChannelKeySaveDB(ctx context.Context) error {
	channelKeyCacheNeedUpdateLock.Lock()
	keyIDs := make([]int, 0, len(channelKeyCacheNeedUpdate))
	for id := range channelKeyCacheNeedUpdate {
		keyIDs = append(keyIDs, id)
	}
	channelKeyCacheNeedUpdate = make(map[int]struct{})
	channelKeyCacheNeedUpdateLock.Unlock()

	if len(keyIDs) == 0 {
		return nil
	}

	// Snapshot the current runtime state inside the writer, never insert a missing row.
	// Admin-owned fields (credentials, remarks, enabled) are deliberately omitted.
	for i, id := range keyIDs {
		err := db.WriteTx(ctx, func(tx *gorm.DB) error {
			k, ok := channelKeyCache.Get(id)
			if !ok {
				return nil
			}
			return tx.Model(&model.ChannelKey{}).Where("id = ? AND channel_id = ? AND channel_key = ?", id, k.ChannelID, k.ChannelKey).
				UpdateColumns(map[string]any{
					"status_code": k.StatusCode, "last_use_time_stamp": k.LastUseTimeStamp,
					"total_cost": k.TotalCost, "disabled_reason": k.DisabledReason,
					"disabled_at": k.DisabledAt, "last_auth_error_at": k.LastAuthErrorAt,
				}).Error
		})
		if err != nil {
			remarkChannelKeysDirty(keyIDs[i:])
			return err
		}
	}
	return nil
}

func remarkChannelKeysDirty(ids []int) {
	channelKeyCacheNeedUpdateLock.Lock()
	defer channelKeyCacheNeedUpdateLock.Unlock()
	for _, id := range ids {
		channelKeyCacheNeedUpdate[id] = struct{}{}
	}
}
