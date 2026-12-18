package op

import (
	"context"
	"errors"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"gorm.io/gorm"
)

// hlwyJobByID 读一个任务行。
func hlwyJobByID(ctx context.Context, jobID int64) (model.ModelAuditJob, error) {
	var job model.ModelAuditJob
	if jobID <= 0 {
		return job, errors.New("缺少任务 id")
	}
	if err := db.GetDB().WithContext(ctx).Where("id = ?", jobID).First(&job).Error; err != nil {
		return job, err
	}
	return job, nil
}

// hlwyJobKindOfID 读任务种类。读失败返回 error，而不是空串。
//
// 读不到就退回旧路径，等于让一次库抖动把真实任务的处理默默吞掉；取消/回收必须
// 能区分「读不到」与「不是 hlwy」，宁可不处理也不能误处理。
func hlwyJobKindOfID(ctx context.Context, jobID int64) (string, error) {
	job, err := hlwyJobByID(ctx, jobID)
	if err != nil {
		return "", err
	}
	return hlwyJobKind(job), nil
}

// hlwyReclaimExpiredResult 把一条租约过期的 hlwy 结果收敛成终态。
//
// 第一个返回值表示「这行是不是 hlwy」，第二个表示「有没有写到东西」。
//
// 与旧检测共享的原则：过期一律终止，**不自动重跑**。hlwy 还有两处额外约束：
//   - 不碰 attempt：这一轮并没有重新开始，改 attempt 会让“所有权代号”失真；
//   - 报告按已采到的证据重新收尾（execution=interrupted/canceled），而不是
//     把已经付过钱的样本抹掉。报告坏到不能解析时只标失败、保留原文，
//     绝不拿一份“修正过”的报告去覆盖它。
func hlwyReclaimExpiredResult(ctx context.Context, res model.ModelAuditResult, now time.Time) (bool, bool) {
	if res.JobID <= 0 {
		return false, false
	}
	kind, err := hlwyJobKindOfID(ctx, res.JobID)
	if err != nil {
		// 读不到任务行就不猜：本轮不动它，也不退回旧路径（旧路径会把一份
		// hlwy 报告当普通检测结果收尾），留给下一轮。
		return true, false
	}
	if kind != model.AuditKindHlwy {
		return false, false
	}
	touched := false
	err = db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked, err := hlwyLockJob(tx, res.JobID)
		if err != nil {
			return err
		}
		var cur model.ModelAuditResult
		if err := tx.Where("id = ?", res.ID).First(&cur).Error; err != nil {
			return err
		}
		// 拿到任务行锁之后再取时间：之前读到、可能已经过期很久的那个时间不能
		// 用来判「租约已到期」——否则会把刚续租成功的行误收成终态。
		at := time.Now()
		// 复查：期间它可能已经自己收尾、或续租成功了。
		if cur.Status != model.AuditResultRunning && cur.Status != hlwyPausing {
			return nil
		}
		if cur.NextRetryAt != nil && cur.NextRetryAt.After(at) {
			return nil
		}
		if locked.Status == hlwyPausing {
			rep, err := model.ParseHlwyReport(cur.Report)
			if err == nil && rep.Checkpoint != nil && rep.BaselineComparison.StopReason == "" &&
				rep.BaselineComparison.Counts.StartedSlots < rep.BaselineComparison.Counts.PlannedCalls {
				touched = true
				// Lease expiry, not wall-clock time spent offline, ends the active segment.
				end := at
				if cur.NextRetryAt != nil && cur.NextRetryAt.Before(end) {
					end = *cur.NextRetryAt
				}
				return hlwyParkLocked(tx, cur, locked.ID, rep, -1, end)
			}
		}
		execution := model.HlwyExecutionInterrupted
		stopReason := "interrupted"
		status := model.AuditResultFailed
		msg := "执行中断（进程退出或卡住）；已采到的样本保留，为避免重复计费不自动重跑"
		if locked.Status == model.AuditJobCanceled {
			execution = model.HlwyExecutionCanceled
			stopReason = "canceled"
			status = model.AuditResultSkipped
			msg = "已取消；已采到的样本保留，取消不重跑"
		}
		report := cur.Report
		// 判定与分数跟着报告走（与 HlwyFinish 同口径）：重算后的报告给了结论，
		// 列里却留 unknown/0，列表与详情就会互相打脸。报告坏到不能解析时保留
		// 原值——不拿一份「修正过」的结论覆盖它，也不凭猜测补一个。
		verdict, score := cur.Verdict, cur.Score
		if opts, oerr := model.ParseHlwyOptions(locked.OptionsJSON); oerr == nil {
			if rep, rerr := model.ParseHlwyReport(cur.Report); rerr == nil {
				// 报告里已经记下「本轮不可比」的原因时不得改写：回收只改变
				// 「怎么结束的」，不能让一批已经作废的证据重新变得可用。
				if !hlwyInvalidatesEvidence(rep.BaselineComparison.StopReason) {
					rep.BaselineComparison.StopReason = stopReason
				}
				rep.BaselineComparison.Execution = execution
				hlwyRefreshReport(&rep, opts)
				if enc, eerr := rep.Encode(); eerr == nil && rep.Validate() == nil {
					report = enc
					verdict, score = rep.Verdict, float64(rep.Score)
				}
			}
		}
		// UPDATE 必须带 attempt 与租约谓词：只查 status 的话，一个刚接管了这行
		// （attempt 已变、租约全新）的运行会被这条语句把它刚写的报告盖掉。
		upd := tx.Model(&model.ModelAuditResult{}).
			Where("id = ? AND status = ? AND attempt = ?", cur.ID, cur.Status, cur.Attempt).
			Where("next_retry_at IS NULL OR next_retry_at <= ?", at).
			Updates(map[string]any{
				"status":        status,
				"verdict":       verdict,
				"score":         score,
				"report":        report,
				"error_msg":     msg,
				"next_retry_at": nil,
				"finished_at":   at,
			})
		if upd.Error != nil {
			return upd.Error
		}
		touched = upd.RowsAffected > 0
		return nil
	})
	if err != nil {
		// 回收是清理路径：一条脏行不能把整个循环拖死，交给下一轮重试。
		touched = false
	}
	return true, touched
}

