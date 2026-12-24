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
	"strconv"
	"strings"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/utils/diskspace"
	"github.com/zhizhishu/moxia/internal/utils/log"
	"gorm.io/gorm"
)

// relayLogVacuum 在删除后把空间真正还给文件系统。
//
// 为什么必须有这一步：SQLite 删除行只是把页标成空闲放进 free list，数据文件
// 不会变小。所以"设了上限、也确实删了日志，但 db 文件还是 59GB"是预期行为，
// 不是清理没生效。
//
// 优先走增量回收(便宜)；只有库还没切成 incremental 模式时才退回完整 VACUUM。
//
// VACUUM 会重建整个数据库文件，期间需要约等于当前库大小的临时空间。
// 因此只在**确实删掉了行**之后调用，且失败不影响清理本身(空间没还回去而已)。
func relayLogVacuum(ctx context.Context) error {
	_, _, err := relayLogVacuumDetailed(ctx, autoIncrementalVacuumOptions())
	return err
}

func relayLogVacuumDetailed(ctx context.Context, opts incrementalVacuumOptions) (string, incrementalVacuumResult, error) {
	if !dbVacuumMu.TryLock() {
		return "", incrementalVacuumResult{}, ErrDBCompactBusy
	}
	defer dbVacuumMu.Unlock()
	mode, inc, err := sqliteVacuumLockedWithOpts(ctx, opts)
	if opts.background && mode == "incremental" {
		// Never escalate an automatic incremental pass to a blocking checkpoint.
		if inc.ReclaimedPages > 0 && ctx.Err() == nil {
			passiveReclaimCheckpoint(ctx)
		}
		return mode, inc, err
	}
	if err != nil {
		return mode, inc, err
	}
	// 回收/VACUUM 写下的页都在 -wal 里，-wal 不会自己变小。趁还持有 dbVacuumMu 顺手截一次：
	// 先 PASSIVE、全部搬完才用 200ms 预算试 TRUNCATE，忙就放弃（见 db_wal_checkpoint.go），
	// 代价很小。失败不算回收失败——周期 WAL 检查点任务之后还会再试。
	if res, err := sqliteWALCheckpointLocked(ctx, true); err != nil {
		log.Debugf("relay log vacuum: wal checkpoint failed: %v", err)
	} else {
		logSQLiteWALCheckpoint("after vacuum", res)
	}
	return mode, inc, nil
}

// Caller must hold dbVacuumMu throughout vacuum and its final WAL checkpoint.
func sqliteVacuumLocked(ctx context.Context) (string, error) {
	mode, _, err := sqliteVacuumLockedWithOpts(ctx, autoIncrementalVacuumOptions())
	return mode, err
}

func sqliteVacuumLockedWithOpts(ctx context.Context, opts incrementalVacuumOptions) (string, incrementalVacuumResult, error) {
	inc, err := relayLogIncrementalVacuumBatched(ctx, opts)
	if err != nil || !inc.NeedsFull {
		return inc.Mode, inc, err
	}
	mode, err := sqliteFullVacuumLocked(ctx)
	return mode, inc, err
}

func sqliteFullVacuumLocked(ctx context.Context) (string, error) {
	safe, reason, probeErr := relayLogVacuumSafety(ctx)
	if probeErr != nil {
		return "", probeErr
	}
	if !safe {
		return "", errors.New(reason)
	}

	// 顺序是硬性的，写反等于白做（2026-10-20 用 sqlite 3 实测确认）：
	//   先 VACUUM 后设 pragma -> 新库 auto_vacuum 仍是 0，增量回收继续不生效；
	//   先设 pragma 后 VACUUM -> 新库 auto_vacuum = 2，之后每次删行都能自动截断。
	// SQLite 官方也这么规定：要换 auto_vacuum 模式，必须先设 pragma，再跑 VACUUM
	// 重排整个文件。
	//
	// 另一个坑：auto_vacuum 是**连接级**设置，而 GORM 用的是连接池。分开两次
	// Exec 很可能落在不同连接上，pragma 就丢了。所以这里取出同一条连接，
	// 把两件事都钉在它上面 —— 这是这段代码唯一正确写法。
	sqlDB, err := db.GetDB().DB()
	if err != nil {
		return "", err
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "PRAGMA auto_vacuum=INCREMENTAL"); err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, "VACUUM"); err != nil {
		return "", err
	}

	// 复核：模式没切过去说明这条路仍然无效，如实记下来，不要假装成功。
	var mode int64
	if err := conn.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode); err == nil && mode != 2 {
		log.Warnf("relay log vacuum finished but auto_vacuum is still %d (expected 2); space will keep growing until this is fixed", mode)
	}
	return "full", nil
}

// relayLogVacuumSafe 判断当前是否适合做 VACUUM。
//
// VACUUM 会重建整个数据库文件，WAL 模式下峰值临时占用约等于当前库大小。
// 生产库 59GB 时如果不加判断就 VACUUM，很可能把磁盘写满 —— 那会让数据库
// **写入失败**，比"空间暂时没还回来"严重得多。所以宁可跳过并如实说明。
//
// 判据：可用空间 > 当前库大小 + 512MB 余量。拿不到库大小或可用空间时一律
// 判不安全(保守)，因为误判"够"的代价远大于少回收一次空间。
func relayLogVacuumSafe(ctx context.Context) (bool, string) {
	safe, reason, _ := relayLogVacuumSafety(ctx)
	return safe, reason
}

func relayLogVacuumSafety(ctx context.Context) (bool, string, error) {
	var pageCount, pageSize int64
	row := db.GetDB().WithContext(ctx).Raw("PRAGMA page_count").Row()
	if err := row.Scan(&pageCount); err != nil {
		return false, "无法读取数据库大小，已跳过空间回收", err
	}
	row = db.GetDB().WithContext(ctx).Raw("PRAGMA page_size").Row()
	if err := row.Scan(&pageSize); err != nil {
		return false, "无法读取数据库页大小，已跳过空间回收", err
	}
	dbBytes := pageCount * pageSize
	if dbBytes <= 0 {
		return false, "数据库大小异常，已跳过空间回收", nil
	}

	var dbPath string
	row = db.GetDB().WithContext(ctx).Raw("PRAGMA database_list").Row()
	// database_list 返回 (seq, name, file) 三列
	var seq int64
	var name string
	if err := row.Scan(&seq, &name, &dbPath); err != nil {
		return false, "无法定位数据库文件，已跳过空间回收", err
	}
	if dbPath == "" {
		return false, "无法定位数据库文件，已跳过空间回收", nil
	}
	// 取数据库文件所在目录的可用空间
	dir := dbPath
	if idx := strings.LastIndexAny(dir, "/\\"); idx > 0 {
		dir = dir[:idx]
	}

	free, ok := diskspace.Available(dir)
	if !ok {
		return false, "无法读取磁盘可用空间，已跳过空间回收", nil
	}

	const margin = 512 << 20 // 512MB 余量，留给正常写入
	if free < dbBytes+margin {
		return false, "磁盘可用空间不足以安全回收(需要约 " + humanBytes(dbBytes+margin) + "，实际可用 " + humanBytes(free) + ")，已跳过", nil
	}
	return true, "", nil
}

// humanBytes 把字节数格式化成便于阅读的形式，只用于给用户看的说明文字。
func humanBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	value := float64(n)
	idx := 0
	for value >= 1024 && idx < len(units)-1 {
		value /= 1024
		idx++
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " " + units[idx]
}

var _ = gorm.ErrRecordNotFound
