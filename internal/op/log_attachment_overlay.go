package op

import (
	"context"
	"sort"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
)

// 缓存命中且主日志尚未落库时，后台 worker 的 saved 结果可能只存在于
// relayLogAttachmentDeferred（RecordArchiveAttachmentResult 先到、RelayLogAdd 后到）。
// 读路径按“先快照 deferred，再查 DB”的顺序合并，flush 侧改成 upsert 成功后才 ack：
// 任一瞬间 deferred 或 DB 至少有一份可见，不会在提交与删除之间出现空洞。

func snapshotDeferredAttachmentResults(logIDs map[int64]bool) []relayLogAttachmentDeferredEntry {
	if relayLogAttachmentDeferredCount.Load() == 0 {
		return nil
	}
	now := time.Now()
	relayLogAttachmentDeferredMu.Lock()
	defer relayLogAttachmentDeferredMu.Unlock()
	purgeDeferredAttachmentResultsLocked(now)
	if len(relayLogAttachmentDeferred) == 0 {
		return nil
	}
	var out []relayLogAttachmentDeferredEntry
	for k, e := range relayLogAttachmentDeferred {
		if logIDs[k.logID] {
			out = append(out, e)
		}
	}
	return out
}

// ackDeferredAttachmentResult 只删除与快照完全一致的条目：并发到达的新结果保留到下次合并。
func ackDeferredAttachmentResult(snapshot relayLogAttachmentDeferredEntry) {
	key := attachmentKeyOf(snapshot.row)
	relayLogAttachmentDeferredMu.Lock()
	defer relayLogAttachmentDeferredMu.Unlock()
	current, ok := relayLogAttachmentDeferred[key]
	if !ok || !current.queuedAt.Equal(snapshot.queuedAt) || current.row != snapshot.row {
		return
	}
	delete(relayLogAttachmentDeferred, key)
	relayLogAttachmentDeferredCount.Store(int64(len(relayLogAttachmentDeferred)))
}

func deferredAttachmentEntriesForLog(logID int64, now time.Time) []relayLogAttachmentDeferredEntry {
	if logID <= 0 || relayLogAttachmentDeferredCount.Load() == 0 {
		return nil
	}
	relayLogAttachmentDeferredMu.Lock()
	defer relayLogAttachmentDeferredMu.Unlock()
	purgeDeferredAttachmentResultsLocked(now)
	var out []relayLogAttachmentDeferredEntry
	for k, e := range relayLogAttachmentDeferred {
		if k.logID == logID {
			out = append(out, e)
		}
	}
	return out
}

// deferredAttachmentRows 对 deferred 结果重新执行归属/政策代次/过期检查，
// 不信任缓存里的旧状态；父日志不存在时调用方根本不会走到这里。
func deferredAttachmentRows(entries []relayLogAttachmentDeferredEntry, parent model.RelayLog, now time.Time) []model.RelayLogAttachment {
	if len(entries) == 0 {
		return nil
	}
	rows := make([]model.RelayLogAttachment, 0, len(entries))
	for _, entry := range entries {
		row := entry.row
		relayLogAttachmentApplyChecks(&row, parent, now)
		rows = append(rows, row)
	}
	return rows
}

func mergeRelayLogAttachmentRows(dbRows, deferredRows []model.RelayLogAttachment) []model.RelayLogAttachment {
	if len(deferredRows) == 0 {
		return dbRows
	}
	rows := make([]model.RelayLogAttachment, len(dbRows))
	copy(rows, dbRows)
	index := make(map[relayLogAttachmentKey]int, len(rows)+len(deferredRows))
	for i := range rows {
		index[attachmentKeyOf(rows[i])] = i
	}
	for _, deferred := range deferredRows {
		key := attachmentKeyOf(deferred)
		if i, ok := index[key]; ok {
			// 与 relayLogAttachmentUpdateExistingTx 同口径：saved 不被非 saved 覆盖，其余 deferred 优先。
			if rows[i].State == model.RelayLogAttachmentStateSaved && deferred.State != model.RelayLogAttachmentStateSaved {
				continue
			}
			rows[i] = deferred
			continue
		}
		index[key] = len(rows)
		rows = append(rows, deferred)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Field != rows[j].Field {
			return rows[i].Field < rows[j].Field
		}
		if rows[i].Ordinal != rows[j].Ordinal {
			return rows[i].Ordinal < rows[j].Ordinal
		}
		if rows[i].Attempt != rows[j].Attempt {
			return rows[i].Attempt < rows[j].Attempt
		}
		return rows[i].ID < rows[j].ID
	})
	return rows
}

func relayLogAttachmentRowsWithDeferred(ctx context.Context, logID int64, parent model.RelayLog) ([]model.RelayLogAttachment, error) {
	now := time.Now()
	entries := deferredAttachmentEntriesForLog(logID, now)
	rows, err := relayLogAttachmentRowsForLog(ctx, logID)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return rows, nil
	}
	return mergeRelayLogAttachmentRows(rows, deferredAttachmentRows(entries, parent, now)), nil
}

func relayLogAttachmentVisibleRows(ctx context.Context, logID int64) ([]model.RelayLogAttachment, error) {
	now := time.Now()
	entries := deferredAttachmentEntriesForLog(logID, now)
	rows, err := relayLogAttachmentRowsForLog(ctx, logID)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return rows, nil
	}
	parent, found, err := relayLogAttachmentParent(ctx, logID)
	if err != nil {
		return nil, err
	}
	if !found {
		// 父日志已删/不存在：deferred 结果绝不外露，也不补建主行。
		return rows, nil
	}
	return mergeRelayLogAttachmentRows(rows, deferredAttachmentRows(entries, parent, now)), nil
}
