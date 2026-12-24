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
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

const (
	// relayLogReclaimFreeRatio 是触发回收的空闲页占比阈值。
	//
	// 取 0.20 的理由不是精确科学，是三条现实约束的交点：
	//   - 太低（如 0.05）：日志正常写入本来就会留几 % 空闲页，天天 VACUUM 纯属浪费；
	//   - 太高（如 0.50）：等于要等到浪费一半空间才动手，18GB 的库就是白扔 9GB；
	//   - 0.20 意味着"浪费超过五分之一"才值得付一次重排文件的代价。
	//
	// 生产实测：11.7 GiB / 17.1 GiB ≈ 0.68，远超阈值，部署后立刻会被收拾。
	relayLogReclaimFreeRatio = 0.20

	// relayLogReclaimMinFreePages 是绝对下限：空闲页太少时无论占比如何都不回收。
	//
	// 为什么要这条：小库上占比会剧烈抖动。刚建的空库删掉一行，空闲页占比可能就到
	// 50%，此时 VACUUM 毫无意义却要重建整个文件。设 1024 页（4 MiB，默认页大小）
	// 把这类噪声挡掉，让阈值只在大库上生效。
	relayLogReclaimMinFreePages = 1024
)

// relayLogReclaimCooldown 是两次回收之间的最小间隔。
//
// 🔴 这条不是优化，是安全阀。完整 VACUUM 要重建整个库文件：
//   - 生产 17.1 GiB 的库，这一步要几分钟到几十分钟；
//   - 期间 SQLite 持有排他锁，**所有读写都被挡住**；
//   - 峰值临时空间约等于库大小。
//
// 没有冷却期的话，清理任务（每 10 分钟）会反复触发重排，等于把生产库持续按住。
// 6 小时的含义：一天最多被打断 4 次，而回收一次带来的空间通常能撑很久。
const relayLogReclaimCooldown = 6 * time.Hour

// relayLogLastReclaimUnix 记录上次尝试回收的时间（Unix 秒，0 = 从未）。
//
// 用 atomic 而不是 mutex：这条只在清理任务里读写，但 relayLogVacuum 可能被
// 管理页的"立即清理"并发调到，用原子操作避免为此引入一把锁。
var relayLogLastReclaimUnix atomic.Int64

var reclaimCooldownMu sync.Mutex

func recordReclaimCooldown(short bool) {
	reclaimCooldownMu.Lock()
	defer reclaimCooldownMu.Unlock()
	relayLogReclaimShortCooldown.Store(short)
	relayLogLastReclaimUnix.Store(time.Now().Unix())
}

// relayLogReclaimDue 判断当前是否该回收死空间，并给出人话理由。
//
// 返回 (是否该回收, 空闲页数, 总页数, 理由)。理由用于日志——运维看到"为什么这次
// 没回收"比看到一片沉默有用得多，沉默会让人以为功能坏了。
func relayLogReclaimDue(ctx context.Context, now time.Time) (bool, int64, int64, string) {
	// 冷却期必须先判、且必须**在碰数据库之前**判。
	//
	// 这不是微优化：冷却期内去读 PRAGMA 是纯粹的无用功，更糟的是它要求数据库
	// 一定可用。让"该不该回收"的答案依赖一个根本不需要的信息，会把一个纯策略
	// 判断变成可能失败的操作。测试里正是因为顺序写反，冷却期用例直接撞了空库 panic。
	reclaimCooldownMu.Lock()
	stamp := relayLogLastReclaimUnix.Load()
	short := relayLogReclaimShortCooldown.Load()
	reclaimCooldownMu.Unlock()
	last := time.Time{}
	if stamp > 0 {
		last = time.Unix(stamp, 0)
	}
	if !last.IsZero() && short {
		if since := now.Sub(last); since < relayLogReclaimPartialCooldown {
			return false, 0, 0, fmt.Sprintf("距上次分批回收仅 %s，短暂冷却期内(阈值 %s)", since.Truncate(time.Second), relayLogReclaimPartialCooldown)
		}
		last = time.Time{} // The short cooldown already elapsed; only thresholds remain.
	}
	if !last.IsZero() && now.Sub(last) < relayLogReclaimCooldown {
		_, reason := relayLogReclaimDecision(0, 0, last, now)
		return false, 0, 0, reason
	}

	var free, total int64
	if err := db.GetDB().WithContext(ctx).Raw("PRAGMA freelist_count").Row().Scan(&free); err != nil {
		return false, 0, 0, "无法读取空闲页数: " + err.Error()
	}
	if err := db.GetDB().WithContext(ctx).Raw("PRAGMA page_count").Row().Scan(&total); err != nil {
		return false, 0, 0, "无法读取总页数: " + err.Error()
	}

	due, reason := relayLogReclaimDecision(free, total, last, now)
	if short && !due && !incrementalReclaimDue(free, total) {
		reclaimCooldownMu.Lock()
		if relayLogLastReclaimUnix.Load() == stamp {
			relayLogReclaimShortCooldown.Store(false)
		}
		reclaimCooldownMu.Unlock()
	}
	return due, free, total, reason
}

