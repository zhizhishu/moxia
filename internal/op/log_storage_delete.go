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
	"errors"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/utils/log"
	"gorm.io/gorm"
)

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
	probe := db.GetDB().WithContext(ctx).Model(&model.RelayLog{}).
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
		if err := db.GetDB().WithContext(ctx).Model(&model.RelayLog{}).
			Where("time < ?", cutoff).
			Order("id ASC").Limit(relayLogDeleteChunk).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}

		// 投影删不掉就整批跳过，绝不先删主表。
		//
		// 主表一删，这条投影行就再没有 time 可比、没有 id 可查，变成永久孤儿：
		// 保留期从主表取 id、容量只看主表字节，两条判据都够不着它。
		// 宁可这一轮少删一批（下一轮 10 分钟后重试），也不要留下清不掉的垃圾。
		if err := relayLogSearchIndexDeleteByIDs(db.GetDB().WithContext(ctx), ids); err != nil {
			log.Warnf("relay log cleanup skipped a batch of %d: search index delete failed: %v", len(ids), err)
			return err
		}
		relayLogImageRefsDeleteByLogIDs(db.GetDB().WithContext(ctx), ids)
		if err := db.GetDB().WithContext(ctx).Where("id IN ?", ids).Delete(&model.RelayLog{}).Error; err != nil {
			return err
		}

		// 保留期清理是"能删多少删多少"，不该把一次任务拖成几小时；剩下的
		// 下一轮(10 分钟后)继续。这让单次任务的耗时有上界。
		if time.Since(start) > deadline {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// Measure once, then delete the shortest oldest prefix using measured row sizes.
func relayLogCleanupByStorageBounded(ctx context.Context) error {
	_, err := relayLogCleanupStorageMeasured(ctx)
	return err
}

const relayLogDeleteChunk = 5000

func relayLogCleanupStorageMeasured(ctx context.Context) (int64, error) {
	_, maxBytes, err := relayLogMaxStorage()
	if err != nil || maxBytes <= 0 {
		return 0, err
	}
	measured, err := relayLogStorageMeasured(ctx, nil)
	if err != nil {
		return 0, err
	}
	// Orphans cannot authorize deletion of unrelated live logs.
	remaining := measured.MainBytes + measured.IndexBytes - measured.OrphanBytes
	hasOctetLength, err := relayLogHasOctetLength(ctx, db.GetDB())
	if err != nil {
		return 0, err
	}
	mainSQL, indexSQL := relayLogBytesSQL(hasOctetLength), relayLogIndexBytesSQL(hasOctetLength)
	var deleted int64
	for remaining > maxBytes && measured.Rows-deleted > 1 {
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
		var removed int64
		var ids []int64
		err = db.GetDB().WithContext(pageCtx).Transaction(func(tx *gorm.DB) error {
			hasIndex, err := relayLogStorageHasIndex(pageCtx, tx)
			if err != nil {
				return err
			}
			var candidates []struct{ ID, Bytes int64 }
			limit := relayLogStoragePageSize
			if available := measured.Rows - deleted - 1; available < int64(limit) {
				limit = int(available)
			}
			if err := tx.Model(&model.RelayLog{}).Where("id <= ?", measured.Upper).Order("id ASC").Limit(limit).
				Select("id, " + mainSQL + "+256 AS bytes").Scan(&candidates).Error; err != nil {
				return err
			}
			indexBytesByID := make(map[int64]int64, len(candidates))
			if hasIndex && len(candidates) > 0 {
				candidateIDs := make([]int64, len(candidates))
				for i, candidate := range candidates {
					candidateIDs[i] = candidate.ID
				}
				var projection []struct{ ID, Bytes int64 }
				if err := tx.Table(relayLogSearchIndexTable).Where("id IN ?", candidateIDs).Select("id, " + indexSQL + " AS bytes").Scan(&projection).Error; err != nil {
					return err
				}
				for _, row := range projection {
					indexBytesByID[row.ID] = row.Bytes
				}
			}
			for _, candidate := range candidates {
				bytes := candidate.Bytes + indexBytesByID[candidate.ID]
				ids = append(ids, candidate.ID)
				removed += bytes
				if remaining-removed <= maxBytes {
					break
				}
			}
			if len(ids) == 0 {
				return nil
			}
			if err := relayLogSearchIndexDeleteByIDs(tx, ids); err != nil {
				return err
			}
			if relayLogImageTableReady(tx) {
				if err := tx.Where("log_id IN ?", ids).Delete(&model.RelayLogImage{}).Error; err != nil {
					return err
				}
			}
			return tx.Where("id IN ?", ids).Delete(&model.RelayLog{}).Error
		})
		relayLogStorageCache.Lock()
		relayLogStorageCache.activeMutations--
		if err == nil && len(ids) != 0 {
			relayLogStorageCache.generation++
			measured.Generation = relayLogStorageCache.generation
			clear(relayLogStorageCache.entries)
		}
		relayLogStorageCache.Unlock()
		relayLogStorageMutationMu.Unlock()
		release()
		if err != nil {
			return deleted, err
		}
		if len(ids) == 0 {
			break
		}
		remaining -= removed
		deleted += int64(len(ids))
	}
	if measured.OrphanBytes > 0 && remaining+measured.OrphanBytes > maxBytes {
		return deleted, errors.New("orphan log search rows require repair")
	}
	return deleted, nil
}

// relayLogDeleteOldest 从最旧的开始删最多 want 行，返回实际删除的行数。
//
// 全程按 id 游标推进，每批都是"取一批 id → 删这批"，不做任何全表统计，
// 所以成本与删除量成正比，而不是与表大小成正比。
func relayLogDeleteOldest(ctx context.Context, want int64) (int64, error) {
	endMutation, err := relayLogStorageMutation(ctx)
	if err != nil {
		return 0, err
	}
	defer endMutation()
	var deleted int64
	var lastID int64

	for deleted < want {
		batch := int64(relayLogDeleteChunk)
		if remaining := want - deleted; remaining < batch {
			batch = remaining
		}

		var ids []int64
		query := db.GetDB().WithContext(ctx).Model(&model.RelayLog{}).
			Where("id > ?", lastID).Order("id ASC").Limit(int(batch))
		if err := query.Pluck("id", &ids).Error; err != nil {
			return deleted, err
		}
		if len(ids) == 0 {
			return deleted, nil
		}
		lastID = ids[len(ids)-1]

		// 投影表先删：这些 id 即将从主表消失，留着就会"搜得到但打不开"。
		// 删不掉就跳过这一批——理由同保留期清理，见上。
		if err := relayLogSearchIndexDeleteByIDs(db.GetDB().WithContext(ctx), ids); err != nil {
			log.Warnf("relay log purge skipped a batch of %d: search index delete failed: %v", len(ids), err)
			return deleted, err
		}
		relayLogImageRefsDeleteByLogIDs(db.GetDB().WithContext(ctx), ids)
		if err := db.GetDB().WithContext(ctx).Where("id IN ?", ids).Delete(&model.RelayLog{}).Error; err != nil {
			return deleted, err
		}
		deleted += int64(len(ids))

		// 每批之间检查上下文，长清理能被取消打断。
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}
