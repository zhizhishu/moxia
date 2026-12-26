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
	value    model.StatsChannel
	epoch    uint64
	revision uint64
}

type statsChannelCommittedWrite struct {
	epoch    uint64
	revision uint64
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
	// revisions advances on every in-epoch cache mutation; snapshots remember
	// the revision they were read at so an out-of-order writer cannot overwrite
	// a newer snapshot that already committed in the same epoch.
	revisions map[int]uint64
	committed map[int]statsChannelCommittedWrite
}

var statsChannelEpochCache *epochStatsChannelCache

func init() {
	wrapped := &epochStatsChannelCache{
		base:      statsChannelCache,
		epochs:    make(map[int]uint64),
		tags:      make(map[int]uint64),
		snapshots: make(map[int][]statsChannelSnapshotEpoch),
		revisions: make(map[int]uint64),
		committed: make(map[int]statsChannelCommittedWrite),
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
	delete(c.revisions, id)
	delete(c.committed, id)
}

// rememberSnapshotLocked records the epoch of a value read by Get. A later
// write carrying this exact snapshot is legitimate for that epoch even if a
// concurrent update changed the cache in the meantime; a reset bumps the epoch
// and clears the history so the old snapshot is rejected.
func (c *epochStatsChannelCache) rememberSnapshotLocked(id int, value model.StatsChannel, epoch uint64) {
	if epoch == 0 {
		return
	}
	revision := c.revisions[id]
	list := c.snapshots[id]
	for i := range list {
		if list[i].epoch == epoch && list[i].value == value {
			if revision > list[i].revision {
				list[i].revision = revision
				c.snapshots[id] = list
			}
			return
		}
	}
	list = append(list, statsChannelSnapshotEpoch{value: value, epoch: epoch, revision: revision})
	if len(list) > statsChannelSnapshotHistoryMax {
		list = append([]statsChannelSnapshotEpoch(nil), list[len(list)-statsChannelSnapshotHistoryMax:]...)
	}
	c.snapshots[id] = list
}

func (c *epochStatsChannelCache) snapshotInEpochLocked(id int, value model.StatsChannel, epoch uint64) bool {
	_, ok := c.snapshotRevisionInEpochLocked(id, value, epoch)
	return ok
}

func (c *epochStatsChannelCache) snapshotRevisionInEpochLocked(id int, value model.StatsChannel, epoch uint64) (uint64, bool) {
	var best uint64
	found := false
	for _, snap := range c.snapshots[id] {
		if snap.epoch != epoch || snap.value != value {
			continue
		}
		if !found || snap.revision > best {
			best = snap.revision
			found = true
		}
	}
	return best, found
}

func (c *epochStatsChannelCache) Set(k int, v model.StatsChannel) {
	ensureStatsChannelSaveFence(db.GetDB())
	c.mu.Lock()
	defer c.mu.Unlock()
	c.base.Set(k, v)
	c.tags[k] = c.epochs[k]
	c.revisions[k]++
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
	oldIDs := make([]int, 0, len(c.tags))
	for id := range c.tags {
		oldIDs = append(oldIDs, id)
	}
	c.base.ReplaceAll(items)
	c.tags = make(map[int]uint64, len(items))
	for _, id := range oldIDs {
		c.revisions[id]++
	}
	for id := range items {
		c.tags[id] = c.epochs[id]
		c.revisions[id]++
	}
	// A full reload from persisted storage invalidates in-flight snapshots read
	// before the reload; the next Get records fresh snapshots at the new revision.
	c.snapshots = make(map[int][]statsChannelSnapshotEpoch)
	c.committed = make(map[int]statsChannelCommittedWrite)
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
		c.revisions[k]++
		return next, false
	}
	c.base.Set(k, next)
	c.tags[k] = c.epochs[k]
	c.revisions[k]++
	return next, true
}

