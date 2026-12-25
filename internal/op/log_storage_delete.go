package op

// Bounded storage cleanup. Measure and choose candidates outside the write gate.

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// relayLogDeleteBatchTx 在 tx 里删一批日志：投影 → 图片引用 → 折叠用量（stats_usage_rollups）→ 主表。
// 投影删不掉整批回滚，绝不先删主表；折叠在第一条写之后，SQLite 上不会撞“先读后写”的快照冲突。
func relayLogDeleteBatchTx(tx *gorm.DB, ids []int64) error {
	// The compactor locks these same parent IDs before publishing references.
	if !db.IsSQLite(tx) {
		var locked []int64
		if err := tx.Model(&model.RelayLog{}).Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id IN ?", ids).Order("id ASC").Pluck("id", &locked).Error; err != nil {
			return err
		}
	}
	if err := relayLogSearchIndexDeleteByIDs(tx, ids); err != nil {
		return err
	}
	if relayLogImageTableReady(tx) {
		if err := tx.Where("log_id IN ?", ids).Delete(&model.RelayLogImage{}).Error; err != nil {
			return err
		}
	}
	if err := relayLogAttachmentDeleteByLogIDs(tx, ids); err != nil {
		return err
	}
	if err := relayLogDeleteBodyRefsTx(tx, ids); err != nil {
		return err
	}
	if err := statsRollupFoldLogs(tx, ids); err != nil {
		return err
	}
	return tx.Where("id IN ?", ids).Delete(&model.RelayLog{}).Error
}

