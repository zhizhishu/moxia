package op

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const creativeGenSQL = "COALESCE(NULLIF(generation, 0), 1) = ?"
const creativeOpenSQL = "NOT EXISTS (SELECT 1 FROM model_audit_creative_rounds c WHERE c.round_id = model_audit_creatives.round_id AND c.mode <> 'open')"

var creativeTerminalStates = []string{model.CreativeDone, model.CreativeInvalid, model.CreativeFailed, model.CreativeTimeout, model.CreativeCanceled}
var creativeRunnable = []string{model.CreativePending, model.CreativeRetryWait}

func creativeRows(tx *gorm.DB) *gorm.DB { return tx.Model(&model.ModelAuditCreative{}) }
func creativeDue(tx *gorm.DB, now time.Time) *gorm.DB {
	return creativeRows(tx).Where("status IN ? AND COALESCE(stop_requested, ?) = ? AND (next_retry_at IS NULL OR next_retry_at <= ?)", creativeRunnable, false, false, now).Where(creativeOpenSQL)
}

// Claim, dispatch, retry and control take the same round fence. Finish/defer are single-statement item CAS.
// The insert is also the first write in the transaction on SQLite (no row locks there).
func lockCreativeRound(tx *gorm.DB, round string) (*model.ModelAuditCreativeRound, error) {
	control := model.ModelAuditCreativeRound{RoundID: round, Mode: "open", Revision: 1}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&control).Error; err != nil {
		return nil, err
	}
	var row model.ModelAuditCreativeRound
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("round_id = ?", round).Take(&row).Error
	return &row, err
}

func creativeRoundOf(ctx context.Context, id int64) (string, error) {
	var item model.ModelAuditCreative
	err := db.GetDB().WithContext(ctx).Select("round_id").Where("id = ?", id).Take(&item).Error
	return item.RoundID, err
}

// A pending row has no execution clock before claim, while an earlier auto-retry
// is already spending its bounded retry window. Do not let later rows take the
// single lane and outlive that window; wait for the retry's backoff to elapse.
func creativeEarlierRetryBackoff(tx *gorm.DB, id int64, now time.Time) (bool, error) {
	var n int64
	err := creativeRows(tx).
		Where("id < ? AND status = ? AND next_retry_at IS NOT NULL AND next_retry_at > ? AND COALESCE(stop_requested, ?) = ?",
			id, model.CreativeRetryWait, now, false, false).
		Where(creativeOpenSQL).
		Count(&n).Error
	return n > 0, err
}

