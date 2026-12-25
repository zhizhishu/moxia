package op

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

var channelKeyCacheNeedUpdate = make(map[int]uint64)

var channelKeyCacheNeedUpdateLock sync.Mutex

// channelKeyMutationSeq orders runtime mutations independently of DB writes.
// A refresh captures the sequence before its SELECT so a runtime update that is
// flushed and cleared while the SELECT is in flight still wins over the stale
// DB snapshot.
var channelKeyMutationSeq uint64
var channelKeyLastMutation = make(map[int]uint64)

// ErrChannelQueueSettings：渠道排队旋钮本身不合法（负数或 QueueSize>0 无并发上限），handler 据此回 400。
var ErrChannelQueueSettings = errors.New("channel queue settings are invalid")

func ChannelList(ctx context.Context) ([]model.Channel, error) {
	// Hold the read barrier so the channel snapshot revision and the membership
	// rows come from the same committed writer state (no old members + new rev).
	channelAccessPlanReadMu.RLock()
	defer channelAccessPlanReadMu.RUnlock()
	// 方案成员关系一次读完再逐个挂上：按渠道各查一次会让列表页多出 N 次查询。
	// 读失败直接回错：列表页宁愿报错，也不能把「有成员」静默显示成「没有成员」。
	// 成员表不存在的库（渠道单表测试库）拿到的是空 map，见 channelAccessPlanMembershipsQ。
	memberships, err := ChannelAccessPlanIDsByChannel(ctx)
	if err != nil {
		return nil, err
	}
	channels := make([]model.Channel, 0, channelCache.Len())
	for _, channel := range channelCache.GetAll() {
		channel.ModelMappingAliasOnly = model.NormalizeModelMappingAliasOnly(channel.ModelMappingAliasOnly, channel.ModelMapping)
		channel.AccessPlanIDs = channelAccessPlanIDsFrom(memberships, channel.ID)
		channels = append(channels, channel)
	}
	return channels, nil
}

