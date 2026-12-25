package op

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/logimage"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 异步归档附件归属（op 侧）。
//
// 附件依附正式分配的 logID + attempt + field + ordinal；后台 worker 成功写盘后
// 只更新附件行并写 relay_log_images 引用，不二次 RelayLogAdd、不反写已压缩正文、
// 不在父日志被删/失权/过期后补建主行。pending / omitted / unavailable 单列，
// saved 才进入可见区。

type relayLogAttachmentKey struct {
	logID   int64
	attempt int
	field   string
	ordinal int
}

const (
	relayLogAttachmentDeferredMax = 512
	relayLogAttachmentMaxAge      = 24 * time.Hour
)

var relayLogAttachmentDeferredTTL = 10 * time.Minute

type relayLogAttachmentDeferredEntry struct {
	row      model.RelayLogAttachment
	queuedAt time.Time
}

var (
	relayLogAttachmentDeferredMu      sync.Mutex
	relayLogAttachmentDeferred        = make(map[relayLogAttachmentKey]relayLogAttachmentDeferredEntry)
	relayLogAttachmentDeferredCount   atomic.Int64
	relayLogAttachmentDeferredReject  atomic.Uint64
	relayLogAttachmentDeferredEvict   atomic.Uint64
	relayLogAttachmentDeferredExpired atomic.Uint64
)

type RelayLogAttachmentDeferredStats struct {
	Size     int
	Rejected uint64
	Evicted  uint64
	Expired  uint64
}

func RelayLogAttachmentDeferredStatsSnapshot() RelayLogAttachmentDeferredStats {
	relayLogAttachmentDeferredMu.Lock()
	size := len(relayLogAttachmentDeferred)
	relayLogAttachmentDeferredMu.Unlock()
	return RelayLogAttachmentDeferredStats{
		Size:     size,
		Rejected: relayLogAttachmentDeferredReject.Load(),
		Evicted:  relayLogAttachmentDeferredEvict.Load(),
		Expired:  relayLogAttachmentDeferredExpired.Load(),
	}
}

func attachmentKeyOf(row model.RelayLogAttachment) relayLogAttachmentKey {
	return relayLogAttachmentKey{logID: row.LogID, attempt: row.Attempt, field: row.Field, ordinal: row.Ordinal}
}

func normalizeAttachmentRow(row model.RelayLogAttachment) model.RelayLogAttachment {
	if row.Time <= 0 {
		row.Time = time.Now().Unix()
	}
	row.UpdatedAt = time.Now().Unix()
	if row.Kind == "" {
		row.Kind = "image"
	}
	if row.State == "" {
		row.State = model.RelayLogAttachmentStatePending
	}
	return row
}

func relayLogAttachmentParentFromCache(logID int64) (model.RelayLog, bool) {
	if logID <= 0 {
		return model.RelayLog{}, false
	}
	relayLogCacheLock.Lock()
	defer relayLogCacheLock.Unlock()
	for i := range relayLogCache.n {
		row := relayLogCache.slot(i).row
		if row.ID == logID {
			return row, true
		}
	}
	return model.RelayLog{}, false
}

func relayLogAttachmentParent(ctx context.Context, logID int64) (model.RelayLog, bool, error) {
	if logID <= 0 {
		return model.RelayLog{}, false, nil
	}
	if row, ok := relayLogAttachmentParentFromCache(logID); ok {
		return row, true, nil
	}
	var row model.RelayLog
	err := db.GetReadDB().WithContext(ctx).Select("id", "user_id", "api_key_id", "time").
		Where("id = ?", logID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.RelayLog{}, false, nil
	}
	if err != nil {
		return model.RelayLog{}, false, err
	}
	return row, true, nil
}

func purgeDeferredAttachmentResultsLocked(now time.Time) {
	for k, e := range relayLogAttachmentDeferred {
		if now.Sub(e.queuedAt) <= relayLogAttachmentDeferredTTL {
			continue
		}
		delete(relayLogAttachmentDeferred, k)
		relayLogAttachmentDeferredCount.Add(-1)
		relayLogAttachmentDeferredExpired.Add(1)
	}
}

func evictOldestDeferredAttachmentLocked() bool {
	var oldestKey relayLogAttachmentKey
	var oldestTime time.Time
	found := false
	for k, e := range relayLogAttachmentDeferred {
		if !found || e.queuedAt.Before(oldestTime) {
			oldestKey, oldestTime, found = k, e.queuedAt, true
		}
	}
	if !found {
		return false
	}
	delete(relayLogAttachmentDeferred, oldestKey)
	relayLogAttachmentDeferredCount.Add(-1)
	relayLogAttachmentDeferredEvict.Add(1)
	return true
}