func ModelAuditCreativeClaimNext(ctx context.Context) (*model.ModelAuditCreative, error) {
	database := db.GetDB().WithContext(ctx)
	now := time.Now()
	var item model.ModelAuditCreative
	err := creativeDue(database, now).Omit("png_data", "raw", "content").Order("id ASC").Take(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if blocked, err := creativeEarlierRetryBackoff(database, item.ID, now); err != nil {
		return nil, err
	} else if blocked {
		return nil, nil
	}
	var claimed bool
	err = database.Transaction(func(tx *gorm.DB) error {
		r, e := lockCreativeRound(tx, item.RoundID)
		if e != nil || r.Mode != "open" {
			return e
		}
		deadline := now.Add(10 * time.Minute)
		res := creativeDue(tx, now).Where("id = ? AND "+creativeGenSQL, item.ID, item.EffectiveGeneration()).Updates(map[string]any{
			"status": model.CreativeRunning, "dispatch_phase": "claimed", "generation": item.EffectiveGeneration(), "wait_reason": nil,
			"attempt_deadline": gorm.Expr("COALESCE(attempt_deadline, ?)", deadline), "next_retry_at": nil,
		})
		if res.Error != nil {
			return res.Error
		}
		claimed = res.RowsAffected == 1
		if !claimed {
			return nil
		}
		item = model.ModelAuditCreative{ID: item.ID}
		return tx.Omit("png_data", "raw", "content").First(&item).Error
	})
	if err != nil || !claimed {
		return nil, err
	}
	return &item, nil
}

func creativeRunningGen(tx *gorm.DB, id int64, gen int) *gorm.DB {
	return creativeRows(tx).Where("id = ? AND "+creativeGenSQL+" AND status = ?", id, gen, model.CreativeRunning)
}

func ModelAuditCreativeMarkDispatched(ctx context.Context, id int64, generation int, now time.Time) (bool, error) {
	round, e := creativeRoundOf(ctx, id)
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	var sent bool
	e = creativeBudgetTransaction(ctx, now, func(tx *gorm.DB, charge func(int) error) error {
		r, e := lockCreativeRound(tx, round)
		if e != nil || r.Mode != "open" {
			return e
		}
		q := creativeRunningGen(tx, id, generation).Where("dispatch_phase = 'claimed' AND COALESCE(stop_requested, ?) = ?", false, false)
		var row model.ModelAuditCreative
		err := q.Session(&gorm.Session{}).Select("retry_count,attempt_deadline").Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.AttemptDeadline != nil && !now.Before(*row.AttemptDeadline) {
			errMsg := "超过本次世代的执行期限，未发出请求"
			if row.RetryCount > 0 {
				// A scheduled retry means an earlier attempt in this generation was sent.
				errMsg = "超过本次世代的执行期限；本次未发出请求（此前尝试已发出，可能已计费）"
			}
			return q.Updates(map[string]any{"status": model.CreativeTimeout, "dispatch_phase": nil, "finished_at": now, "wait_reason": "deadline_exceeded", "error": errMsg}).Error
		}
		if row.RetryCount > 0 {
			if err := charge(1); err != nil {
				reason := "budget_unavailable"
				if errors.Is(err, ErrCreativeBudget) {
					reason = "budget_exhausted"
				}
				return q.Updates(map[string]any{"status": model.CreativeFailed, "dispatch_phase": nil, "finished_at": now, "error": err.Error(), "wait_reason": reason}).Error
			}
		}
		res := q.Update("dispatch_phase", "dispatched")
		sent = res.RowsAffected == 1
		if res.Error != nil {
			return res.Error
		}
		if !sent {
			return ErrCreativeConflict
		}
		return nil
	})
	return e == nil && sent, e
}

func ModelAuditCreativeDeferSlot(ctx context.Context, id int64, generation int, nextAt time.Time) error {
	// Pause/cancel also transitions un-dispatched claims, so a late defer cannot undo either.
	return creativeRunningGen(db.GetDB().WithContext(ctx), id, generation).Where("dispatch_phase = 'claimed' AND COALESCE(stop_requested, ?) = ?", false, false).
		Updates(map[string]any{"status": gorm.Expr("CASE WHEN retry_count > 0 THEN 'retry_wait' ELSE 'pending' END"), "dispatch_phase": nil, "next_retry_at": nextAt, "wait_reason": "slot_busy"}).Error
}

type CreativeOutcome struct {
	EffectiveReasoningEffort               string
	ReasoningTokens                        *int
	Status, Format, Content, Raw, Error    string
	DurationMs                             int64
	InputTokens, OutputTokens              int
	FinishReason                           string
	ArtifactTruncated, RawStorageTruncated bool
	WaitReason                             string
}

func creativeEvidence(out CreativeOutcome) map[string]any {
	return map[string]any{"format": out.Format, "content": creativeTruncate(out.Content), "raw": creativeTruncate(out.Raw), "error": creativeTruncate(out.Error),
		"duration_ms": out.DurationMs, "input_tokens": out.InputTokens, "output_tokens": out.OutputTokens, "reasoning_tokens": out.ReasoningTokens,
		"effective_reasoning_effort": model.CreativeSafeString(out.EffectiveReasoningEffort), "finish_reason": model.CreativeSafeString(out.FinishReason),
		"artifact_truncated": out.ArtifactTruncated || len(out.Content) > model.CreativeMaxContentBytes, "raw_storage_truncated": out.RawStorageTruncated || len(out.Raw) > model.CreativeMaxContentBytes,
		"wait_reason": model.CreativeSafeString(out.WaitReason), "dispatch_phase": nil}
}

func ModelAuditCreativeScheduleRetry(ctx context.Context, id int64, generation, nextRetryCount int, nextAt time.Time, waitReason, lastErr string, out CreativeOutcome, now time.Time) error {
	round, e := creativeRoundOf(ctx, id)
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return nil
	}
	if e != nil {
		return e
	}
	return db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		r, e := lockCreativeRound(tx, round)
		if e != nil {
			return e
		}
		q := creativeRunningGen(tx, id, generation).Where("dispatch_phase = 'dispatched' AND retry_count = ?", nextRetryCount-1)
		var row model.ModelAuditCreative
		e = q.Session(&gorm.Session{}).Select("stop_requested,max_retries,attempt_deadline").Take(&row).Error
		if errors.Is(e, gorm.ErrRecordNotFound) {
			return nil
		}
		if e != nil {
			return e
		}
		v := creativeEvidence(out)
		v["error"] = creativeTruncate(lastErr)
		v["wait_reason"] = waitReason
		switch {
		case row.StopRequested || r.Mode == "stopped":
			v["status"] = model.CreativeCanceled
			v["finished_at"] = now
		case nextRetryCount < 1 || nextRetryCount > row.MaxRetries || nextRetryCount > 2 || row.AttemptDeadline != nil && !nextAt.Before(*row.AttemptDeadline):
			v["status"] = model.CreativeFailed
			v["finished_at"] = now
		default:
			v["status"] = model.CreativeRetryWait
			v["next_retry_at"] = nextAt
			v["retry_count"] = nextRetryCount
			if r.Mode == "paused" {
				v["status"] = model.CreativePaused
				v["paused_from"] = model.CreativeRetryWait
			}
		}
		return q.Updates(v).Error
	})
}

