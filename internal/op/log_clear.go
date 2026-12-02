package op

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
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
		if err := relayLogApplyScope(db.GetDB().WithContext(ctx).Model(&model.RelayLog{}), scope).
			Order("id ASC").Limit(relayLogDeleteChunk).Pluck("id", &clearIDs).Error; err != nil {
			return err
		}
		if len(clearIDs) == 0 {
			break
		}
		if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := relayLogSearchIndexDeleteByIDs(tx, clearIDs); err != nil {
				return err
			}
			if relayLogImageTableReady(tx) {
				if err := tx.Where("log_id IN ?", clearIDs).Delete(&model.RelayLogImage{}).Error; err != nil {
					return err
				}
			}
			return tx.Where("id IN ?", clearIDs).Delete(&model.RelayLog{}).Error
		}); err != nil {
			return err
		}
	}
	invalidateModelTelemetryCache()
	// 清空是用户想立刻腾出空间：没了引用的图片马上删（只给正在落库的留一分钟）。
	// 清扫开头会删掉指向已不存在日志的引用行，上面 Pluck 失败的分支也一样兜得住。
	relayLogImageSweepLogged(ctx, relayLogImageClearGrace)
	return nil
}