func deferAttachmentResult(row model.RelayLogAttachment) {
	now := time.Now()
	key := attachmentKeyOf(row)
	relayLogAttachmentDeferredMu.Lock()
	defer relayLogAttachmentDeferredMu.Unlock()
	purgeDeferredAttachmentResultsLocked(now)
	if _, ok := relayLogAttachmentDeferred[key]; !ok {
		for len(relayLogAttachmentDeferred) >= relayLogAttachmentDeferredMax {
			relayLogAttachmentDeferredReject.Add(1)
			if !evictOldestDeferredAttachmentLocked() {
				return
			}
		}
	}
	relayLogAttachmentDeferred[key] = relayLogAttachmentDeferredEntry{row: row, queuedAt: now}
	relayLogAttachmentDeferredCount.Store(int64(len(relayLogAttachmentDeferred)))
}

func takeDeferredAttachmentResults(logIDs map[int64]bool) []model.RelayLogAttachment {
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
	var out []model.RelayLogAttachment
	for k, e := range relayLogAttachmentDeferred {
		if logIDs[k.logID] {
			out = append(out, e.row)
			delete(relayLogAttachmentDeferred, k)
		}
	}
	relayLogAttachmentDeferredCount.Store(int64(len(relayLogAttachmentDeferred)))
	return out
}

func relayLogAttachmentTableReady(tx *gorm.DB) bool {
	return tx != nil && tx.Migrator().HasTable(&model.RelayLogAttachment{})
}

func relayLogBatchNeedsAttachmentProjection(logs []model.RelayLog) bool {
	for i := range logs {
		if len(logs[i].PendingAttachments) > 0 {
			return true
		}
	}
	if relayLogAttachmentDeferredCount.Load() == 0 {
		return false
	}
	p := ArchivePolicySnapshot()
	return p != nil && p.Enabled
}

var relayLogAttachmentKeyColumns = []clause.Column{
	{Name: "log_id"}, {Name: "attempt"}, {Name: "field"}, {Name: "ordinal"},
}

func relayLogAttachmentUpdateExistingTx(tx *gorm.DB, existing, row model.RelayLogAttachment) error {
	if existing.State == model.RelayLogAttachmentStateSaved && row.State != model.RelayLogAttachmentStateSaved {
		return nil
	}
	return tx.Model(&model.RelayLogAttachment{}).
		Where("id = ?", existing.ID).
		Where("state <> ? OR ? = ?", model.RelayLogAttachmentStateSaved, row.State, model.RelayLogAttachmentStateSaved).
		Updates(map[string]any{
			"state":            row.State,
			"reason":           row.Reason,
			"kind":             row.Kind,
			"hash":             row.Hash,
			"mime":             row.Mime,
			"size":             row.Size,
			"updated_at":       row.UpdatedAt,
			"owner_user_id":    row.OwnerUserID,
			"owner_api_key_id": row.OwnerAPIKeyID,
			"auth_generation":  row.AuthGeneration,
		}).Error
}

