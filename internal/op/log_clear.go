package op

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

func RelayLogClear(ctx context.Context, scope *model.RelayLogScope) error {
	endMutation, err := relayLogStorageMutation(ctx)
	if err != nil {
		return err
	}
	defer endMutation()
	if !relayLogFlushLock.TryLock() {
		return errors.New("log persistence is busy; retry clear later")
	}
	defer relayLogFlushLock.Unlock()
	relayLogRetryAfter = time.Time{}
	relayLogRetryError = nil
	relayLogCacheLock.Lock()
	if err := ctx.Err(); err != nil {
		relayLogCacheLock.Unlock()
		return err
	}
	// 手动清空丢掉的待落库日志还没落库，按原行为直接丢弃、不折进汇总
	// （生产上只有一个落库间隔的量；进程里换过库时队列可能属于别的库）。
	if scope == nil || (scope.UserID == 0 && scope.APIKeyID == 0) {
		relayLogCache = make([]model.RelayLog, 0, relayLogMaxSize)
		relayLogPendingBytes = 0
	} else {
		filtered := relayLogCache[:0]
		for _, log := range relayLogCache {
			if !relayLogMatchScope(log, scope) {
				filtered = append(filtered, log)
			}
		}
		clear(relayLogCache[len(filtered):])
		relayLogCache = filtered
		// 按 scope 只删了一部分：直接按剩下的行重算，避免减法漂移。
		relayLogPendingBytesSyncLocked()
	}
	relayLogCacheLock.Unlock()

	for {
		var clearIDs []int64
		if err := relayLogApplyScope(db.GetReadDB().WithContext(ctx).Model(&model.RelayLog{}), scope).
			Order("id ASC").Limit(relayLogDeleteChunk).Pluck("id", &clearIDs).Error; err != nil {
			return err
		}
		if len(clearIDs) == 0 {
			break
		}
		if err := statsRollupWrite(func() error {
			return db.WriteTx(ctx, func(tx *gorm.DB) error {
				return relayLogDeleteBatchTx(tx, clearIDs)
			})
		}); err != nil {
			return err
		}
	}
	invalidateModelTelemetryCache()
	// 清空是用户想立刻腾出空间：没了引用的图片马上删（只给正在落库的留一分钟）。
	// 清扫开头会删掉指向已不存在日志的引用行，上面 Pluck 失败的分支也一样兜得住。
	relayLogImageSweepLogged(ctx, relayLogImageClearGrace)
	_, _, _ = RelayLogSweepOrphanBodyChunks(ctx, 5000)
	return nil
}