func ChannelCreate(channel *model.Channel, ctx context.Context) error {
	if err := channel.NormalizeCircuitProtection(); err != nil {
		return err
	}
	normalizeChannelCreateModels(channel)
	// New channels start at revision/generation 1. Legacy rows pre-migration 050 stay 0.
	channel.ConfigRevision = 1
	channel.CredentialGeneration = 1
	for i := range channel.Keys {
		channel.Keys[i].CredentialGeneration = 1
	}
	if !model.ValidPromptOverrideMode(channel.PromptOverrideMode) {
		return fmt.Errorf("invalid prompt override mode")
	}
	model.NormalizePromptOverride(&channel.PromptOverrideEnabled, &channel.PromptOverrideMode, channel.SystemPromptOverride)
	// 方案绑定先校验再建行：非法 / 不存在的方案 ID 必须在 channels 表留下一行之前就拒掉，
	// 否则一次失败的创建会留下一条挂不上任何方案的孤儿渠道（还要靠人工清理）。
	wantPlanIDs, err := channelValidateAccessPlanIDs(db.GetDB().WithContext(ctx), channel.AccessPlanIDs)
	if err != nil {
		return err
	}
	wantEnabled := channel.Enabled
	disabledKeys := make([]int, 0)
	for i, k := range channel.Keys {
		if !k.Enabled {
			disabledKeys = append(disabledKeys, i)
		}
	}
	if err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Create(channel).Error; err != nil {
			return err
		}
		// A same-ID replacement is a new entity: never inherit stats rows left by
		// a previous channel identity.
		if err := tx.Where("channel_id = ?", channel.ID).Delete(&model.StatsChannel{}).Error; err != nil {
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
	// 先放一个空占位（[]，不是 null）把渠道行提前发布到缓存：绑定要在这之后才写，而
	// AccessPlanSyncEnabledChannels 靠 channelCache 判断渠道存不存在 / 启没启用，先同步
	// 后 Set 会让这条新渠道在这一次同步里被当成不存在。这里刻意**不带**请求体里的原始
	// ID（可能重复 / 未排序）——权威集合由绑定成功后的第二次 Set 放回去。
	channel.AccessPlanIDs = make([]int, 0, len(wantPlanIDs))
	cached := *channel
	cached.ModelMappingAliasOnly = slices.Clone(channel.ModelMappingAliasOnly)
	channelCachePublishMu.Lock()
	markChannelCacheRecreatedLocked(channel.ID)
	bumpChannelEntityEpochLockedS2(channel.ID)
	resetChannelStatsStateS2(channel.ID)
	unlockCredential := LockChannelCredentialCommit()
	oldCached, hadOld := channelCache.Get(channel.ID)
	channelCache.Set(channel.ID, cached)
	keepKeyIDs := make(map[int]struct{}, len(channel.Keys))
	for _, k := range channel.Keys {
		if k.ID != 0 {
			keepKeyIDs[k.ID] = struct{}{}
			channelKeyCache.Set(k.ID, k)
		}
	}
	if hadOld {
		for _, k := range oldCached.Keys {
			if k.ID == 0 {
				continue
			}
			if _, keep := keepKeyIDs[k.ID]; !keep {
				channelKeyCache.Del(k.ID)
			}
		}
		notifyChannelCredentialTransition(oldCached, cached)
	}
	unlockCredential()
	channelCachePublishMu.Unlock()
	// 绑定写在这里：渠道行已经落库、channelCache 也已经是新行。顺序不能反——
	// AccessPlanSyncEnabledChannels 靠 channelCache 判断渠道存不存在 / 启没启用，
	// 先同步后 Set 缓存会让这条新渠道在这一次同步里被当成不存在。
	if len(wantPlanIDs) > 0 {
		bound, err := channelUpdateAccessPlansWithRevision(channel.ID, wantPlanIDs, ctx, false)
		if err != nil {
			return err
		}
		channel.AccessPlanIDs = bound
		// 绑定成功后再写一次缓存：上面那次 Set 放的是空占位（仅为让同步看见这条渠道），这里把
		// 归一后的权威集合放回去，响应与后续读快照的 access_plan_ids 就都与库里一致。
		// 只重写这一条，不重建整张缓存。
		channelCache.Update(channel.ID, func(current model.Channel, exists bool) (model.Channel, bool) {
			if exists {
				current.AccessPlanIDs = bound
			}
			return current, exists
		})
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
	channel.ModelMappingAliasOnly = model.NormalizeModelMappingAliasOnly(channel.ModelMappingAliasOnly, channel.ModelMapping)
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

// ChannelBaseUrlUpdate merges measured delays into the currently published base
// URLs. It never replaces the URL list: URLs added/removed by a newer commit are
// left untouched, and only still-present URLs receive their delay update.
func ChannelBaseUrlUpdate(channelID int, baseUrl []model.BaseUrl) error {
	return channelBaseUrlUpdateAtGeneration(channelID, baseUrl, -1)
}

// ChannelBaseUrlUpdateAtGeneration is the generation-guarded probe write path.
func ChannelBaseUrlUpdateAtGeneration(channelID int, baseUrl []model.BaseUrl, expectedGeneration int) error {
	return channelBaseUrlUpdateAtGeneration(channelID, baseUrl, expectedGeneration)
}

func channelBaseUrlUpdateAtGeneration(channelID int, baseUrl []model.BaseUrl, expectedGeneration int) error {
	delays := make(map[string]int, len(baseUrl))
	for _, item := range baseUrl {
		if item.URL == "" {
			continue
		}
		delays[item.URL] = item.Delay
	}
	channelCachePublishMu.Lock()
	defer channelCachePublishMu.Unlock()
	_, ok := channelCache.Update(channelID, func(ch model.Channel, exists bool) (model.Channel, bool) {
		if !exists {
			return ch, false
		}
		if expectedGeneration >= 0 && ch.CredentialGeneration != expectedGeneration {
			return ch, true
		}
		next := slices.Clone(ch.BaseUrls)
		for i := range next {
			if delay, present := delays[next[i].URL]; present {
				next[i].Delay = delay
			}
		}
		ch.BaseUrls = next
		return ch, true
	})
	if !ok {
		return fmt.Errorf("channel not found")
	}
	return nil
}

// ChannelEnabled is the compatibility entry point used by internal callers. It
// still performs a conditional revision CAS against the locked row.
func ChannelEnabled(id int, enabled bool, ctx context.Context) error {
	_, err := ChannelEnabledWithRevision(id, enabled, nil, ctx)
	return err
}

// ChannelEnabledWithRevision is the quick-enable CAS write path. When expected is
// nil internal callers CAS against the locked current revision; the HTTP handler
// requires expected_revision explicitly.
func ChannelEnabledWithRevision(id int, enabled bool, expected *int, ctx context.Context) (*model.Channel, error) {
	if id <= 0 {
		return nil, fmt.Errorf("channel not found")
	}
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		current, err := lockChannelTx(tx, id)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("channel not found")
			}
			return err
		}
		revision, err := channelRevisionAfter(current, expected)
		if err != nil {
			return err
		}
		res := tx.Model(&model.Channel{}).
			Where("id = ? AND config_revision = ?", id, revision).
			Updates(map[string]any{"enabled": enabled, "config_revision": revision + 1})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrChannelRevisionConflict
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := channelRefreshCacheByID(id, ctx); err != nil {
		markChannelSyncPending(id, err)
	}
	_ = runChannelPostCommitSync(ctx, id, false)
	channel, err := ChannelGet(id, ctx)
	if err != nil {
		return nil, err
	}
	return channel, nil
}

// ChannelEnabledIfObservedKey flips enabled only when the observed key is still
// the live credential identity of this channel, checked both in the cache and
// inside the transaction against the locked channel row. It returns applied=false
// (and nil error) for a stale observation so a late old-generation request cannot
// disable a channel after an administrator rotated or replaced its key.
func ChannelEnabledIfObservedKey(id int, enabled bool, observed model.ChannelKey, ctx context.Context) (bool, error) {
	if id <= 0 || observed.ID <= 0 || observed.ChannelID != id {
		return false, nil
	}
	if !ChannelKeyObservationCurrent(observed) {
		return false, nil
	}
	applied := false
	err := db.WriteTx(ctx, func(tx *gorm.DB) error {
		current, err := lockChannelTx(tx, id)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("channel not found")
			}
			return err
		}
		matched := false
		for _, live := range current.Keys {
			if sameChannelKeyIdentity(live, observed) {
				matched = true
				break
			}
		}
		if !matched {
			return nil
		}
		res := tx.Model(&model.Channel{}).
			Where("id = ? AND config_revision = ?", id, current.ConfigRevision).
			Updates(map[string]any{"enabled": enabled, "config_revision": current.ConfigRevision + 1})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrChannelRevisionConflict
		}
		applied = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if !applied {
		return false, nil
	}
	if err := channelRefreshCacheByID(id, ctx); err != nil {
		markChannelSyncPending(id, err)
	}
	_ = runChannelPostCommitSync(ctx, id, false)
	return true, nil
}