// Compatibility for pre-generation callers: they can only settle generation one.
func ModelAuditCreativeFinish(ctx context.Context, id int64, out CreativeOutcome, now time.Time) error {
	_, err := ModelAuditCreativeFinishGen(ctx, id, 1, out, now)
	return err
}

func ModelAuditCreativeFinishGen(ctx context.Context, id int64, generation int, out CreativeOutcome, now time.Time) (bool, error) {
	if !model.IsCreativeTerminalStatus(out.Status) {
		return false, ErrCreativeConflict
	}
	v := creativeEvidence(out)
	v["status"] = out.Status
	v["finished_at"] = now
	v["next_retry_at"] = nil
	if out.Status != model.CreativeDone && out.Status != model.CreativeInvalid {
		v["status"] = gorm.Expr("CASE WHEN stop_requested THEN ? ELSE ? END", model.CreativeCanceled, out.Status)
	}
	res := creativeRunningGen(db.GetDB().WithContext(ctx), id, generation).Updates(v)
	return res.RowsAffected == 1, res.Error
}

func ModelAuditCreativeReclaim(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	e := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []model.ModelAuditCreative
		if err := creativeRows(tx).Select("id,round_id,generation").Where("status = ?", model.CreativeRunning).Order("round_id,id").Find(&rows).Error; err != nil {
			return err
		}
		for _, row := range rows {
			control, e := lockCreativeRound(tx, row.RoundID)
			if e != nil {
				return e
			}
			var item model.ModelAuditCreative
			q := creativeRunningGen(tx, row.ID, row.EffectiveGeneration())
			e = q.Session(&gorm.Session{}).Select("dispatch_phase,stop_requested,retry_count").Take(&item).Error
			if errors.Is(e, gorm.ErrRecordNotFound) {
				continue
			}
			if e != nil {
				return e
			}
			ready := model.CreativePending
			if item.RetryCount > 0 {
				ready = model.CreativeRetryWait
			}
			v := map[string]any{"dispatch_phase": nil}
			switch {
			case item.DispatchPhase != "claimed":
				v["status"] = model.CreativeFailed
				v["error"] = "执行中断（服务重启），可能已经发过请求；为避免重复花钱不自动重发"
				v["finished_at"] = now
			case item.StopRequested || control.Mode == "stopped":
				v["status"] = model.CreativeCanceled
				v["finished_at"] = now
			case control.Mode == "paused":
				v["status"] = model.CreativePaused
				v["paused_from"] = ready
			default:
				v["status"] = ready
			}
			res := q.Updates(v)
			if res.Error != nil {
				return res.Error
			}
			n += res.RowsAffected
		}
		return nil
	})
	if e != nil {
		return 0, e
	}
	return n, nil
}

func ModelAuditCreativeNextDueTime(ctx context.Context) (*time.Time, error) {
	now := time.Now()
	query := func(futureOnly bool) (*time.Time, error) {
		var row model.ModelAuditCreative
		q := creativeRows(db.GetDB().WithContext(ctx)).Select("next_retry_at").
			Where("status IN ? AND next_retry_at IS NOT NULL AND COALESCE(stop_requested, ?) = ?", creativeRunnable, false, false)
		if futureOnly {
			q = q.Where("next_retry_at > ?", now)
		}
		err := q.Where(creativeOpenSQL).Order("next_retry_at ASC").Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return row.NextRetryAt, nil
	}
	// A due retry blocked behind an earlier retry's future backoff must not wake
	// the lane on its past timestamp. Prefer the next future instant; only when
	// none remains fall back to an already-due row so a boundary race still wakes
	// promptly instead of spinning.
	due, err := query(true)
	if err != nil || due != nil {
		return due, err
	}
	return query(false)
}

// ModelAuditCreativeStopPending fences a best-effort runtime notification to its generation.
func ModelAuditCreativeStopPending(ctx context.Context, id int64, generation int) (bool, error) {
	var n int64
	err := creativeRows(db.GetDB().WithContext(ctx)).Where("id = ? AND "+creativeGenSQL+" AND (stop_requested = ? OR status = ?)", id, generation, true, model.CreativeCanceled).Count(&n).Error
	return n != 0, err
}