// relayLogReclaimDecision 是纯粹的判定函数：不碰 DB、不读时钟，只看入参。
//
// 抽出来的原因很实际——阈值和冷却这两条规则最容易改错，也最需要测试，而它们与
// 数据库一点关系都没有。测试里不必真的把一个库撑出 1024 页空闲区，只要喂数字。
func relayLogReclaimDecision(free, total int64, lastReclaim, now time.Time) (bool, string) {
	// 冷却期优先：最便宜，也最该短路——刚重排完再问什么都没意义。
	if !lastReclaim.IsZero() {
		since := now.Sub(lastReclaim)
		if since < relayLogReclaimCooldown {
			return false, fmt.Sprintf("距上次回收仅 %s，冷却期内(阈值 %s)", since.Truncate(time.Minute), relayLogReclaimCooldown)
		}
	}

	if total <= 0 {
		return false, "数据库页数为 0，跳过"
	}
	if free < relayLogReclaimMinFreePages {
		return false, fmt.Sprintf("空闲页 %d 未达下限 %d，不值得重排文件", free, relayLogReclaimMinFreePages)
	}

	ratio := float64(free) / float64(total)
	if ratio < relayLogReclaimFreeRatio {
		return false, fmt.Sprintf("空闲页占比 %.1f%% 未达阈值 %.0f%%", ratio*100, relayLogReclaimFreeRatio*100)
	}

	return true, fmt.Sprintf("空闲页占比 %.1f%%(%d/%d) 超过阈值 %.0f%%", ratio*100, free, total, relayLogReclaimFreeRatio*100)
}

// RelayLogReclaimDeadSpace 检查并按需回收 SQLite 死空间。
//
// 这是一个**独立于删除**的动作：不删任何日志，只把已经被标成空闲的页还给文件系统。
// 由清理任务在每轮删除之后调用；即使一行都没删，只要死空间够多也会回收。
//
// 失败不返回错误给调用方中断清理流程——空间没还回去不是故障，下次还会再试。
// 但会把原因写进日志（Debugf 级别：磁盘不够时跳过是预期行为，每 10 分钟报 WARN
// 只会把真正的问题淹掉）。
func RelayLogReclaimDeadSpace(ctx context.Context) error {
	return relayLogReclaimDeadSpace(ctx, relayLogVacuumDetailed)
}