func ChannelDel(id int, ctx context.Context) error {
	channelAccessPlanReadMu.Lock()
	defer channelAccessPlanReadMu.Unlock()
	channelCachePublishMu.Lock()
	oldCached, ok := channelCache.Get(id)
	startEntityEpoch := channelEntityEpochLockedS2(id)
	channelCachePublishMu.Unlock()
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

	// 渠道删了，它的方案成员关系也必须在同一笔事务里清掉：留着只会让方案页显示一个
	// 已经不存在的成员，同步也永远算不出它该不该有目标行。表不存在（渠道单表测试库）
	// 时跳过——不能因为方案体系不存在就让一次正常的删渠道失败。
	if tx.Migrator().HasTable(&model.AccessPlanChannel{}) {
		if err := tx.Where("channel_id = ?", id).Delete(&model.AccessPlanChannel{}).Error; err != nil {
			tx.Rollback()
			return fmt.Errorf("failed to delete channel access plan memberships: %w", err)
		}
	}

	// 删除渠道
	if err := tx.Delete(&model.Channel{}, id).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to delete channel: %w", err)
	}

	if err := tx.Commit().Error; err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	// 删除缓存并打删除墓碑：与刷新共用 channelCachePublishMu，先递增墓碑
	// 再移除缓存，使删除前已发出 SELECT 的迟到刷新无法把旧行重新发布回来。
	// 同 ID 重建窗口：若新实体已在本事务提交后发布，只保留新实体并标记 recreated，
	// 旧删除不得移除新缓存，也不得清掉新实体的统计。
	channelCachePublishMu.Lock()
	channelCacheDeleteSeq++
	channelCacheDeleteTombstones[id] = channelDeleteTombstone{seq: channelCacheDeleteSeq}
	unlockCredential := LockChannelCredentialCommit()
	recreated := channelEntityEpochLockedS2(id) != startEntityEpoch
	if recreated {
		markChannelCacheRecreatedLocked(id)
		current, exists := channelCache.Get(id)
		keep := make(map[int]struct{}, len(current.Keys))
		if exists {
			for _, k := range current.Keys {
				if k.ID != 0 {
					keep[k.ID] = struct{}{}
				}
			}
		}
		for _, k := range oldCached.Keys {
			if k.ID == 0 {
				continue
			}
			if _, kept := keep[k.ID]; !kept {
				channelKeyCache.Del(k.ID)
			}
		}
		if exists {
			notifyChannelCredentialTransition(oldCached, current)
		} else {
			notifyChannelCredentialTransition(oldCached, model.Channel{ID: oldCached.ID})
		}
	} else {
		channelCache.Update(id, func(current model.Channel, exists bool) (model.Channel, bool) {
			if exists {
				for _, k := range current.Keys {
					if k.ID != 0 {
						channelKeyCache.Del(k.ID)
					}
				}
			}
			return current, false
		})
		notifyChannelCredentialTransition(oldCached, model.Channel{ID: oldCached.ID})
	}
	unlockCredential()
	if !recreated {
		resetChannelStatsStateS2(id)
	}
	channelCachePublishMu.Unlock()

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
	channelAccessPlanReadMu.RLock()
	defer channelAccessPlanReadMu.RUnlock()
	channel, ok := channelCache.Get(id)
	if !ok {
		return nil, fmt.Errorf("channel not found")
	}
	// 方案成员关系是随读的 SQL 真值（gorm:"-"，不存 channels 列）。读失败就回错：
	// 编一个 [] 冒充「这个渠道不属于任何方案」等于把存储故障说成授权事实。
	// 缺成员表的渠道单表库不需要在这里兜——channelAccessPlanMembershipsQ 已经给
	// []int{} + nil，所以有表才查、没表就是干净的空集合。
	planIDs, err := ChannelAccessPlanIDs(id, ctx)
	if err != nil {
		return nil, err
	}
	channel.AccessPlanIDs = planIDs
	channel.ModelMappingAliasOnly = model.NormalizeModelMappingAliasOnly(channel.ModelMappingAliasOnly, channel.ModelMapping)
	return &channel, nil
}
