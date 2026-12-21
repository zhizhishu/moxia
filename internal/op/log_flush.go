package op

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"github.com/zhizhishu/moxia/internal/utils/safe"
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
	batch := relayLogNextBatchLocked()
	relayLogCacheLock.Unlock()

	writeErr := relayLogCheckDiskBudget(ctx, batch)
	var fresh []model.RelayLog
	if writeErr == nil {
		fresh, writeErr = relayLogNewRows(ctx, batch)
	}
	if writeErr == nil && len(fresh) > 0 {
		rows := fresh
		var chunks []model.RelayLogBodyChunk
		var refs []model.RelayLogBodyRef
		canChunk := relayLogBodyTableReady(db.GetDB())
		for _, row := range fresh {
			canChunk = canChunk && row.ID > 0
		}
		if canChunk {
			rows, chunks, refs = relayLogPrepareBatchBodies(fresh, time.Now().Unix())
		}
		writeErr = db.WriteTx(ctx, func(tx *gorm.DB) error {
			insert := tx
			// MySQL CLIENT_FOUND_ROWS makes a no-op duplicate indistinguishable
			// from an insert. A plain INSERT instead rolls back the whole group.
			if tx.Dialector.Name() != "mysql" {
				insert = tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoNothing: true})
			}
			result := insert.Create(&rows)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != int64(len(rows)) {
				return errors.New("concurrent relay log ID conflict; retry batch")
			}
			if len(chunks) != 0 && !relayLogBodyTableReady(tx) {
				return errors.New("relay log body tables unavailable")
			}
			return relayLogPersistBodyChunksTx(tx, chunks, refs)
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
			relayLogCacheLock.Lock()
			relayLogPendingDropped += int64(len(batch))
			relayLogCacheLock.Unlock()
			relayLogRemoveFlushed(batch)
		}
		return writeErr
	}
	relayLogRetryAfter = time.Time{}
	relayLogRetryError = nil

	// Secondary projections are best effort, and never describe a rejected ID.
	if len(fresh) > 0 {
		if err := db.WriteExec(ctx, func(conn *gorm.DB) error {
			relayLogSearchIndexUpsert(conn, fresh)
			relayLogImageRefsInsert(conn, fresh)
			return nil
		}); err != nil {
			log.Warnf("relay log projections not written: %v", err)
		}
	}
	relayLogRemoveFlushed(batch)
	return nil
}

// Stable IDs are assigned before admission. De-duplicate replays AND repeated
// queue IDs before compression, so losing rows cannot pin unrelated chunks.
func relayLogNewRows(ctx context.Context, batch []model.RelayLog) ([]model.RelayLog, error) {
	seen := make(map[int64]bool, len(batch))
	ids := make([]int64, len(batch))
	for i := range batch {
		ids[i] = batch[i].ID
	}
	for len(ids) > 0 {
		n := min(len(ids), 500)
		var existing []int64
		if err := db.GetReadDB().WithContext(ctx).Model(&model.RelayLog{}).Where("id IN ?", ids[:n]).Pluck("id", &existing).Error; err != nil {
			return nil, err
		}
		for _, id := range existing {
			seen[id] = true
		}
		ids = ids[n:]
	}
	out := make([]model.RelayLog, 0, len(batch))
	for _, row := range batch {
		if !seen[row.ID] {
			seen[row.ID] = true
			out = append(out, row)
		}
	}
	return out, nil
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

// ID-based removal preserves new entries when the head was evicted during I/O.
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

func relayLogFlushNotify() {
	select {
	case relayLogFlushSignal <- struct{}{}:
	default:
	}
}

// RelayLogFlusherStart starts exactly one process-owned flusher at startup.
func RelayLogFlusherStart() {
	relayLogFlusherOnce.Do(func() {
		safe.SafeGo("relay-log-flush-loop", relayLogFlushLoop)
	})
}

func relayLogFlushLoop() {
	ticker := time.NewTicker(relayLogFlushInterval)
	defer ticker.Stop()
	var lastWarning time.Time

	for {
		select {
		case <-relayLogFlushSignal:
		case <-ticker.C:
		}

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