// hlwyCancelJob 取消一个 hlwy 任务。
//
// 顺序很关键：**先把任务标 canceled**，再去处理待跑的行。正在采样的线程在下一次
// 预留时会看到这个状态并停手；反过来先处理行、再标任务，中间的那一小段时间里
// 采样线程会多花一次钱。
//
// 已经在跑的那一行不动：它的钱可能已经花出去了，让它在下一格之前自己看到取消、
// 把已采到的证据收尾，才能得到一份 counts 自洽的报告。
func hlwyCancelJob(ctx context.Context, jobID int64, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	return db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		job, err := hlwyLockJob(tx, jobID)
		if err != nil {
			return err
		}
		if job.Status == model.AuditJobCanceled {
			return nil
		}
		// 已经跑完的任务再点取消不能改成 canceled：那会把一次真实的采样
		// 说成「用户主动放弃」，而它已经在报告里给出了结论。
		if job.Status != model.AuditJobQueued && job.Status != model.AuditJobRunning && job.Status != hlwyResumePending && job.Status != hlwyPaused && job.Status != hlwyPausing {
			return nil
		}
		if err := tx.Model(&model.ModelAuditJob{}).
			Where("id = ?", jobID).
			Updates(map[string]any{
				"status":   model.AuditJobCanceled,
				"ended_at": now,
			}).Error; err != nil {
			return err
		}
		var pending []model.ModelAuditResult
		if err := tx.Where("job_id = ? AND status IN ?", jobID, []string{model.AuditResultPending, hlwyPaused, hlwyPausing}).
			Order("id ASC").Find(&pending).Error; err != nil {
			return err
		}
		opts, optsErr := model.ParseHlwyOptions(job.OptionsJSON)
		for _, res := range pending {
			updates := map[string]any{
				"status":        model.AuditResultSkipped,
				"error_msg":     "已取消",
				"next_retry_at": nil,
				"finished_at":   now,
			}
			if optsErr == nil && res.Report != "" {
				if rep, err := model.ParseHlwyReport(res.Report); err == nil {
					rep.BaselineComparison.Execution = model.HlwyExecutionCanceled
					rep.BaselineComparison.StopReason = "canceled"
					hlwyRefreshReport(&rep, opts)
					if token, err := rep.Encode(); err == nil {
						updates["report"] = token
						updates["score"] = rep.Score
						updates["verdict"] = rep.Verdict
					}
				}
			} else if optsErr == nil {
				if report, ok := hlwyCanceledReport(res, opts); ok {
					updates["report"] = report
				}
			}
			if err := tx.Model(&model.ModelAuditResult{}).
				Where("id = ? AND status = ?", res.ID, res.Status).
				Updates(updates).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
