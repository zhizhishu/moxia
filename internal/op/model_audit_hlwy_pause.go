package op

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

const (
	hlwyPaused        = "paused"
	hlwyPausing       = "pausing"
	hlwyResumePending = "pending"
)

var ErrHlwyControlConflict = errors.New("当前状态不能执行此操作")

type hlwyListSummary struct {
	*HlwyJobSummary
	UpstreamModel    string `json:"upstream_model,omitempty"`
	ChosenBaselineID string `json:"chosen_baseline_id,omitempty"`
}

func hlwyListSummaryOf(raw string) *hlwyListSummary {
	base := HlwyJobSummaryOf(raw)
	if base == nil {
		return nil
	}
	rep, err := model.ParseHlwyReport(raw)
	if err != nil {
		return nil
	}
	return &hlwyListSummary{base, rep.UpstreamModel, rep.BaselineComparison.ChosenBaselineID}
}

// A job contains exactly one hlwy result. Lock job first, the same ordering as reserve/settle.
func HlwyControl(ctx context.Context, id int64, resume bool) (string, error) {
	var next string
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		job, err := hlwyLockJob(tx, id)
		if err != nil {
			return err
		}
		if job.Kind != model.AuditKindHlwy {
			return ErrHlwyControlConflict
		}
		var row model.ModelAuditResult
		if err := tx.Where("job_id = ?", id).Take(&row).Error; err != nil {
			return err
		}
		setRow := func(status string) error {
			return tx.Model(&row).Update("status", status).Error
		}
		if resume {
			if job.Status != hlwyPaused || row.Status != hlwyPaused {
				return ErrHlwyControlConflict
			}
			if row.Attempt > 0 {
				rep, err := model.ParseHlwyReport(row.Report)
				if err != nil || rep.Checkpoint == nil || rep.Checkpoint.Failures >= 3 || rep.BaselineComparison.Execution != model.HlwyExecutionSampling {
					return ErrHlwyControlConflict
				}
			}
			next = hlwyResumePending
			if err := tx.Model(&row).Updates(map[string]any{"status": model.AuditResultPending, "next_retry_at": nil}).Error; err != nil {
				return err
			}
		} else {
			switch job.Status {
			case hlwyPaused, hlwyPausing:
				next = job.Status
				return nil
			case model.AuditJobQueued, model.AuditJobRunning, hlwyResumePending:
			default:
				return ErrHlwyControlConflict
			}
			switch row.Status {
			case model.AuditResultPending:
				next = hlwyPaused
				if err := setRow(hlwyPaused); err != nil {
					return err
				}
			case model.AuditResultRunning:
				rep, err := model.ParseHlwyReport(row.Report)
				if err != nil {
					return ErrHlwyControlConflict
				}
				c := rep.BaselineComparison.Counts
				prior := 0
				if rep.Checkpoint != nil {
					prior = rep.Checkpoint.UnresolvedAtClaim
				}
				next = hlwyPausing
				// At a boundary, fence a racing reserve with its existing running-status
				// CAS. If a slot is in flight, leave it running until the owner settles.
				if c.Unresolved <= prior && c.StartedSlots < c.PlannedCalls && rep.BaselineComparison.StopReason == "" {
					if err := setRow(hlwyPausing); err != nil {
						return err
					}
				}
			default:
				return ErrHlwyControlConflict
			}
		}
		return tx.Model(&model.ModelAuditJob{}).Where("id = ?", job.ID).Update("status", next).Error
	})
	return next, err
}

// Called by the current owner before reserve, and after a reserve CAS loses to pause.
func HlwyParkAtBoundary(ctx context.Context, claim HlwyClaim, failures int, finishing bool) (bool, error) {
	var j model.ModelAuditJob
	if err := db.GetDB().WithContext(ctx).Select("status").First(&j, claim.JobID).Error; err != nil {
		return false, err
	}
	if j.Status != hlwyPausing {
		return false, nil
	}
	parked := false
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		job, err := hlwyLockJob(tx, claim.JobID)
		if err != nil || job.Status != hlwyPausing {
			return err
		}
		var row model.ModelAuditResult
		if err := tx.First(&row, claim.ResultID).Error; err != nil {
			return err
		}
		if row.Attempt != claim.Attempt || row.Report != claim.Token ||
			(row.Status != model.AuditResultRunning && row.Status != hlwyPausing) ||
			row.NextRetryAt == nil || !row.NextRetryAt.After(time.Now()) {
			return ErrHlwyOwnershipLost
		}
		rep, err := model.ParseHlwyReport(row.Report)
		if err != nil {
			return err
		}
		if finishing || rep.BaselineComparison.Counts.StartedSlots >= rep.BaselineComparison.Counts.PlannedCalls {
			if row.Status == hlwyPausing {
				return tx.Model(&row).Update("status", model.AuditResultRunning).Error
			}
			return nil
		}
		parked = true
		return hlwyParkLocked(tx, row, job.ID, rep, failures, time.Now())
	})
	return parked && err == nil, err
}

