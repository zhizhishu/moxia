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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/utils/log"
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
	if short && !due {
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
	due, free, _, reason := relayLogReclaimDue(ctx, now)
	if !due {
		log.Debugf("relay log dead-space reclaim skipped: %s", reason)
		return nil
	}

	// 先记时间戳再动手：如果 VACUUM 把进程拖死/被 OOM 杀掉，重启后不会立刻又
	// 扑上来重排一次。宁可晚 6 小时回收，也不要形成"重启→VACUUM→被杀"的死循环。
	recordReclaimCooldown(false)
	log.Infof("relay log dead-space reclaim starting: %s", reason)
	start := time.Now()
	mode, inc, err := relayLogVacuumDetailed(ctx, autoIncrementalVacuumOptions())
	if err != nil {
		if isSQLiteBusyErr(err) || errors.Is(err, ErrDBCompactBusy) {
			recordReclaimCooldown(true)
		}
		logVacuumFailure("relay log dead-space reclaim", err)
		return nil
	}
	more := mode == "incremental" && inc.partial()
	recordReclaimCooldown(more)

	// 复核实际效果：不假装成功。这里读的是回收后的真实数字。
	var afterFree int64
	verifyErr := db.GetDB().WithContext(ctx).Raw("PRAGMA freelist_count").Row().Scan(&afterFree)
	if verifyErr != nil {
		log.Infof("relay log dead-space reclaim finished in %s (无法复核空闲页: %v)", time.Since(start).Truncate(time.Second), verifyErr)
		return nil
	}

	var pageSize int64
	if err := db.GetDB().WithContext(ctx).Raw("PRAGMA page_size").Row().Scan(&pageSize); err != nil {
		pageSize = 4096
	}
	log.Infof("relay log dead-space reclaim finished in %s: mode=%s batches=%d free pages %d → %d (reclaimed ~%s) retry_soon=%t",
		time.Since(start).Truncate(time.Second), mode, inc.Batches, free, afterFree, humanBytes((free-afterFree)*pageSize), more)
	return nil
}

func logVacuumFailure(action string, err error) {
	if errors.Is(err, ErrDBCompactBusy) || strings.Contains(err.Error(), "磁盘可用空间不足") {
		log.Debugf("%s skipped: %v", action, err)
	} else {
		log.Warnf("%s failed: %v", action, err)
	}
}
