package op

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrChannelRevisionRequired is returned when an update omits expected_revision.
var ErrChannelRevisionRequired = errors.New("channel revision precondition required")

// ErrChannelRevisionConflict is returned when the caller's expected_revision does
// not match the committed channel revision. The admin HTTP layer maps it to 409
// with error_code=channel_revision_conflict and never retries automatically.
var ErrChannelRevisionConflict = errors.New("channel_revision_conflict")

// ErrChannelSyncPending wraps a post-commit derived sync failure. The channel write
// itself is committed; callers surface "已保存待同步" rather than pretending it failed.
var ErrChannelSyncPending = errors.New("已保存待同步")

func channelSyncPendingMessage(err error) string {
	if err == nil {
		return ""
	}
	return "已保存待同步: " + err.Error()
}

func lockChannelTx(tx *gorm.DB, id int) (model.Channel, error) {
	var channel model.Channel
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Preload("Keys").
		First(&channel, id).Error; err != nil {
		return model.Channel{}, err
	}
	return channel, nil
}

// lockChannelsByIDTx locks multiple channels in ascending ID order to avoid
// cross-transaction lock-order deadlocks when plan/member writes touch several.
func lockChannelsByIDTx(tx *gorm.DB, ids []int) (map[int]model.Channel, error) {
	out := make(map[int]model.Channel)
	unique := make([]int, 0, len(ids))
	seen := make(map[int]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return out, nil
	}
	sort.Ints(unique)
	var rows []model.Channel
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id IN ?", unique).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row
	}
	return out, nil
}

// bumpChannelRevisionsTx conditionally bumps config_revision for each channel row
// already locked by the caller. It is used when plan-side writes change channel
// membership/routing state, keeping them inside the same CAS boundary.
func bumpChannelRevisionsTx(tx *gorm.DB, ids []int) ([]int, error) {
	locked, err := lockChannelsByIDTx(tx, ids)
	if err != nil {
		return nil, err
	}
	updated := make([]int, 0, len(locked))
	for id, current := range locked {
		res := tx.Model(&model.Channel{}).
			Where("id = ? AND config_revision = ?", id, current.ConfigRevision).
			UpdateColumn("config_revision", current.ConfigRevision+1)
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected != 1 {
			return nil, ErrChannelRevisionConflict
		}
		updated = append(updated, id)
	}
	sort.Ints(updated)
	return updated, nil
}

func channelRevisionAfter(current model.Channel, expected *int) (int, error) {
	if expected != nil {
		if current.ConfigRevision != *expected {
			return 0, ErrChannelRevisionConflict
		}
		return *expected, nil
	}
	return current.ConfigRevision, nil
}

// channelCredentialChanges reports whether credential material actually changed,
// the key IDs whose material was rotated, and deleted key IDs. Enabled/remark-only
// edits do not count as credential changes.
func channelCredentialChanges(oldChannel model.Channel, req *model.ChannelUpdateRequest) (changed bool, rotated []int, deleted []int) {
	if req == nil {
		return false, nil, nil
	}
	oldByID := make(map[int]model.ChannelKey, len(oldChannel.Keys))
	for _, key := range oldChannel.Keys {
		oldByID[key.ID] = key
	}
	for _, id := range req.KeysToDelete {
		if _, ok := oldByID[id]; ok {
			changed = true
			deleted = append(deleted, id)
		}
	}
	if len(req.KeysToAdd) > 0 {
		changed = true
	}
	for _, ku := range req.KeysToUpdate {
		if ku.ChannelKey == nil {
			continue
		}
		old, ok := oldByID[ku.ID]
		if !ok {
			continue
		}
		if *ku.ChannelKey != old.ChannelKey {
			changed = true
			rotated = append(rotated, ku.ID)
		}
	}
	return changed, rotated, deleted
}

// channelEndpointIdentityChanged is the non-credential identity reset predicate
// (type / base URLs / custom headers / endpoint paths).
func channelEndpointIdentityChanged(oldChannel model.Channel, req *model.ChannelUpdateRequest) bool {
	if req == nil {
		return false
	}
	probe := *req
	probe.KeysToAdd = nil
	probe.KeysToDelete = nil
	probe.KeysToUpdate = nil
	return channelRuntimeIdentityChanged(oldChannel, &probe)
}

