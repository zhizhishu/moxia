package op

// 日志存储容量：精确统计与有界收缩。
//
// 这一对函数替代了原先的 relayLogStorageRows —— 那个实现把整张 relay_logs 的
// request_content / response_content 一次性 Find 进内存再算大小。生产上日志
// 几十万行、正文常在几百字节到几十 KB，于是"统计容量"这个动作本身要吃掉几十 GB
// 内存：进程被 OOM 杀掉 → 清理没跑完 → 日志继续涨 → 下次再被杀，形成死循环。
// 磁盘从 10GB 上限一路涨到 59GB 就是这么来的。
//
// 现在的做法：
//   - 统计走 SQL 聚合(SUM(LENGTH(...)))，只在 DB 内累加，Go 侧内存恒定；
//   - 删除按 id 分批，每批之间让出，不会一次构造出巨大的 IN 列表；
//   - 额外计算搜索投影表的真实占用，让上限把副本也算进去(否则副本无限增长)。
//
// 注意 relayLogApproxBytes 的"每行 +256 结构性开销"在 SQL 里也保留了(256.0*COUNT)，
// 这样容量数字与历史口径、与前端显示保持一致，不会突然"变小"而让人误以为少了日志。

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

const relayLogStorageTTL = time.Minute

const relayLogStorageQueryTimeout = 5 * time.Second

type relayLogStorageCacheKey struct {
	DB    *gorm.DB
	Scope string
}

type relayLogStorageCacheEntry struct {
	measurement relayLogStorageMeasurement
	err         error
	expires     time.Time
}

var relayLogStorageCache = struct {
	sync.Mutex
	entries         map[relayLogStorageCacheKey]relayLogStorageCacheEntry
	running         chan struct{}
	generation      uint64
	activeMutations int
}{entries: make(map[relayLogStorageCacheKey]relayLogStorageCacheEntry)}

func relayLogStorageMeasured(ctx context.Context, scope *model.RelayLogScope) (relayLogStorageMeasurement, error) {
	encoded, err := json.Marshal(scope)
	if err != nil {
		return relayLogStorageMeasurement{}, err
	}
	readConn := db.GetReadDB()
	key := relayLogStorageCacheKey{db.GetDB(), string(encoded)}
	for {
		if err := ctx.Err(); err != nil {
			return relayLogStorageMeasurement{}, err
		}
		relayLogStorageCache.Lock()
		if relayLogStorageCache.activeMutations != 0 {
			relayLogStorageCache.Unlock()
			return relayLogStorageMeasurement{}, errLogStorageChanged
		}
		if entry, ok := relayLogStorageCache.entries[key]; ok && time.Now().Before(entry.expires) {
			relayLogStorageCache.Unlock()
			return entry.measurement, entry.err
		}
		running := relayLogStorageCache.running
		if running == nil {
			running = make(chan struct{})
			relayLogStorageCache.running = running
			generation := relayLogStorageCache.generation
			// Decode an owned copy: caller-owned pointers cannot change in flight.
			var copiedScope *model.RelayLogScope
			if err := json.Unmarshal(encoded, &copiedScope); err != nil {
				relayLogStorageCache.running = nil
				close(running)
				relayLogStorageCache.Unlock()
				return relayLogStorageMeasurement{}, err
			}
			go func(done chan struct{}) {
				defer func() {
					relayLogStorageCache.Lock()
					if recover() != nil {
						relayLogStorageCache.entries[key] = relayLogStorageCacheEntry{err: errors.New("log storage measurement failed"), expires: time.Now().Add(15 * time.Second)}
					}
					relayLogStorageCache.running = nil
					close(done)
					relayLogStorageCache.Unlock()
				}()
				measureCtx, cancel := context.WithTimeout(context.Background(), relayLogStorageMeasureTimeout)
				defer cancel()
				includeIndex := copiedScope == nil || (copiedScope.UserID == 0 && copiedScope.APIKeyID == 0)
				measurement, queryErr := relayLogMeasureStorage(measureCtx, readConn, copiedScope, includeIndex)
				ttl := relayLogStorageTTL
				if queryErr != nil {
					ttl = 15 * time.Second
				}
				relayLogStorageCache.Lock()
				if len(relayLogStorageCache.entries) >= 64 {
					clear(relayLogStorageCache.entries)
				}
				if generation == relayLogStorageCache.generation && relayLogStorageCache.activeMutations == 0 {
					relayLogStorageCache.entries[key] = relayLogStorageCacheEntry{measurement, queryErr, time.Now().Add(ttl)}
				}
				relayLogStorageCache.Unlock()
			}(running)
		}
		relayLogStorageCache.Unlock()
		select {
		case <-ctx.Done():
			return relayLogStorageMeasurement{}, ctx.Err()
		case <-running:
		}
	}
}

func relayLogCachedStoredBytes(ctx context.Context, scope *model.RelayLogScope) (int64, error) {
	waitCtx, cancel := context.WithTimeout(ctx, relayLogStorageQueryTimeout)
	defer cancel()
	result, err := relayLogStorageMeasured(waitCtx, scope)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return 0, errLogStorageCalculating
	}
	return result.MainBytes + result.IndexBytes + result.ChunkBytes, err
}

// relayLogStorageInfoBounded combines cached SQL totals with live settings and pending logs.
func relayLogStorageInfoBounded(ctx context.Context, scope *model.RelayLogScope) (model.RelayLogStorage, error) {
	storedBytes, err := relayLogCachedStoredBytes(ctx, scope)
	if err != nil {
		return model.RelayLogStorage{}, err
	}

	// 未落库的缓存也算进"已用"：它们迟早进 DB，漏算会让上限永远滞后一步。
	relayLogCacheLock.Lock()
	cachedLogs := make([]model.RelayLog, len(relayLogCache))
	copy(cachedLogs, relayLogCache)
	relayLogCacheLock.Unlock()
	for _, relayLog := range cachedLogs {
		if !relayLogMatchScope(relayLog, scope) {
			continue
		}
		storedBytes += relayLogApproxBytes(relayLog)
	}

	maxGB, maxBytes, err := relayLogMaxStorage()
	if err != nil {
		return model.RelayLogStorage{}, err
	}

	return model.RelayLogStorage{
		StoredBytes: storedBytes,
		MaxBytes:    maxBytes,
		MaxGB:       maxGB,
	}, nil
}

func relayLogInvalidateFreedChunks(freed int64) {
	if freed > 0 {
		relayLogStorageCache.Lock()
		relayLogStorageCache.generation++
		clear(relayLogStorageCache.entries)
		relayLogStorageCache.Unlock()
	}
}