func relayLogReclaimDeadSpace(ctx context.Context, vacuum func(context.Context, incrementalVacuumOptions) (string, incrementalVacuumResult, error)) error {
	// 开关优先，且必须最先判：这是用户应急关掉自动回收的唯一入口。
	//
	// 抄 axonhub 的做法（vacuum_enabled），但默认值相反——它默认关，让用户自己
	// 决定要不要停服务；我们默认开，因为这个库已经躺着 11.7 GiB 死空间，
	// 默认关等于永远不回收。开关留着是为了出事时能立刻止血，不是为了平时关着。
	enabled, err := SettingGetBool(model.SettingKeyRelayLogReclaimEnabled)
	if err != nil {
		// 读不到设置不该让清理任务失败，按默认（开）继续。
		log.Debugf("relay log reclaim: 无法读取开关，按默认开启继续: %v", err)
	} else if !enabled {
		log.Debugf("relay log dead-space reclaim disabled by setting")
		return nil
	}

	now := time.Now()
	if !db.IsSQLite(db.GetDB()) {
		return nil
	}
	due, free, _, reason := relayLogReclaimDue(ctx, now)
	if !due {
		log.Debugf("relay log dead-space reclaim skipped: %s", reason)
		return nil
	}

	// Never arm the long cooldown until the outcome is known.
	recordReclaimCooldown(true)
	path := sqliteMainPath(ctx)
	startBytes, startWAL := reclaimFileBytes(path), reclaimWALBytes(path)
	opts := autoIncrementalVacuumOptions()
	opts.background = true
	mode, inc, runErr := vacuum(ctx, opts)
	if mode == "" {
		mode = "auto"
	}
	after, total := int64(-1), int64(0)
	vacuumErr := runErr
	if runErr == nil {
		runErr = db.GetDB().WithContext(ctx).Raw("SELECT freelist_count, page_count FROM pragma_freelist_count, pragma_page_count").Row().Scan(&after, &total)
	}
	stop := reclaimStop(runErr)
	short := transientReclaimError(runErr)
	if runErr == nil {
		short = incrementalReclaimDue(after, total)
		switch {
		case inc.StoppedBusy:
			stop = "busy"
		case short:
			stop = "backlog"
		}
	}
	if inc.stop != "" && (vacuumErr != nil || runErr == nil) {
		stop = inc.stop
	}
	recordReclaimCooldown(short)
	delay := relayLogReclaimCooldown
	if short {
		delay = relayLogReclaimPartialCooldown
	}
	moved := inc.ReclaimedPages
	if mode == "full" && after >= 0 {
		moved = max(int64(0), free-after)
	}
	if after < 0 && inc.Batches > 0 {
		after = inc.RemainingFree // last successful sample, before the failure
	}
	regularReclaimReport.observe(mode, moved, free, after, startBytes, reclaimFileBytes(path), stop, delay, startWAL, reclaimWALBytes(path))
	return nil
}

func transientReclaimError(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, ErrDBCompactBusy) || isSQLiteBusyErr(err)
}

func reclaimStop(err error) string {
	switch {
	case err == nil:
		return "complete"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, ErrDBCompactBusy), isSQLiteBusyErr(err):
		return "busy"
	default:
		return "error"
	}
}

// Only this incremental path accepts absolute backlog without the ratio gate.
// In particular a low ratio must not authorize the regular task's full VACUUM.
func incrementalReclaimDue(free, total int64) bool {
	return total > 0 && free >= relayLogReclaimMinFreePages &&
		(free >= 65536 || float64(free)/float64(total) >= relayLogReclaimFreeRatio)
}

const tickReclaimCooldown = time.Minute

var tickReclaimNext, tickReclaimKnownFree atomic.Int64