func markChannelSyncPending(id int, syncErr error) {
	if id <= 0 || syncErr == nil {
		return
	}
	message := channelSyncPendingMessage(syncErr)
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	channelCache.Update(id, func(current model.Channel, exists bool) (model.Channel, bool) {
		if !exists {
			return current, false
		}
		current.SyncPending = true
		current.SyncMessage = message
		return current, true
	})
}

func clearChannelSyncPending(id int) {
	if id <= 0 {
		return
	}
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	channelCache.Update(id, func(current model.Channel, exists bool) (model.Channel, bool) {
		if !exists {
			return current, false
		}
		if current.SyncPending || current.SyncMessage != "" {
			current.SyncPending = false
			current.SyncMessage = ""
		}
		return current, true
	})
}

// ChannelKeyGeneration returns the live credential generation of a channel key.
// ok=false means the channel or key no longer exists in the published cache.
func ChannelKeyGeneration(channelID, keyID int) (int, bool) {
	if channelID <= 0 || keyID <= 0 {
		return 0, false
	}
	channel, ok := channelCache.Get(channelID)
	if !ok {
		return 0, false
	}
	for _, key := range channel.Keys {
		if key.ID == keyID {
			return key.CredentialGeneration, true
		}
	}
	return 0, false
}

// ChannelKeyObservationCurrent reports whether an observed key snapshot still
// matches the live published channel/key identity (id, channel, material and
// credential generation). Late callbacks from a rotated/deleted key must not
// apply channel-level health effects to the replacement generation.
func ChannelKeyObservationCurrent(key model.ChannelKey) bool {
	if key.ID <= 0 || key.ChannelID <= 0 {
		return false
	}
	channel, ok := channelCache.Get(key.ChannelID)
	if !ok {
		return false
	}
	for _, live := range channel.Keys {
		if sameChannelKeyIdentity(live, key) {
			return true
		}
	}
	return false
}

// ChannelCredentialGeneration returns the channel-level generation.
func ChannelCredentialGeneration(channelID int) (int, bool) {
	if channelID <= 0 {
		return 0, false
	}
	channel, ok := channelCache.Get(channelID)
	if !ok {
		return 0, false
	}
	return channel.CredentialGeneration, true
}

// ChannelCredentialRotatedHook is an optional integration hook (wired by the
// balancer package) so every CAS write path — PATCH, CSV import, quick enable —
// clears only the rotated/deleted key breaker target via ResetScoped.
var ChannelCredentialRotatedHook func(channelID int, keyIDs []int)

func notifyChannelCredentialRotated(channelID int, keyIDs []int) {
	if ChannelCredentialRotatedHook == nil || len(keyIDs) == 0 {
		return
	}
	unique := make([]int, 0, len(keyIDs))
	seen := make(map[int]bool, len(keyIDs))
	for _, id := range keyIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) > 0 {
		ChannelCredentialRotatedHook(channelID, unique)
	}
}

// runChannelPostCommitSync refreshes access-plan caches and runs the derived
// channel sync. A failure is reported as "saved pending sync" on the channel.
func runChannelPostCommitSync(ctx context.Context, channelID int, refreshPlans bool) error {
	if handle := db.GetDB(); handle == nil ||
		!handle.Migrator().HasTable(&model.AccessPlan{}) ||
		!handle.Migrator().HasTable(&model.AccessPlanChannel{}) {
		return nil
	}
	if refreshPlans {
		if err := accessPlanRefreshCache(ctx); err != nil {
			markChannelSyncPending(channelID, err)
			return fmt.Errorf("%w: %v", ErrChannelSyncPending, err)
		}
	}
	if err := AccessPlanSyncEnabledChannels(ctx); err != nil {
		markChannelSyncPending(channelID, err)
		return fmt.Errorf("%w: %v", ErrChannelSyncPending, err)
	}
	clearChannelSyncPending(channelID)
	return nil
}
