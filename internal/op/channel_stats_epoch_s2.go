package op

import (
	"sync"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/cache"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type statsChannelSnapshotEpoch struct {
	value model.StatsChannel
	epoch uint64
}

const statsChannelSnapshotHistoryMax = 64

// epochStatsChannelCache tags every cached channel stats row with the channel
// entity epoch it belongs to. Resetting a channel's runtime stats, deleting it,
// or publishing a same-ID replacement advances the epoch so an old cache entry
// or dirty marker can never be flushed into the new entity's stats.
type epochStatsChannelCache struct {
	mu        sync.Mutex
	base      cache.Cache[int, model.StatsChannel]
	epochs    map[int]uint64
	tags      map[int]uint64
	snapshots map[int][]statsChannelSnapshotEpoch
}

var statsChannelEpochCache *epochStatsChannelCache

func init() {
	wrapped := &epochStatsChannelCache{
		base:      statsChannelCache,
		epochs:    make(map[int]uint64),
		tags:      make(map[int]uint64),
		snapshots: make(map[int][]statsChannelSnapshotEpoch),
	}
	statsChannelCache = wrapped
	statsChannelEpochCache = wrapped
}

func (c *epochStatsChannelCache) getLocked(id int) (model.StatsChannel, bool) {
	if tag, ok := c.tags[id]; !ok || tag != c.epochs[id] {
		return model.StatsChannel{}, false
	}
	return c.base.Get(id)
}

func (c *epochStatsChannelCache) bumpLocked(id int) {
	if id <= 0 {
		return
	}
	c.epochs[id]++
	c.base.Del(id)
	delete(c.tags, id)
	delete(c.snapshots, id)
}

// rememberSnapshotLocked records the epoch of a value read by Get. A later
// write carrying this exact snapshot is legitimate for that epoch even if a
// concurrent update changed the cache in the meantime; a reset bumps the epoch
// and clears the history so the old snapshot is rejected.
func (c *epochStatsChannelCache) rememberSnapshotLocked(id int, value model.StatsChannel, epoch uint64) {
	if epoch == 0 {
		return
	}
	list := c.snapshots[id]
	for _, snap := range list {
		if snap.epoch == epoch && snap.value == value {
			return
		}
	}
	list = append(list, statsChannelSnapshotEpoch{value: value, epoch: epoch})
	if len(list) > statsChannelSnapshotHistoryMax {
		list = append([]statsChannelSnapshotEpoch(nil), list[len(list)-statsChannelSnapshotHistoryMax:]...)
	}
	c.snapshots[id] = list
}

func (c *epochStatsChannelCache) snapshotInEpochLocked(id int, value model.StatsChannel, epoch uint64) bool {
	for _, snap := range c.snapshots[id] {
		if snap.epoch == epoch && snap.value == value {
			return true
		}
	}
	return false
}

func (c *epochStatsChannelCache) Set(k int, v model.StatsChannel) {
	ensureStatsChannelSaveFence(db.GetDB())
	c.mu.Lock()
	defer c.mu.Unlock()
	c.base.Set(k, v)
	c.tags[k] = c.epochs[k]
}

func (c *epochStatsChannelCache) Get(k int) (model.StatsChannel, bool) {
	ensureStatsChannelSaveFence(db.GetDB())
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.getLocked(k)
	if ok {
		c.rememberSnapshotLocked(k, value, c.epochs[k])
	}
	return value, ok
}

func (c *epochStatsChannelCache) GetAll() map[int]model.StatsChannel {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[int]model.StatsChannel)
	for id := range c.tags {
		if v, ok := c.getLocked(id); ok {
			out[id] = v
		}
	}
	return out
}

func (c *epochStatsChannelCache) ReplaceAll(items map[int]model.StatsChannel) {
	ensureStatsChannelSaveFence(db.GetDB())
	c.mu.Lock()
	defer c.mu.Unlock()
	c.base.ReplaceAll(items)
	c.tags = make(map[int]uint64, len(items))
	for id := range items {
		c.tags[id] = c.epochs[id]
	}
}

func (c *epochStatsChannelCache) Update(k int, fn func(current model.StatsChannel, exists bool) (model.StatsChannel, bool)) (model.StatsChannel, bool) {
	ensureStatsChannelSaveFence(db.GetDB())
	c.mu.Lock()
	defer c.mu.Unlock()
	current, exists := c.getLocked(k)
	next, keep := fn(current, exists)
	if !keep {
		c.base.Del(k)
		delete(c.tags, k)
		return next, false
	}
	c.base.Set(k, next)
	c.tags[k] = c.epochs[k]
	return next, true
}

