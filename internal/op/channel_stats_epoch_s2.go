package op

import (
	"sync"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/cache"
	"gorm.io/gorm"
)

// Channel stats writes are fenced explicitly at the stats save site: each
// snapshot carries the channel epoch and revision it was read at. A reset,
// delete or same-ID recreate advances the epoch; a newer committed snapshot in
// the same epoch supersedes older ones. No global GORM callback is installed.
var (
	statsEpochMu        sync.Mutex
	statsEpochs         = map[int]uint64{}
	statsRevisions      = map[int]uint64{}
	statsCommittedEpoch = map[int]uint64{}
	statsCommittedRev   = map[int]uint64{}
	statsWriteLocks     sync.Map // channel id -> *sync.Mutex
	// statsChannelBeforeWriteHook is a test-only rendezvous placed after the
	// snapshot read and before the per-channel write lock.
	statsChannelBeforeWriteHook func(int)
)

type revisionStatsChannelCache struct {
	cache.Cache[int, model.StatsChannel]
}

func init() {
	statsChannelCache = revisionStatsChannelCache{statsChannelCache}
}

func (c revisionStatsChannelCache) Update(k int, fn func(model.StatsChannel, bool) (model.StatsChannel, bool)) (model.StatsChannel, bool) {
	statsEpochMu.Lock()
	defer statsEpochMu.Unlock()
	statsRevisions[k]++
	return c.Cache.Update(k, fn)
}

func (c revisionStatsChannelCache) ReplaceAll(items map[int]model.StatsChannel) {
	statsEpochMu.Lock()
	defer statsEpochMu.Unlock()
	for id := range c.Cache.GetAll() {
		statsRevisions[id]++
		statsCommittedEpoch[id], statsCommittedRev[id] = statsEpochs[id], statsRevisions[id]
	}
	for id := range items {
		statsRevisions[id]++
		statsCommittedEpoch[id], statsCommittedRev[id] = statsEpochs[id], statsRevisions[id]
	}
	c.Cache.ReplaceAll(items)
}

func statsChannelSnapshot(id int) (model.StatsChannel, uint64, uint64, bool) {
	statsEpochMu.Lock()
	defer statsEpochMu.Unlock()
	v, ok := statsChannelCache.Get(id)
	return v, statsEpochs[id], statsRevisions[id], ok
}

func statsChannelWriteLock(id int) *sync.Mutex {
	v, _ := statsWriteLocks.LoadOrStore(id, &sync.Mutex{})
	return v.(*sync.Mutex)
}

func saveStatsChannelSnapshot(dbConn *gorm.DB, ch model.StatsChannel, epoch, revision uint64) error {
	id := ch.ChannelID
	if statsChannelBeforeWriteHook != nil {
		statsChannelBeforeWriteHook(id)
	}
	mu := statsChannelWriteLock(id)
	mu.Lock()
	defer mu.Unlock()
	statsEpochMu.Lock()
	stale := statsEpochs[id] != epoch ||
		(statsCommittedEpoch[id] == epoch && statsCommittedRev[id] > revision)
	if !stale {
		statsCommittedEpoch[id], statsCommittedRev[id] = epoch, revision
	}
	statsEpochMu.Unlock()
	if stale {
		return nil
	}
	return dbConn.Save(&ch).Error
}

// resetChannelStatsStateS2 invalidates the stats epoch for id and drops the
// cached row and its dirty marker. Safe to call while holding channelCachePublishMu.
func resetChannelStatsStateS2(id int) {
	if id <= 0 {
		return
	}
	mu := statsChannelWriteLock(id)
	mu.Lock()
	defer mu.Unlock()
	statsChannelCacheNeedUpdateLock.Lock()
	defer statsChannelCacheNeedUpdateLock.Unlock()
	statsEpochMu.Lock()
	statsEpochs[id]++
	statsChannelCache.Del(id)
	statsEpochMu.Unlock()
	delete(statsChannelCacheNeedUpdate, id)
}

// channelEntityEpochsS2 distinguishes a freshly published same-ID channel from
// the entity a concurrent delete was started against. Callers hold
// channelCachePublishMu.
var channelEntityEpochsS2 = make(map[int]uint64)

func channelEntityEpochLockedS2(id int) uint64 { return channelEntityEpochsS2[id] }

func bumpChannelEntityEpochLockedS2(id int) {
	if id > 0 {
		channelEntityEpochsS2[id]++
	}
}