// relayLogAttachmentUpsertTx 幂等写：saved 不被后来的 pending/unavailable 覆盖；
// allowCreate=false 时只更新已存在行。插入用 ON CONFLICT DO NOTHING（MySQL 为
// ON DUPLICATE KEY UPDATE id=id）而不是先撞唯一约束再同事务重查：PostgreSQL 在唯一冲突后整个事务已中止。
func relayLogAttachmentUpsertTx(tx *gorm.DB, row model.RelayLogAttachment, allowCreate bool) error {
	row = normalizeAttachmentRow(row)
	var existing model.RelayLogAttachment
	err := tx.Where("log_id = ? AND attempt = ? AND field = ? AND ordinal = ?",
		row.LogID, row.Attempt, row.Field, row.Ordinal).Take(&existing).Error
	if err == nil {
		return relayLogAttachmentUpdateExistingTx(tx, existing, row)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if !allowCreate {
		return nil
	}
	if err := tx.Clauses(clause.OnConflict{Columns: relayLogAttachmentKeyColumns, DoNothing: true}).Create(&row).Error; err != nil {
		return err
	}
	var stored model.RelayLogAttachment
	err = tx.Where("log_id = ? AND attempt = ? AND field = ? AND ordinal = ?",
		row.LogID, row.Attempt, row.Field, row.Ordinal).Take(&stored).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if stored.ID == row.ID {
		return nil
	}
	return relayLogAttachmentUpdateExistingTx(tx, stored, row)
}

func relayLogAttachmentInsertImageRefTx(tx *gorm.DB, row model.RelayLogAttachment) error {
	if row.State != model.RelayLogAttachmentStateSaved || !logimage.ValidHash(row.Hash) {
		return nil
	}
	if tx.Migrator().HasTable(&model.RelayLogImage{}) {
		var existing model.RelayLogImage
		err := tx.Where("log_id = ? AND hash = ?", row.LogID, row.Hash).Take(&existing).Error
		if err == nil {
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	return tx.Create(&model.RelayLogImage{LogID: row.LogID, Hash: row.Hash, Time: row.Time}).Error
}

func relayLogAttachmentApplyChecks(row *model.RelayLogAttachment, parent model.RelayLog, now time.Time) (allowCreate bool) {
	expired := row.Time > 0 && now.Sub(time.Unix(row.Time, 0)) > relayLogAttachmentMaxAge
	if expired {
		row.State = model.RelayLogAttachmentStateUnavailable
		row.Reason = "expired"
	}
	ownerMatch := parent.UserID == row.OwnerUserID && parent.APIKeyID == row.OwnerAPIKeyID
	if !ownerMatch {
		row.State = model.RelayLogAttachmentStateUnavailable
		row.Reason = "owner_mismatch"
	} else if !expired {
		p := ArchivePolicySnapshot()
		if p == nil || !p.Enabled || (row.AuthGeneration != 0 && p.Generation != row.AuthGeneration) {
			row.State = model.RelayLogAttachmentStateUnavailable
			row.Reason = "policy_changed"
		}
	}
	return !expired && ownerMatch
}

// relayLogAttachmentInsertInitialTx 在日志行落库的同一投影阶段写入 pending/omitted
// 描述行（OnConflict DoNothing，绝不覆盖 worker 已经写入的 saved）。失败由调用方
// 仅告警：附件元数据失败不能丢主日志。
func relayLogAttachmentInsertInitialTx(tx *gorm.DB, logs []model.RelayLog) error {
	if tx == nil || len(logs) == 0 || !relayLogBatchNeedsAttachmentProjection(logs) {
		return nil
	}
	if !relayLogAttachmentTableReady(tx) {
		return nil
	}
	parents := make(map[int64]model.RelayLog, len(logs))
	logIDs := make(map[int64]bool, len(logs))
	var rows []model.RelayLogAttachment
	for _, l := range logs {
		if l.ID <= 0 {
			continue
		}
		parents[l.ID] = l
		logIDs[l.ID] = true
		for _, a := range l.PendingAttachments {
			a.LogID = l.ID
			if a.Time <= 0 {
				a.Time = l.Time
			}
			a = normalizeAttachmentRow(a)
			if a.Field == "" {
				continue
			}
			rows = append(rows, a)
		}
	}
	if len(rows) > 0 {
		if err := tx.Clauses(clause.OnConflict{
			Columns:   relayLogAttachmentKeyColumns,
			DoNothing: true,
		}).CreateInBatches(&rows, 100).Error; err != nil {
			return err
		}
	}
	now := time.Now()
	for _, deferred := range takeDeferredAttachmentResults(logIDs) {
		parent, ok := parents[deferred.LogID]
		if !ok {
			// Parent no longer exists in this batch: never create an orphan attachment row.
			continue
		}
		allowCreate := relayLogAttachmentApplyChecks(&deferred, parent, now)
		if err := relayLogAttachmentUpsertTx(tx, deferred, allowCreate); err != nil {
			return err
		}
		if err := relayLogAttachmentInsertImageRefTx(tx, deferred); err != nil {
			return err
		}
	}
	return nil
}

// RecordArchiveAttachmentResult 由后台附件 worker 完成后调用（不阻塞 relay）。
// 父日志不存在/已删/失权/授权代次变化时只记 unavailable 或延后，绝不补建主行。
func RecordArchiveAttachmentResult(ctx context.Context, row model.RelayLogAttachment) error {
	if row.LogID <= 0 || row.Field == "" {
		return nil
	}
	if row.State == "" {
		row.State = model.RelayLogAttachmentStateUnavailable
	}
	if row.State == model.RelayLogAttachmentStateSaved && !logimage.ValidHash(row.Hash) {
		row.State = model.RelayLogAttachmentStateUnavailable
		row.Reason = "invalid_hash"
	}
	row = normalizeAttachmentRow(row)
	expired := row.Time > 0 && time.Since(time.Unix(row.Time, 0)) > relayLogAttachmentMaxAge
	if expired {
		row.State = model.RelayLogAttachmentStateUnavailable
		row.Reason = "expired"
	}
	_, found, err := relayLogAttachmentParent(ctx, row.LogID)
	if err != nil {
		return err
	}
	if !found {
		if expired {
			return nil
		}
		// The main log may not have flushed yet; keep the result bounded and let the
		// flush merge it. A deleted/never-persisted parent never gets a main row.
		deferAttachmentResult(row)
		return nil
	}
	return db.WriteTx(ctx, func(tx *gorm.DB) error {
		if !relayLogAttachmentTableReady(tx) {
			return nil
		}
		// Recheck under the write transaction: the parent may have been deleted or
		// the policy switched off between the read above and this write. Lock the
		// parent row where the dialect supports it, sharing the delete path's lock.
		locked, inCache := relayLogAttachmentParentFromCache(row.LogID)
		if !inCache {
			q := tx.Select("id", "user_id", "api_key_id", "time").Where("id = ?", row.LogID)
			if !db.IsSQLite(tx) {
				q = q.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			if err := q.Take(&locked).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
		}
		allowCreate := relayLogAttachmentApplyChecks(&row, locked, time.Now())
		if err := relayLogAttachmentUpsertTx(tx, row, allowCreate); err != nil {
			return err
		}
		if row.State == model.RelayLogAttachmentStateSaved {
			return relayLogAttachmentInsertImageRefTx(tx, row)
		}
		return nil
	})
}

func relayLogAttachmentDeleteByLogIDs(tx *gorm.DB, logIDs []int64) error {
	if tx == nil || len(logIDs) == 0 || !relayLogAttachmentTableReady(tx) {
		return nil
	}
	return tx.Where("log_id IN ?", logIDs).Delete(&model.RelayLogAttachment{}).Error
}

func relayLogAttachmentRowsForLog(ctx context.Context, logID int64) ([]model.RelayLogAttachment, error) {
	conn := db.GetReadDB()
	if conn == nil || !relayLogAttachmentTableReady(conn) {
		return nil, nil
	}
	var rows []model.RelayLogAttachment
	if err := conn.WithContext(ctx).Where("log_id = ?", logID).
		Order("field ASC, ordinal ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func relayLogAttachmentViewOfRows(rows []model.RelayLogAttachment) model.RelayLogAttachmentView {
	var view model.RelayLogAttachmentView
	for _, row := range rows {
		switch row.State {
		case model.RelayLogAttachmentStateSaved:
			view.Saved = append(view.Saved, row)
		case model.RelayLogAttachmentStatePending:
			view.Pending = append(view.Pending, row)
		case model.RelayLogAttachmentStateOmitted:
			view.Omitted = append(view.Omitted, row)
		default:
			view.Unavailable = append(view.Unavailable, row)
		}
	}
	return view
}

func loadRelayLogDetailAttachments(ctx context.Context, logID int64) (model.RelayLogAttachmentView, error) {
	rows, err := relayLogAttachmentRowsForLog(ctx, logID)
	if err != nil {
		return model.RelayLogAttachmentView{}, err
	}
	return relayLogAttachmentViewOfRows(rows), nil
}

func init() {
	model.RelayLogDetailAttachmentsLoader = loadRelayLogDetailAttachments
}

// RelayLogAttachmentList 返回一条可见日志的附件分组；父日志不存在或 scope 不匹配
// 时返回空（saved 才可见；pending/omitted/unavailable 单列）。
func RelayLogAttachmentList(ctx context.Context, logID int64, scope *model.RelayLogScope) (model.RelayLogAttachmentView, error) {
	var view model.RelayLogAttachmentView
	parent, found, err := relayLogAttachmentParent(ctx, logID)
	if err != nil || !found {
		return view, err
	}
	if !relayLogMatchScope(parent, scope) {
		return view, nil
	}
	rows, err := relayLogAttachmentRowsForLog(ctx, logID)
	if err != nil {
		return view, err
	}
	return relayLogAttachmentViewOfRows(rows), nil
}

// RelayLogSavedAttachments 只返回 saved 附件（可见原图）。父日志不可见时为空。
func RelayLogSavedAttachments(ctx context.Context, logID int64, scope *model.RelayLogScope) ([]model.RelayLogAttachment, error) {
	view, err := RelayLogAttachmentList(ctx, logID, scope)
	if err != nil {
		return nil, err
	}
	return view.Saved, nil
}