func (c *epochStatsChannelCache) Del(keys ...int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		delete(c.tags, k)
	}
	return c.base.Del(keys...)
}

func (c *epochStatsChannelCache) Exists(keys ...int) bool {
	for _, k := range keys {
		if _, ok := c.Get(k); !ok {
			return false
		}
	}
	return true
}

func (c *epochStatsChannelCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for id := range c.tags {
		if _, ok := c.getLocked(id); ok {
			n++
		}
	}
	return n
}

func (c *epochStatsChannelCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.base.Clear()
	c.tags = make(map[int]uint64)
}

// resetChannelStatsStateS2 invalidates the current stats epoch for id and drops
// both the cached row and its pending dirty marker. It is safe to call while
// holding channelCachePublishMu.
func resetChannelStatsStateS2(id int) {
	if id <= 0 {
		return
	}
	ensureStatsChannelSaveFence(db.GetDB())
	statsChannelCacheNeedUpdateLock.Lock()
	if statsChannelEpochCache != nil {
		statsChannelEpochCache.mu.Lock()
		statsChannelEpochCache.bumpLocked(id)
		statsChannelEpochCache.mu.Unlock()
	} else {
		statsChannelCache.Del(id)
	}
	delete(statsChannelCacheNeedUpdate, id)
	statsChannelCacheNeedUpdateLock.Unlock()
}

// channelEntityEpochsS2 distinguishes a freshly published same-ID channel from
// the entity a concurrent delete was started against. Callers hold
// channelCachePublishMu.
var channelEntityEpochsS2 = make(map[int]uint64)

func channelEntityEpochLockedS2(id int) uint64 {
	return channelEntityEpochsS2[id]
}

func bumpChannelEntityEpochLockedS2(id int) {
	if id > 0 {
		channelEntityEpochsS2[id]++
	}
}

var (
	statsChannelSaveFenceMu sync.Mutex
	statsChannelSaveFenceDB *gorm.DB
)

func ensureStatsChannelSaveFence(handle *gorm.DB) {
	if handle == nil {
		return
	}
	statsChannelSaveFenceMu.Lock()
	defer statsChannelSaveFenceMu.Unlock()
	if statsChannelSaveFenceDB == handle {
		return
	}
	create := handle.Callback().Create()
	if orig := create.Get("gorm:create"); orig != nil {
		_ = create.Replace("gorm:create", func(tx *gorm.DB) {
			fenceStatsChannelWriteS2(tx)
			orig(tx)
		})
	}
	update := handle.Callback().Update()
	if orig := update.Get("gorm:update"); orig != nil {
		_ = update.Replace("gorm:update", func(tx *gorm.DB) {
			fenceStatsChannelWriteS2(tx)
			orig(tx)
		})
	}
	statsChannelSaveFenceDB = handle
}

func fenceStatsChannelWriteS2(tx *gorm.DB) {
	if tx == nil || tx.Statement == nil || tx.Statement.Table != "stats_channels" {
		return
	}
	var value model.StatsChannel
	switch dest := tx.Statement.Dest.(type) {
	case *model.StatsChannel:
		if dest == nil {
			return
		}
		value = *dest
	case model.StatsChannel:
		value = dest
	default:
		return
	}
	if value.ChannelID <= 0 {
		return
	}
	cacheRef := statsChannelEpochCache
	if cacheRef == nil {
		return
	}
	cacheRef.mu.Lock()
	epoch := cacheRef.epochs[value.ChannelID]
	current, ok := cacheRef.getLocked(value.ChannelID)
	allowedSnapshot := cacheRef.snapshotInEpochLocked(value.ChannelID, value, epoch)
	cacheRef.mu.Unlock()
	if epoch == 0 {
		return
	}
	if !ok || (current != value && !allowedSnapshot) {
		// Drop the stale write without failing StatsSaveDB: GORM skips SQL building
		// when Statement.SQL is already populated, so this executes as a no-op.
		tx.Statement.AddClause(clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "1 = 0"}}})
		tx.Statement.SQL.Reset()
		tx.Statement.SQL.WriteString("SELECT 1 WHERE 0")
		tx.Statement.Vars = nil
	}
}
