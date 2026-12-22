package op

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func RelayLogSaveDBTask(ctx context.Context) error {
	log.Debugf("relay log save db task started")
	startTime := time.Now()
	defer func() {
		log.Debugf("relay log save db task finished, save time: %s", time.Since(startTime))
	}()
	enabled, err := SettingGetBool(model.SettingKeyRelayLogKeepEnabled)
	if err != nil {
		return err
	}

	if enabled {
		flushCtx, cancel := context.WithTimeout(ctx, relayLogFlushTimeout)
		flushErr := relayLogFlushToDB(flushCtx)
		cancel()
		workCtx, finishWork := relayLogBeforeReclaimContext(ctx)
		cleanupErr := relayLogCleanup(workCtx)
		// 日志删完再清扫图片：刚失去最后一条引用的文件这一轮就能看到。
		relayLogImageSweepLogged(workCtx, RelayLogImageOrphanGrace)
		_, freedChunkBytes, sweepErr := RelayLogSweepOrphanBodyChunks(workCtx, 2000)
		relayLogInvalidateFreedChunks(freedChunkBytes)
		_, _, compactErr := RelayLogCompactLegacyBodies(workCtx, 128, 20*time.Second)
		finishWork()
		// Reclaim historical free pages even when this sweep made no new garbage.
		// Use the parent's reserved tail, not the (possibly exhausted) scan budget.
		if ctx.Err() == nil {
			reclaimCtx, stop := context.WithTimeout(ctx, 45*time.Second)
			_ = RelayLogReclaimDeadSpace(reclaimCtx)
			stop()
		}
		// 用量汇总按自己的保留天数（stats_keep_period）清理，与日志清理互不影响。
		rollupErr := StatsUsageRollupCleanup(ctx)
		// 脱敏实证遥测（redact_events）也有自己的短留存（redact_audit_keep_days：
		// 0 = 只记统计、不存原文片段，统计行按 30 天保留）。失败只并入错误，
		// 不改变 relay_logs 与 stats_usage_rollups 的行为。
		_, auditErr := RedactEventsPrune(ctx, RedactAuditKeepDays())
		return errors.Join(flushErr, cleanupErr, rollupErr, auditErr, sweepErr, compactErr)
	}
	// 不落库时不会再存新图，但以前存的照样要过期、照样受容量上限约束。
	relayLogImageSweepLogged(ctx, RelayLogImageOrphanGrace)

	// 如果未启用日志保存，检查缓存大小，如果超过限制则清理旧日志
	relayLogCacheLock.Lock()
	if len(relayLogCache) > relayLogMaxSizeNoDB || relayLogPendingBytes > relayLogPendingByteBudget {
		relayLogTrimCacheLocked(relayLogMaxSizeNoDB / 2)
	}
	relayLogCacheLock.Unlock()

	_, auditErr := RedactEventsPrune(ctx, RedactAuditKeepDays())
	return errors.Join(StatsUsageRollupCleanup(ctx), auditErr)
}

// The flush keeps priority. Bound optional scans/compaction so they cannot consume
// the entire remaining parent deadline before the independent reclaim probe.
func relayLogBeforeReclaimContext(parent context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := parent.Deadline(); ok {
		reserve := min(45*time.Second, max(time.Duration(0), time.Until(deadline)/3))
		return context.WithDeadline(parent, deadline.Add(-reserve))
	}
	return context.WithCancel(parent)
}

func relayLogCleanup(ctx context.Context) error {
	keepPeriod, err := SettingGetInt(model.SettingKeyRelayLogKeepPeriod)
	if err != nil {
		return err
	}

	if keepPeriod > 0 {
		cutoffTime := time.Now().Add(-time.Duration(keepPeriod) * 24 * time.Hour).Unix()
		// 按时间分批删，而不是"先把所有过期 id Pluck 进一个切片"。
		//
		// 旧写法在大库上是个陷阱：过期 id 可能有几十万个，一个 []int64 就是几 MB，
		// 之后还要拼成 `id IN (?,?,…)` 的超长语句 —— 参数个数有上限，且整条语句
		// 要在内存里拼出来。分批删的成本只与删除量成正比，内存却是常量。
		if err := relayLogDeleteExpiredBefore(ctx, cutoffTime); err != nil {
			return err
		}
	}
	// 调试详情比日志本身短命：3 天后只清这一列，日志行照常按保留期走。
	if err := relayLogClearExpiredDebugInfo(ctx); err != nil {
		return err
	}

	return relayLogCleanupByStorage(ctx)
}

func relayLogMaxStorage() (float64, int64, error) {
	value, err := SettingGetString(model.SettingKeyRelayLogMaxStorageGB)
	if err != nil {
		return 0, 0, err
	}
	maxGB, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil {
		return 0, 0, err
	}
	if maxGB <= 0 || math.IsNaN(maxGB) || math.IsInf(maxGB, 0) {
		return 0, 0, nil
	}
	maxBytes := int64(maxGB * bytesPerGB)
	return maxGB, maxBytes, nil
}

func relayLogApproxBytes(relayLog model.RelayLog) int64 {
	size := len(relayLog.RequestModelName) +
		len(relayLog.RequestEndpoint) +
		len(relayLog.RequestPath) +
		len(relayLog.RequestAPIKeyName) +
		len(relayLog.ChannelName) +
		len(relayLog.ActualModelName) +
		len(relayLog.RequestContent) +
		len(relayLog.UpstreamRequestBody) +
		len(relayLog.ResponseContent) +
		len(relayLog.Error) +
		256

	if len(relayLog.Attempts) > 0 {
		if data, err := json.Marshal(relayLog.Attempts); err == nil {
			size += len(data)
		}
	}
	if relayLog.DebugInfo != nil {
		if data, err := json.Marshal(relayLog.DebugInfo); err == nil {
			size += len(data)
		}
	}

	return int64(size)
}

// ─────────────────── 待落库队列的 payload 预算 ───────────────────

func relayLogCleanupByStorage(ctx context.Context) error {
	// 旧实现在这里把所有日志正文一次性读进内存再倒推要删的 id：生产上几十万行
	// 就是几十 GB 内存，进程被 OOM 杀掉后清理永远跑不完，磁盘只涨不降
	// (设置 10GB、实际 59GB 就是这么来的)。改为全 SQL 聚合 + 分批删除，
	// 内存与数据量无关。详见 log_storage.go。
	//
	// Reuse one completed paged measurement; reclaim follows committed deletes.
	_, cleanupErr := relayLogCleanupStorageMeasured(ctx)
	return cleanupErr
}

func RelayLogStorageInfo(ctx context.Context, scope *model.RelayLogScope) (model.RelayLogStorage, error) {
	// 旧实现同样要先读全表正文才能算字节数，管理页一问就卡死(实测生产 15s 无响应)。
	// 现在走 SQL 聚合，并额外把搜索投影表的占用算进来。详见 log_storage.go。
	return relayLogStorageInfoBounded(ctx, scope)
}
