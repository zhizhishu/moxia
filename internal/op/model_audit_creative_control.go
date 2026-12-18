package op

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

var ErrCreativeConflict = errors.New("状态或世代已变化，请刷新后重试")
var creativeFailedStates = []string{model.CreativeFailed, model.CreativeTimeout, model.CreativeInvalid}

type CreativeControlResult struct {
	Changed         int64 `json:"changed"`
	SettlingRunning int64 `json:"settling_running"`
}
type CreativeGuard struct {
	ExpectedRevision *int `json:"expected_revision,omitempty"`
	Generation       *int `json:"generation,omitempty"`
}

func creativeReset() map[string]any {
	return map[string]any{"generation": gorm.Expr("COALESCE(NULLIF(generation,0),1) + 1"), "status": model.CreativePending,
		"stop_requested": false, "retry_count": 0, "next_retry_at": nil, "wait_reason": nil, "finish_reason": nil, "attempt_deadline": nil,
		"dispatch_phase": nil, "finished_at": nil, "paused_from": nil, "error": "", "raw": "", "content": "", "format": "", "png_size": 0, "png_data": nil,
		"artifact_truncated": false, "raw_storage_truncated": false, "input_tokens": 0, "output_tokens": 0, "duration_ms": 0,
		"reasoning_tokens": nil, "effective_reasoning_effort": nil}
}

func updateCreativeMode(tx *gorm.DB, r *model.ModelAuditCreativeRound, mode string) error {
	res := tx.Model(r).Where("revision = ?", r.Revision).Updates(map[string]any{"mode": mode, "revision": gorm.Expr("revision + 1")})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrCreativeConflict
	}
	return nil
}

func ModelAuditCreativeControl(ctx context.Context, round string, id int64, action string, guard CreativeGuard, now time.Time) (CreativeControlResult, error) {
	var result CreativeControlResult
	if id != 0 {
		var e error
		round, e = creativeRoundOf(ctx, id)
		if e != nil {
			return result, e
		}
	}
	err := creativeBudgetTransaction(ctx, now, func(tx *gorm.DB, charge func(int) error) error {
		r, e := lockCreativeRound(tx, round)
		if e != nil {
			return e
		}
		if guard.ExpectedRevision != nil && *guard.ExpectedRevision != r.Revision {
			return ErrCreativeConflict
		}
		group := func() *gorm.DB { return creativeRows(tx).Where("round_id = ?", round) }
		var count int64
		if e := group().Count(&count).Error; e != nil {
			return e
		}
		if count == 0 {
			return gorm.ErrRecordNotFound
		}
		apply := func(q *gorm.DB, v map[string]any) error {
			res := q.Updates(v)
			result.Changed += res.RowsAffected
			return res.Error
		}
		if id != 0 {
			var item model.ModelAuditCreative
			if e := group().Select("id,status,generation,dispatch_phase,stop_requested").Where("id = ?", id).Take(&item).Error; e != nil {
				return e
			}
			gen := item.EffectiveGeneration()
			if guard.Generation != nil && *guard.Generation != gen {
				return ErrCreativeConflict
			}
			q := group().Where("id = ? AND "+creativeGenSQL+" AND status = ?", id, gen, item.Status)
			switch action {
			case "cancel":
				if !model.IsCreativeActiveStatus(item.Status) {
					return ErrCreativeConflict
				}
				values := map[string]any{"stop_requested": true}
				if item.Status == model.CreativeRunning && item.DispatchPhase != "claimed" {
					result.SettlingRunning = 1
					if item.StopRequested {
						return nil
					}
				} else {
					values["status"] = model.CreativeCanceled
					values["dispatch_phase"] = nil
					values["finished_at"] = now
					values["next_retry_at"] = nil
				}
				if e := apply(q, values); e != nil {
					return e
				}
			case "retry":
				if item.Status == model.CreativeDone || !model.IsCreativeTerminalStatus(item.Status) || r.Mode == "paused" {
					return ErrCreativeConflict
				}
				if e := charge(1); e != nil {
					return e
				}
				if e := apply(q, creativeReset()); e != nil {
					return e
				}
			default:
				return ErrCreativeConflict
			}
			if result.Changed != 1 {
				return ErrCreativeConflict
			}
			mode := r.Mode
			if action == "retry" {
				mode = "open"
			}
			return updateCreativeMode(tx, r, mode)
		}
		switch action {
		case "pause":
			if r.Mode == "stopped" {
				return ErrCreativeConflict
			}
			if r.Mode != "paused" {
				// A claimed-but-unsent item cannot settle naturally after the dispatch gate closes.
				if e := apply(group().Where("status IN ? OR (status = ? AND dispatch_phase = 'claimed')", creativeRunnable, model.CreativeRunning),
					map[string]any{"paused_from": gorm.Expr("CASE WHEN status = 'retry_wait' OR (status = 'running' AND retry_count > 0) THEN 'retry_wait' ELSE 'pending' END"), "status": model.CreativePaused, "dispatch_phase": nil}); e != nil {
					return e
				}
				if e := updateCreativeMode(tx, r, "paused"); e != nil {
					return e
				}
			}
			return group().Where("status = ?", model.CreativeRunning).Count(&result.SettlingRunning).Error
		case "resume":
			if r.Mode == "stopped" {
				return ErrCreativeConflict
			}
			if r.Mode == "open" {
				return nil
			}
			// Two constant updates avoid MySQL's left-to-right SET evaluation reading a cleared paused_from.
			if e := apply(group().Where("status = ? AND paused_from = ?", model.CreativePaused, model.CreativeRetryWait), map[string]any{"status": model.CreativeRetryWait, "paused_from": nil}); e != nil {
				return e
			}
			if e := apply(group().Where("status = ?", model.CreativePaused), map[string]any{"status": model.CreativePending, "paused_from": nil}); e != nil {
				return e
			}
			return updateCreativeMode(tx, r, "open")
		case "cancel":
			if e := apply(group().Where("status IN ? OR (status = ? AND dispatch_phase = 'claimed')", []string{model.CreativePending, model.CreativePaused, model.CreativeRetryWait}, model.CreativeRunning),
				map[string]any{"status": model.CreativeCanceled, "stop_requested": true, "finished_at": now, "dispatch_phase": nil, "next_retry_at": nil}); e != nil {
				return e
			}
			if e := apply(group().Where("status = ? AND COALESCE(stop_requested, ?) = ?", model.CreativeRunning, false, false), map[string]any{"stop_requested": true}); e != nil {
				return e
			}
			if e := group().Where("status = ?", model.CreativeRunning).Count(&result.SettlingRunning).Error; e != nil {
				return e
			}
			if r.Mode == "stopped" {
				return nil
			}
			return updateCreativeMode(tx, r, "stopped")
		case "retry-failed":
			if r.Mode == "paused" {
				return ErrCreativeConflict
			}
			if e := group().Where("status IN ?", creativeFailedStates).Count(&count).Error; e != nil {
				return e
			}
			if count == 0 {
				return ErrCreativeConflict
			}
			if e := charge(int(count)); e != nil {
				return e
			}
			if e := apply(group().Where("status IN ?", creativeFailedStates), creativeReset()); e != nil {
				return e
			}
			if result.Changed != count {
				return ErrCreativeConflict
			}
			return updateCreativeMode(tx, r, "open")
		default:
			return ErrCreativeConflict
		}
	})
	if err != nil {
		return CreativeControlResult{}, err
	}
	return result, nil
}