func hlwyParkLocked(tx *gorm.DB, row model.ModelAuditResult, jobID int64, rep model.HlwyAuditReport, failures int, at time.Time) error {
	cp := rep.Checkpoint
	if cp == nil {
		cp = &model.HlwyCheckpoint{}
		rep.Checkpoint = cp
	}
	if cp.StartedMS > 0 && at.UnixMilli() > cp.StartedMS {
		cp.ElapsedMS += at.UnixMilli() - cp.StartedMS
	}
	cp.StartedMS = 0
	if failures >= 0 {
		cp.Failures = failures
	} else if delta := rep.BaselineComparison.Counts.Failed - cp.FailedAtClaim; delta > 0 {
		// A dead owner cannot certify the order of failures; never reset its stop guard.
		cp.Failures += delta
	}
	token, err := rep.Encode()
	if err != nil {
		return err
	}
	if err := tx.Model(&row).Updates(map[string]any{"status": hlwyPaused, "report": token,
		"duration_ms": cp.ElapsedMS, "next_retry_at": nil}).Error; err != nil {
		return err
	}
	return tx.Model(&model.ModelAuditJob{}).Where("id = ?", jobID).Update("status", hlwyPaused).Error
}

func hlwyResumeReport(old model.ModelAuditResult, fresh model.HlwyAuditReport, opts model.HlwyOptions) (model.HlwyAuditReport, error) {
	rep, err := model.ParseHlwyReport(old.Report)
	if err != nil {
		return rep, err
	}
	bc := rep.BaselineComparison
	cp := rep.Checkpoint
	if cp == nil || cp.StartedMS != 0 || cp.ElapsedMS < 0 || cp.ElapsedMS > int64(HlwyMaxRunTimeoutSeconds+60)*1000 || cp.Failures < 0 ||
		cp.Failures >= 3 || bc.Execution != model.HlwyExecutionSampling ||
		rep.RequestedModel != fresh.RequestedModel || rep.UpstreamModel != fresh.UpstreamModel ||
		bc.Counts.PlannedCalls != opts.Samples || bc.ChosenBaselineID != opts.BaselineID ||
		!hlwySameSnapshot(bc.Conditions, fresh.BaselineComparison.Conditions) ||
		!hlwySameSnapshot(bc.BaselineSnapshots, fresh.BaselineComparison.BaselineSnapshots) {
		return rep, ErrHlwyControlConflict
	}
	return rep, nil
}

// Job progress for hlwy must serialize with control, not resurrect a paused job
// from an earlier count. The single result is authoritative for this kind.
func hlwyJobProgress(ctx context.Context, id int64) {
	_ = db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		job, err := hlwyLockJob(tx, id)
		if err != nil || job.Status == model.AuditJobCanceled {
			return err
		}
		var row model.ModelAuditResult
		if err := tx.Select("id", "status").Where("job_id = ?", id).Take(&row).Error; err != nil {
			return err
		}
		switch row.Status {
		case model.AuditResultRunning:
			if job.Status != hlwyPausing && job.Status != hlwyPaused {
				return tx.Model(&model.ModelAuditJob{}).Where("id = ?", job.ID).Update("status", model.AuditJobRunning).Error
			}
		case model.AuditResultDone, model.AuditResultFailed, model.AuditResultSkipped:
			return tx.Model(&model.ModelAuditJob{}).Where("id = ?", job.ID).Updates(map[string]any{"status": model.AuditJobDone, "total": 1, "finished": 1, "ended_at": time.Now()}).Error
		}
		return nil
	})
}

func HlwyStopWaiting(jobID int64) bool {
	if jobID <= 0 {
		return false
	}
	var job model.ModelAuditJob
	return db.GetDB().Select("status").First(&job, jobID).Error != nil ||
		job.Status == model.AuditJobCanceled || job.Status == hlwyPausing || job.Status == hlwyPaused
}

func ModelAuditJobProgress(ctx context.Context, jobID int64) {
	if kind, err := hlwyJobKindOfID(ctx, jobID); err != nil {
		return
	} else if kind == model.AuditKindHlwy {
		hlwyJobProgress(ctx, jobID)
		return
	}
	auditOrdinaryProgress(ctx, jobID)
}

func hlwySameSnapshot(a, b any) bool {
	x, err := json.Marshal(a)
	if err != nil {
		return false
	}
	y, err := json.Marshal(b)
	return err == nil && bytes.Equal(x, y)
}

// A resumed job that cannot start must retain its paid-for ledger, including on
// preflight failure. A stale worker may not touch a newer claim.
func HlwyFailPendingSegment(ctx context.Context, row *model.ModelAuditResult, msg string) error {
	if row.Attempt == 0 && row.Report == "" {
		return HlwyFailWithoutRun(ctx, row.ID, msg, time.Now())
	}
	return db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		job, err := hlwyLockJob(tx, row.JobID)
		if err != nil {
			return err
		}
		if job.Status != hlwyResumePending {
			return nil
		}
		up := tx.Model(&model.ModelAuditResult{}).Where("id = ? AND status = ? AND attempt = ?", row.ID, model.AuditResultPending, row.Attempt).
			Updates(map[string]any{"status": hlwyPaused, "error_msg": msg, "next_retry_at": nil})
		if up.Error != nil || up.RowsAffected != 1 {
			return up.Error
		}
		return tx.Model(&model.ModelAuditJob{}).Where("id = ?", row.JobID).Update("status", hlwyPaused).Error
	})
}
