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
	"database/sql"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
)

// relayLogIncrementalVacuum 尝试用 PRAGMA incremental_vacuum 把空闲页还给文件系统。
//
// 这是比完整 VACUUM 便宜得多的一步，也是"删了却不缩小"的根治手段：
//   - 完整 VACUUM 要重建整个文件，峰值临时空间约等于库大小，一次几十分钟；
//   - incremental_vacuum 只把 freelist 头部的 N 页搬走并同步截断文件，代价与
//     回收量成正比，可以每轮清理后顺手跑一次。
//
// 前提是库的 auto_vacuum 模式为 INCREMENTAL。SQLite 官方规定：已有库从 none
// 改成 incremental **必须跑一次完整 VACUUM** 才生效，光发 pragma 是静默无效的。
// 所以这里先探测实际模式：
//   - 已是 incremental(2) -> 直接增量回收；
//   - 仍是 none(0)        -> 返回 needsFullVacuum，由调用方决定是否做完整 VACUUM。
//
// 返回 (回收页数, needsFullVacuum, error)。
func relayLogIncrementalVacuum(ctx context.Context, maxPages int64) (int64, bool, error) {
	opts := autoIncrementalVacuumOptions()
	opts.MaxPages, opts.MaxDuration = maxPages, 0
	r, err := relayLogIncrementalVacuumBatched(ctx, opts)
	return r.ReclaimedPages, r.NeedsFull, err
}

var (
	incrementalVacuumChunkPages           int64 = 2048
	incrementalVacuumBatchPause                 = 25 * time.Millisecond
	incrementalVacuumCheckpointEveryPages int64 = 16384
	incrementalVacuumAutoMaxPages         int64 = 131072
	incrementalVacuumAutoMaxDuration            = 30 * time.Second
	incrementalVacuumManualMaxPages       int64 = 524288
	incrementalVacuumManualMaxDuration          = 2 * time.Minute
	relayLogReclaimPartialCooldown              = 5 * time.Minute
	relayLogReclaimShortCooldown          atomic.Bool
)

type incrementalVacuumOptions struct {
	ChunkPages, MaxPages, CheckpointEveryPages int64
	BatchPause, MaxDuration                    time.Duration
	background                                 bool
}

type incrementalVacuumResult struct {
	Mode, stop                                          string
	InitialFree, RemainingFree, ReclaimedPages, Batches int64
	NeedsFull, HitBudget, StoppedBusy, StoppedCancel    bool
}

func autoIncrementalVacuumOptions() incrementalVacuumOptions {
	return incrementalVacuumOptions{ChunkPages: incrementalVacuumChunkPages, BatchPause: incrementalVacuumBatchPause,
		CheckpointEveryPages: incrementalVacuumCheckpointEveryPages, MaxPages: incrementalVacuumAutoMaxPages, MaxDuration: incrementalVacuumAutoMaxDuration}
}

func manualIncrementalVacuumOptions() incrementalVacuumOptions {
	opts := autoIncrementalVacuumOptions()
	opts.MaxPages, opts.MaxDuration = incrementalVacuumManualMaxPages, incrementalVacuumManualMaxDuration
	return opts
}

func (r incrementalVacuumResult) partial() bool {
	return !r.NeedsFull && (r.HitBudget || r.StoppedBusy || r.RemainingFree > 0)
}

func relayLogIncrementalVacuumBatched(parent context.Context, opts incrementalVacuumOptions) (res incrementalVacuumResult, err error) {
	ctx := parent
	if opts.MaxDuration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, opts.MaxDuration)
		defer cancel()
	}
	// Distinguish an operator cancellation from our own maintenance budget,
	// including timeout while waiting for a connection during the first probe.
	defer func() {
		if parent.Err() != nil {
			res.StoppedCancel = true
			err = parent.Err()
			return
		}
		if ctx.Err() != nil {
			res.NeedsFull, res.StoppedCancel, res.HitBudget = false, false, true
			res.Mode, err = "incremental", nil
		}
	}()
	if err := ctx.Err(); err != nil {
		res.StoppedCancel = true
		return res, err
	}
	conn := db.GetDB().WithContext(ctx)
	var mode int64
	if err := conn.Raw("PRAGMA auto_vacuum").Row().Scan(&mode); err != nil {
		return res, err
	}
	if mode != 2 {
		res.NeedsFull = true
		return res, nil
	}
	res.Mode = "incremental"
	if err := conn.Raw("PRAGMA freelist_count").Row().Scan(&res.InitialFree); err != nil {
		return res, err
	}
	res.RemainingFree = res.InitialFree
	if opts.background {
		return microReclaim(ctx, opts, false, res, regularReclaimBatch)
	}
	chunk := opts.ChunkPages
	if chunk <= 0 {
		chunk = incrementalVacuumChunkPages
	}
	var charged, sinceCheckpoint int64
	for res.RemainingFree > 0 {
		if err := ctx.Err(); err != nil {
			res.StoppedCancel = true
			return res, err
		}
		n := min(chunk, res.RemainingFree)
		if opts.MaxPages > 0 {
			n = min(n, opts.MaxPages-charged)
		}
		charged += n
		sinceCheckpoint += n
		// SQLite PRAGMAs do not accept placeholders; n is bounded and numeric.
		if err := sqliteIncrementalVacuumBatch(conn, n); err != nil {
			if isSQLiteBusyErr(err) && res.ReclaimedPages > 0 {
				res.StoppedBusy = true
				break
			}
			return res, err
		}
		var after int64
		if err := conn.Raw("PRAGMA freelist_count").Row().Scan(&after); err != nil {
			if isSQLiteBusyErr(err) && res.ReclaimedPages > 0 {
				res.StoppedBusy = true
				break
			}
			return res, err
		}
		moved := res.RemainingFree - after
		res.Batches++
		res.RemainingFree = after
		if moved <= 0 {
			break
		}
		// Concurrent writers can consume free pages too; never credit more than requested.
		moved = min(moved, n)
		res.ReclaimedPages += moved
		if after == 0 {
			break
		}
		if opts.MaxPages > 0 && charged >= opts.MaxPages {
			res.HitBudget = true
			break
		}
		if opts.CheckpointEveryPages > 0 && sinceCheckpoint >= opts.CheckpointEveryPages {
			if err := sqliteWALCheckpointPassive(ctx); err != nil {
				log.Debugf("incremental vacuum passive checkpoint: %v", err)
			}
			sinceCheckpoint = 0
		}
		if pause := opts.BatchPause; pause > 0 {
			timer := time.NewTimer(pause)
			select {
			case <-ctx.Done():
				timer.Stop()
				res.StoppedCancel = true
				return res, ctx.Err()
			case <-timer.C:
			}
		}
	}
	return res, nil
}

// SQLite emits a result step for each moved page. Step all the way to DONE;
// driver Exec implementations need not drain result-producing PRAGMAs.
func sqliteIncrementalVacuumBatch(conn *gorm.DB, pages int64) error {
	rows, err := conn.Raw(fmt.Sprintf("PRAGMA incremental_vacuum(%d)", pages)).Rows()
	if err != nil {
		return err
	}
	return drainIncrementalRows(rows)
}

func drainIncrementalRows(rows *sql.Rows) error {
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}