// relayLogDeleteExpiredBefore 删除 time < cutoff 的日志，分批进行。
//
// 为什么不直接 `Where("time < ?", cutoff).Delete(...)` 一把梭：
// 保留期一到，待删行可能有几十万。一条 DELETE 命中几十万行会长时间持有写锁、
// 把 WAL 撑得很大，期间所有日志写入都被挡住（SQLite 单写者）。分批让写入有机会插进来。
//
// 投影表必须同步删：主表删掉后就没有 time 可比了，顺序反了会留下"永远搜得到、
// 点开却没有"的幽灵行。
func relayLogDeleteExpiredBefore(ctx context.Context, cutoff int64) error {
	// Do not evict a valid measurement when the time index has no candidates.
	// The authoritative batch IDs are read again under the mutation lock.
	var candidate int
	probe := db.GetReadDB().WithContext(ctx).Model(&model.RelayLog{}).
		Select("1").Where("time < ?", cutoff).Limit(1).Scan(&candidate)
	if probe.Error != nil || candidate == 0 {
		return probe.Error
	}
	endMutation, err := relayLogStorageMutation(ctx)
	if err != nil {
		return err
	}
	defer endMutation()
	const deadline = 5 * time.Minute
	start := time.Now()

	for {
		var ids []int64
		if err := db.GetReadDB().WithContext(ctx).Model(&model.RelayLog{}).
			Where("time < ?", cutoff).
			Order("id ASC").Limit(relayLogDeleteChunk).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}

		// 投影删不掉就整批回滚，绝不先删主表（同一事务，失败即原子回滚）。
		//
		// 主表一删，这条投影行就再没有 time 可比、没有 id 可查，变成永久孤儿：
		// 保留期从主表取 id、容量只看主表字节，两条判据都够不着它。
		// 宁可这一轮少删一批（下一轮 10 分钟后重试），也不要留下清不掉的垃圾。
		if err := statsRollupWrite(func() error {
			return db.WriteTx(ctx, func(tx *gorm.DB) error {
				return relayLogDeleteBatchTx(tx, ids)
			})
		}); err != nil {
			log.Warnf("relay log cleanup skipped a batch of %d: %v", len(ids), err)
			return err
		}

		// 保留期清理是"能删多少删多少"，不该把一次任务拖成几小时；剩下的
		// 下一轮(10 分钟后)继续。这让单次任务的耗时有上界。
		if time.Since(start) > deadline {
			return nil
		}
		if len(ids) == relayLogDeleteChunk {
			if err := relayLogPauseDelete(ctx); err != nil {
				return err
			}
		} else if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// Measure once, then delete the shortest oldest prefix using measured row sizes.
func relayLogCleanupByStorageBounded(ctx context.Context) error {
	_, err := relayLogCleanupStorageMeasured(ctx)
	return err
}

const (
	relayLogDeleteChunk         = 200
	relayLogDeleteBatchMaxBytes = 8 << 20
	relayLogDeleteBatchPause    = 10 * time.Millisecond
)

func relayLogPauseDelete(ctx context.Context) error {
	t := time.NewTimer(relayLogDeleteBatchPause)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func relayLogCleanupStorageMeasured(ctx context.Context) (int64, error) {
	_, maxBytes, err := relayLogMaxStorage()
	if err != nil || maxBytes <= 0 {
		return 0, err
	}
	measured, err := relayLogQuotaMeasurement(ctx)
	if err != nil {
		return 0, err
	}
	// Orphans cannot authorize deletion of unrelated live logs.
	remaining := measured.MainBytes + measured.IndexBytes + measured.ChunkBytes - measured.OrphanBytes
	if remaining > maxBytes && measured.ChunkBytes > 0 {
		// Existing garbage is not a reason to evict live rows. Sweep it first
		// and discard the stale measurement before making destructive decisions.
		n, freed, sweepErr := relayBodySweepBeforeLiveEviction(ctx, 2000)
		relayLogInvalidateFreedChunks(freed)
		if sweepErr != nil || n == 2000 {
			return 0, sweepErr
		}
		if freed > 0 {
			measured, err = relayLogQuotaMeasurement(ctx)
			if err != nil {
				return 0, err
			}
			remaining = measured.MainBytes + measured.IndexBytes + measured.ChunkBytes - measured.OrphanBytes
		}
	}
	hasOctetLength, err := relayLogHasOctetLength(ctx, db.GetReadDB())
	if err != nil {
		return 0, err
	}
	mainSQL, indexSQL := relayLogBytesSQL(hasOctetLength), relayLogIndexBytesSQL(hasOctetLength)
	var deleted int64
	liveRows := measured.Rows
	for remaining > maxBytes && liveRows > 1 {
		pageCtx, release, err := relayLogStorageScanContext(ctx)
		if err != nil {
			return deleted, err
		}
		if !relayLogStorageMutationMu.TryLock() {
			release()
			return deleted, errLogStorageChanged
		}
		relayLogStorageCache.Lock()
		if relayLogStorageCache.activeMutations != 0 || relayLogStorageCache.generation != measured.Generation {
			relayLogStorageCache.Unlock()
			relayLogStorageMutationMu.Unlock()
			release()
			return deleted, errLogStorageChanged
		}
		relayLogStorageCache.activeMutations++
		relayLogStorageCache.Unlock()
		limit := int(min(int64(relayLogDeleteChunk), liveRows-1))
		ids, removed, err := relayLogDeleteCandidates(pageCtx, limit, measured.Upper, remaining-maxBytes, mainSQL, indexSQL, measured.ChunkBytes > 0)
		release() // release the scan slot before acquiring the writer gate
		committed := false
		if err == nil && len(ids) > 0 {
			err = statsRollupWrite(func() error {
				return db.WriteTx(ctx, func(tx *gorm.DB) error {
					if err := meterCheckForDelete(tx, measured); err != nil {
						return err
					}
					return relayLogDeleteBatchTx(tx, ids)
				})
			})
			committed = err == nil
		}
		var deferNextBatch bool
		if committed && measured.ChunkBytes > 0 {
			n, freed, sweepErr := relayBodySweepBeforeLiveEviction(ctx, len(ids)*64)
			removed += freed
			// Finish orphan work next pass before authorizing any more live evictions.
			deferNextBatch = sweepErr != nil || n == len(ids)*64
		}
		relayLogStorageCache.Lock()
		relayLogStorageCache.activeMutations--
		if committed {
			relayLogStorageCache.generation++
			measured.Generation = relayLogStorageCache.generation
			clear(relayLogStorageCache.entries)
		}
		relayLogStorageCache.Unlock()
		relayLogStorageMutationMu.Unlock()
		if err != nil {
			return deleted, err
		}
		if len(ids) == 0 {
			break
		}
		remaining -= removed
		deleted += int64(len(ids))
		liveRows -= int64(len(ids))
		if deferNextBatch {
			return deleted, ctx.Err()
		}
		if remaining > maxBytes && liveRows > 1 {
			if err := relayLogPauseDelete(ctx); err != nil {
				return deleted, err
			}
			if measured.MeterSerial != 0 {
				// Reconcile our committed deletions/GC before spending another byte.
				next, err := relayLogMeasureMeter(ctx, db.GetReadDB())
				if err != nil {
					return deleted, err
				}
				// The new total includes concurrent appends. If the high-water
				// advanced, end this pass rather than spend their bytes now.
				if next.Upper > measured.Upper || next.Rows > liveRows {
					return deleted, nil
				}
				measured = next
				liveRows = measured.Rows
				remaining = measured.MainBytes + measured.IndexBytes + measured.ChunkBytes - measured.OrphanBytes
			}
		}
	}
	if measured.OrphanBytes > 0 && remaining+measured.OrphanBytes > maxBytes {
		return deleted, errors.New("orphan log search rows require repair")
	}
	return deleted, nil
}

func relayLogDeleteCandidates(ctx context.Context, limit int, upper, excess int64, mainSQL, indexSQL string, hasChunks bool) ([]int64, int64, error) {
	conn := db.GetReadDB().WithContext(ctx)
	hasIndex, err := relayLogStorageHasIndex(ctx, conn)
	if err != nil {
		return nil, 0, err
	}
	columns := "id, " + mainSQL + "+256 AS bytes"
	if hasChunks {
		columns += ", CASE WHEN EXISTS (SELECT 1 FROM relay_log_body_refs r WHERE r.log_id = relay_logs.id) THEN 1 ELSE 0 END AS chunked"
	}
	var candidates []struct{ ID, Bytes, Chunked int64 }
	if err := conn.Model(&model.RelayLog{}).Where("id <= ?", upper).Order("id ASC").Limit(limit).
		Select(columns).Scan(&candidates).Error; err != nil {
		return nil, 0, err
	}
	ids := make([]int64, 0, len(candidates))
	indexBytes := make(map[int64]int64)
	if hasIndex && len(candidates) > 0 {
		for _, row := range candidates {
			ids = append(ids, row.ID)
		}
		var projections []struct{ ID, Bytes int64 }
		if err := conn.Table(relayLogSearchIndexTable).Where("id IN ?", ids).
			Select("id, " + indexSQL + " AS bytes").Scan(&projections).Error; err != nil {
			return nil, 0, err
		}
		for _, row := range projections {
			indexBytes[row.ID] = row.Bytes
		}
		ids = ids[:0]
	}
	var removed int64
	for _, row := range candidates {
		size := row.Bytes + indexBytes[row.ID]
		if len(ids) > 0 && removed+size > relayLogDeleteBatchMaxBytes {
			break
		}
		ids = append(ids, row.ID)
		removed += size // One oversized legacy row must still make progress.
		// Even a tiny manifest can release many MiB. Account for its actual
		// GC result before adding another ID to the deletion prefix.
		if row.Chunked != 0 || removed >= excess || removed >= relayLogDeleteBatchMaxBytes {
			break
		}
	}
	return ids, removed, nil
}