// RelayLogReclaimIncrementalTick is independent of the regular, potentially
// full VACUUM cooldown. It never requests a mode conversion or full VACUUM.
func RelayLogReclaimIncrementalTick(ctx context.Context) {
	// Flush only pending eligible summaries, including a final, now-drained burst.
	tickReclaimReport.flush()
	regularReclaimReport.flush()
	enabled, err := SettingGetBool(model.SettingKeyRelayLogReclaimEnabled)
	if err != nil || !enabled || ctx.Err() != nil || !db.IsSQLite(db.GetDB()) {
		return
	}
	now := time.Now()
	prev := tickReclaimNext.Load()
	if prev > now.UnixNano() {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, time.Second)
	var path string
	var av, free, total int64
	err = db.GetReadDB().WithContext(probeCtx).Raw("SELECT file, auto_vacuum, freelist_count, page_count FROM pragma_database_list, pragma_auto_vacuum, pragma_freelist_count, pragma_page_count WHERE name='main'").Row().Scan(&path, &av, &free, &total)
	cancel()
	if err != nil {
		// Never warn for unknown/idle databases. A failed subsequent probe on a
		// previously eligible backlog is observable, with unknown values explicit.
		last := tickReclaimKnownFree.Load()
		if last > 0 && tickReclaimNext.CompareAndSwap(prev, now.Add(tickReclaimCooldown).UnixNano()) {
			tickReclaimReport.observe("incremental", 0, last, -1, -1, -1, "probe_"+reclaimStop(err), tickReclaimCooldown)
		}
		return
	}
	if path == "" || av != 2 || !incrementalReclaimDue(free, total) {
		tickReclaimKnownFree.Store(0)
		return
	}
	tickReclaimKnownFree.Store(free)
	if !tickReclaimNext.CompareAndSwap(prev, now.Add(tickReclaimCooldown).UnixNano()) {
		return
	}
	startBytes, startWAL := reclaimFileBytes(path), reclaimWALBytes(path)
	moved, after := int64(0), free
	stop := "vacuum_mutex"
	if dbVacuumMu.TryLock() {
		func() {
			defer dbVacuumMu.Unlock()
			moved, after, stop = runLowPriorityReclaim(ctx, free)
		}()
	}
	if stop == "below_threshold" || stop == "ineligible" {
		tickReclaimKnownFree.Store(0)
	}
	tickReclaimReport.observe("incremental", moved, free, after, startBytes, reclaimFileBytes(path), stop, tickReclaimCooldown, startWAL, reclaimWALBytes(path))
}

// -1 means unavailable; never report a failed stat as a successful truncation.
func reclaimFileBytes(path string) int64 {
	if info, err := os.Stat(path); err == nil {
		return info.Size()
	}
	return -1
}

func reclaimWALBytes(path string) int64 {
	if path == "" {
		return -1
	}
	n, err := os.Stat(path + "-wal")
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		return -1
	}
	return n.Size()
}

type reclaimWarnWindow struct {
	mu                    sync.Mutex
	last                  time.Time
	attempts, pages       int64
	firstFree, firstBytes int64
	lastFree, lastBytes   int64
	firstWAL, lastWAL     int64
	mode, stop            string
	delay                 time.Duration
	reasons               map[string]int64
}

var regularReclaimReport, tickReclaimReport reclaimWarnWindow

// Call only after observing eligible free pages. Suppress normal idle polls;
// report the first real movement or two unsuccessful attempts, then aggregate.
func (w *reclaimWarnWindow) observe(mode string, moved, before, after, bytesBefore, bytesAfter int64, stop string, delay time.Duration, wal ...int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lastWAL = -1
	if len(wal) == 2 {
		w.lastWAL = wal[1]
	}
	if w.attempts == 0 {
		w.firstWAL = -1
		if len(wal) == 2 {
			w.firstWAL = wal[0]
		}
		w.firstFree, w.firstBytes = before, bytesBefore
	}
	if w.reasons == nil {
		w.reasons = make(map[string]int64)
	}
	w.reasons[stop]++ // bounded internal labels, never database error text
	w.attempts++
	w.pages += moved
	w.lastFree, w.lastBytes = after, bytesAfter
	w.mode, w.stop, w.delay = mode, stop, delay
	w.flushLocked(time.Now())
}

func (w *reclaimWarnWindow) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushLocked(time.Now())
}

func (w *reclaimWarnWindow) flushLocked(now time.Time) {
	if w.attempts == 0 || (w.pages == 0 && w.attempts < 2) || now.Sub(w.last) < 15*time.Minute {
		return
	}
	mb := func(n int64) float64 {
		if n < 0 {
			return -1
		}
		return float64(n) / (1 << 20)
	}
	log.Warnf("relay log reclaim: mode=%s pages_moved=%d freelist_before=%d freelist_after=%d file_mb_before=%.2f file_mb_after=%.2f stop_reason=%s next_cooldown=%s attempts=%d stop_counts=%v wal_mb_before=%.2f wal_mb_after=%.2f",
		w.mode, w.pages, w.firstFree, w.lastFree, mb(w.firstBytes), mb(w.lastBytes), w.stop, w.delay, w.attempts, w.reasons, mb(w.firstWAL), mb(w.lastWAL))
	clear(w.reasons)
	w.last, w.attempts, w.pages = now, 0, 0
}