func (c *epochStatsChannelCache) Del(keys ...int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		delete(c.tags, k)
		c.revisions[k]++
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
	c.snapshots = make(map[int][]statsChannelSnapshotEpoch)
	c.revisions = make(map[int]uint64)
	c.committed = make(map[int]statsChannelCommittedWrite)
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
			withStatsChannelWriteLockBodyS2(tx, orig)
		})
	}
	update := handle.Callback().Update()
	if orig := update.Get("gorm:update"); orig != nil {
		_ = update.Replace("gorm:update", func(tx *gorm.DB) {
			withStatsChannelWriteLockBodyS2(tx, orig)
		})
	}
	statsChannelSaveFenceDB = handle
}

var statsChannelWriteLocks sync.Map // channel id -> *sync.Mutex

// withStatsChannelWriteLockBodyS2 serializes the fence decision and the SQL
// write for one channel, so a writer that already passed the fence cannot land
// its SQL after a newer snapshot that was fenced and written in between.
func withStatsChannelWriteLockBodyS2(tx *gorm.DB, orig func(*gorm.DB)) {
	if id, ok := statsChannelWriteIDS2(tx); ok {
		v, _ := statsChannelWriteLocks.LoadOrStore(id, &sync.Mutex{})
		mu := v.(*sync.Mutex)
		mu.Lock()
		defer mu.Unlock()
	}
	fenceStatsChannelWriteS2(tx)
	orig(tx)
}

func statsChannelWriteIDS2(tx *gorm.DB) (int, bool) {
	if tx == nil || tx.Statement == nil || tx.Statement.Table != "stats_channels" {
		return 0, false
	}
	switch dest := tx.Statement.Dest.(type) {
	case *model.StatsChannel:
		if dest == nil || dest.ChannelID <= 0 {
			return 0, false
		}
		return dest.ChannelID, true
	case model.StatsChannel:
		if dest.ChannelID <= 0 {
			return 0, false
		}
		return dest.ChannelID, true
	}
	return 0, false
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
	if epoch == 0 {
		cacheRef.mu.Unlock()
		return
	}
	current, ok := cacheRef.getLocked(value.ChannelID)
	allowedSnapshot := cacheRef.snapshotInEpochLocked(value.ChannelID, value, epoch)
	snapshotRevision, _ := cacheRef.snapshotRevisionInEpochLocked(value.ChannelID, value, epoch)
	currentRevision := cacheRef.revisions[value.ChannelID]
	committed, hasCommitted := cacheRef.committed[value.ChannelID]
	allow := false
	effectiveRevision := uint64(0)
	switch {
	case !ok:
		allow = false
	case current == value:
		allow = true
		effectiveRevision = currentRevision
		if allowedSnapshot && snapshotRevision > effectiveRevision {
			effectiveRevision = snapshotRevision
		}
	case allowedSnapshot:
		// A legitimate in-flight save read this exact snapshot in the current
		// epoch. It may still be allowed even if the cache has since advanced,
		// but never when a newer snapshot already committed in this epoch.
		effectiveRevision = snapshotRevision
		if hasCommitted && committed.epoch == epoch && committed.revision > effectiveRevision {
			allow = false
		} else {
			allow = true
		}
	default:
		allow = false
	}
	if allow && (!hasCommitted || committed.epoch != epoch || effectiveRevision > committed.revision) {
		cacheRef.committed[value.ChannelID] = statsChannelCommittedWrite{epoch: epoch, revision: effectiveRevision}
	}
	cacheRef.mu.Unlock()
	if !allow {
		// Drop the stale write without failing StatsSaveDB: GORM skips SQL building
		// when Statement.SQL is already populated, so this executes as a no-op.
		// WHERE 1 = 0 is valid on both SQLite and PostgreSQL (bare WHERE 0 is not).
		tx.Statement.AddClause(clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "1 = 0"}}})
		tx.Statement.SQL.Reset()
		tx.Statement.SQL.WriteString("SELECT 1 WHERE 1 = 0")
		tx.Statement.Vars = nil
	}
}
