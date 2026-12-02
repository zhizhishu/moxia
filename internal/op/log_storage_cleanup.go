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
	"sync/atomic"
	"time"

	"github.com/zhizhishu/octopus/internal/model"
)

// errCleanupAlreadyRunning 表示上一次手动清理还没跑完。
var errCleanupAlreadyRunning = errors.New("日志清理正在进行中, 请稍候再试")

// RelayLogCleanupResult 是一次手动清理的结果。
//
// 回 before/after 而不是只回成功：用户点这个按钮的目的就是"看它降了多少"，
// 只回 ok 等于什么都没说。
type RelayLogCleanupResult struct {
	BeforeBytes int64 `json:"before_bytes"`
	AfterBytes  int64 `json:"after_bytes"`
	FreedBytes  int64 `json:"freed_bytes"`
	Vacuumed    bool  `json:"vacuumed"`
	Partial     bool  `json:"partial,omitempty"`
	// Note 用中性措辞说明"删了行不等于文件立刻变小"，避免用户以为没生效。
	Note string `json:"note,omitempty"`
}

// relayLogCleanupRunning 是手动清理的单飞标志。
//
// 为什么需要：清理要跑 VACUUM，VACUUM 会重建整个数据库文件、独占写锁。
// 用户连点两次就会让第二个请求排在锁上，界面看起来像卡死。用 CAS 直接拒掉
// 第二次，比排队更诚实。
var relayLogCleanupRunning atomic.Bool

// RelayLogCleanupNow 立即按当前上限收缩一次，返回清理前后的占用。
func RelayLogCleanupNow(ctx context.Context) (RelayLogCleanupResult, error) {
	if !relayLogCleanupRunning.CompareAndSwap(false, true) {
		return RelayLogCleanupResult{}, errCleanupAlreadyRunning
	}
	defer relayLogCleanupRunning.Store(false)

	before, _, err := relayLogStoredBytes(ctx, nil)
	if err != nil {
		return RelayLogCleanupResult{}, err
	}

	if err := relayLogCleanupByStorageBounded(ctx); err != nil {
		return RelayLogCleanupResult{}, err
	}

	after, _, err := relayLogStoredBytes(ctx, nil)
	if err != nil {
		return RelayLogCleanupResult{}, err
	}

	result := RelayLogCleanupResult{
		BeforeBytes: before,
		AfterBytes:  after,
		FreedBytes:  before - after,
	}
	if result.FreedBytes > 0 {
		result.Note = "日志已按上限收缩。"
	} else {
		// 一行都没删，但库里可能仍躺着历史死空间（删日志只标空闲、不还文件）。
		// 用户点"立即清理"就是想看到空间变小，所以这里也要尝试回收——
		// 冷却期与阈值判断都在 relayLogReclaimDue 里，不会白跑。
		result.Note = "当前占用未超过上限，未删除任何日志。"
		// 手动触发同样服从开关：关掉自动回收的人，不该在点按钮时被静默回收。
		enabled, _ := SettingGetBool(model.SettingKeyRelayLogReclaimEnabled)
		var due bool
		if enabled {
			due, _, _, _ = relayLogReclaimDue(ctx, time.Now())
		}
		if !due {
			return result, nil
		}
	}
	mode, inc, vacuumErr := relayLogVacuumDetailed(ctx, autoIncrementalVacuumOptions())
	result.Partial = mode == "incremental" && inc.partial()
	recordReclaimCooldown(result.Partial || isSQLiteBusyErr(vacuumErr) || errors.Is(vacuumErr, ErrDBCompactBusy))
	switch {
	case vacuumErr != nil:
		result.Note += " 空间回收失败(" + vacuumErr.Error() + ")。"
	case result.Partial:
		result.Vacuumed = inc.ReclaimedPages > 0
		result.Note += fmt.Sprintf(" 本次分批回收尚未完成，已确认回收 %d 页。", inc.ReclaimedPages)
	default:
		result.Vacuumed = true
		result.Note += " 空间整理已完成。"
	}
	return result, nil
}

// ───────────────────────────── 死空间回收 ─────────────────────────────
//
// 上面那套 relayLogVacuum 的触发条件原本是「本轮确实删掉了行」。那个判据有个
// 致命缺口，生产上真实发生过：
//
//   日志只跨 3 天、保留期 30 天 → 清理任务每 10 分钟跑一次，每次一行都删不掉
//   → afterRows == beforeRows → VACUUM 那一步永远进不去。
//   而库里躺着 11.7 GiB 空闲页（历史大清理删掉 6 万行留下的），永远不会被回收。
//
// 也就是说：**回收空间的能力只在"刚好删了东西"那一次才被唤醒，历史遗留的死空间
// 没人管**。日志删得越干净，这个 bug 越不可能被触发——越健康越看不见。
//
// 现在的判据改成看库自己的体检数字：空闲页占总页数超过阈值就回收。这与"这轮删没
// 删"完全解耦，谁留下的死空间都能被收拾掉。
