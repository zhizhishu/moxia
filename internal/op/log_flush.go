package op

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"github.com/zhizhishu/octopus/internal/utils/safe"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func relayLogFlushToDB(ctx context.Context) error {
	relayLogFlushLock.Lock()
	defer relayLogFlushLock.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if time.Now().Before(relayLogRetryAfter) {
		return relayLogRetryError
	}
	relayLogCacheLock.Lock()
	if len(relayLogCache) == 0 {
		relayLogCacheLock.Unlock()
		return nil
	}
	// 快照也按同一预算截取：snapshot 在解锁后与队列同时存在，所以上界是
	// “≤预算 pending + ≤预算 held batch”（最多两份）。见 relayLogNextBatchLocked。
	batch := relayLogNextBatchLocked()
	relayLogCacheLock.Unlock()

	// GORM can commit earlier INSERT chunks before a later chunk fails.
	// Stable log IDs make replay safe even after an ambiguous commit outcome.
	writeErr := relayLogCheckDiskBudget(ctx, batch)
	if writeErr == nil {
		writeErr = db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "id"}}, DoNothing: true,
			}).Create(&batch).Error
		})
	}
	if writeErr != nil {
		relayLogRetryAfter = time.Now().Add(relayLogFlushInterval)
		relayLogRetryError = writeErr
		relayLogCacheLock.Lock()
		relayLogWriteFailures++
		relayLogLastWriteFailureAt = time.Now().Unix()
		relayLogCacheLock.Unlock()
		if relayLogPermanentWriteError(writeErr) {
			// shortcut: discard a bounded poison batch, isolate individual rows if
			// permanent constraint failures become a recurring operational issue.
			relayLogCacheLock.Lock()
			relayLogPendingDropped += int64(len(batch))
			relayLogCacheLock.Unlock()
			relayLogRemoveFlushed(batch)
		}
		return writeErr
	}
	relayLogRetryAfter = time.Time{}
	relayLogRetryError = nil

	// 搜索投影表跟着主表一起补: 少了这一步, 新落库的日志能列表显示却搜不到。
	relayLogSearchIndexUpsert(db.GetDB().WithContext(ctx), batch)
	// 另存图片的引用行：清理任务靠它判断文件还有没有日志在用。
	relayLogImageRefsInsert(db.GetDB().WithContext(ctx), batch)

	relayLogRemoveFlushed(batch)
	return nil
}

func relayLogPermanentWriteError(err error) bool {
	if isSQLiteBusyErr(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		return coded.Code()&0xff == 19 || coded.Code()&0xff == 18 // constraint or too big
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "constraint failed") || strings.Contains(message, "value too long") || strings.Contains(message, "data too long")
}

// relayLogRemoveFlushed 把已落库(或已放弃)的这一批按 ID 从待落库队列里删掉。
// 不按位置裁剪(旧写法是 relayLogCache[flushedUpto:]): flush 在途期间 relayLogCacheLock
// 是放开的, 队头可能被封顶淘汰或 RelayLogClear 削掉, 按位置裁就会误删还没落库的新日志。
// 顺带重建底层数组, 让已落库日志的 Request/ResponseContent 能被回收。
func relayLogRemoveFlushed(batch []model.RelayLog) {
	flushed := make(map[int64]struct{}, len(batch))
	for _, relayLog := range batch {
		flushed[relayLog.ID] = struct{}{}
	}

	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()
	if len(relayLogCache) == 0 {
		return
	}
	capHint := len(relayLogCache) - len(flushed)
	if capHint < relayLogMaxSize {
		capHint = relayLogMaxSize
	}
	remaining := make([]model.RelayLog, 0, capHint)
	removedBytes := int64(0)
	for _, relayLog := range relayLogCache {
		if _, ok := flushed[relayLog.ID]; ok {
			// 只扣实际被移除的行：flush 在途期间队头可能已被淘汰，那部分已经扣过了。
			removedBytes += relayLogPendingBytesOf(relayLog)
			continue
		}
		remaining = append(remaining, relayLog)
	}
	relayLogCache = remaining
	relayLogPendingBytes -= removedBytes
	if relayLogPendingBytes < 0 {
		relayLogPendingBytes = 0
	}
}

// relayLogFlushNotify 非阻塞地唤醒后台 flusher(见 relayLogFlushSignal)。
func relayLogFlushNotify() {
	select {
	case relayLogFlushSignal <- struct{}{}:
	default:
	}
}

// RelayLogFlusherStart 启动后台落库协程(整个进程只启一次), 由启动流程 task.Init 显式调用。
// 刻意不做"首次写入时惰性启动": 一个进程级常驻协程要是从任意 RelayLogAdd 偷偷冒出来,
// 测试二进制里(每个用例各开各的临时 DB)就会出现无人拥有生命周期的后台写库者, 撞别的
// 用例的 DB(readonly/no such table 噪音)甚至在 TempDir 清理瞬间写 WAL 让目录删不掉——
// CI 已实翻过一次。生产路径 cmd/start.go 必经 task.Init, 启动窗口内先入队的日志等
// flusher 起来后一并批量落库; 测试则显式调 relayLogFlushToDB 驱动落库时机。
func RelayLogFlusherStart() {
	relayLogFlusherOnce.Do(func() {
		safe.SafeGo("relay-log-flush-loop", relayLogFlushLoop)
	})
}

// relayLogFlushLoop 是常态下唯一的落库者: 被批量阈值信号唤醒, 或每 relayLogFlushInterval
// 定时兜底刷一次(二者取先), 把“每请求一次同步 INSERT”合并成批量写, 请求路径不再等 DB。
// 用自己的 context: 请求侧的 ctx 会随请求结束被取消, 不能拿来做后台落库。
func relayLogFlushLoop() {
	ticker := time.NewTicker(relayLogFlushInterval)
	defer ticker.Stop()
	var lastWarning time.Time

	for {
		select {
		case <-relayLogFlushSignal:
		case <-ticker.C:
		}

		// 期间可能被关掉持久化: 关掉后就不再落库(与 RelayLogSaveDBTask 同一判据),
		// 缓存交给 RelayLogSaveDBTask 的“不保存”分支按 relayLogMaxSizeNoDB 裁剪。
		enabled, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
		if err != nil || !enabled {
			continue
		}

		flushCtx, cancel := context.WithTimeout(context.Background(), relayLogFlushTimeout)
		err = relayLogFlushToDB(flushCtx)
		cancel()
		if err != nil && time.Since(lastWarning) >= relayLogDropWarnInterval {
			lastWarning = time.Now()
			log.Warnf("relay log async flush failed (repeated warnings rate-limited): %v", err)
		}
	}
}
