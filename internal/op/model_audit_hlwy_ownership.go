package op

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"github.com/zhizhishu/octopus/internal/modelverify/numberdist"
	"gorm.io/gorm"
)

// HlwyClaimInput 是领取一次执行权所需的外部信息（全部来自 worker 的本地判断）。
type HlwyClaimInput struct {
	ResultID int64
	// UpstreamModel 是本轮实际发往上游的型号（有映射时与请求名不同）。
	UpstreamModel string
	// Conditions 是起始条件快照：此刻还没观测过任何东西，只有我们自己决定的标记。
	Conditions numberdist.Conditions
}

// HlwyClaim 是一次所有权领取的结果。
//
// Attempt 是所有权代号：此后每一次写都必须带 attempt==Attempt 且租约未过期，
// 于是「过期租约被回收、原运行又醒来」的那次写入会被库拒绝。
type HlwyClaim struct {
	ResultID int64
	JobID    int64
	Attempt  int
	Options  model.HlwyOptions
	// Conditions 是本轮写进初始报告的那份条件快照：运行期的合并基线必须是库里
	// 那一份，不能在这里另造一份空条件。
	Conditions numberdist.Conditions
	// LeaseUntil 本次租约的到期时间；续租只会把它往后推。
	LeaseUntil time.Time
	// StartedAt 领取时刻，用于算耗时。
	StartedAt time.Time
	// Token 是最近一次成功落库的报告字符串，所有运行期写都以它做 CAS。
	Token string
	// SelfCompare 表示主对照基准就是本结果自己采出来的那份样本。
	SelfCompare bool
}

// HlwyClaimResult 领取一条 hlwy 结果的执行权。
//
// 顺序不可调换：**先**锁任务行（把取消、预留、落定、收尾串行化），再读任务状态
// （已取消就不领），再抢结果行（只认 pending），最后一次写入 running + 初始报告。
// 报告与 running 在同一个事务里落地，于是「正在跑」和「有一份能读的采样账」永远
// 同时存在——崩溃后回收读到的是一个自洽的快照，而不是一个空的 report 列。
func HlwyClaimResult(ctx context.Context, in HlwyClaimInput, now time.Time) (HlwyClaim, error) {
	if in.ResultID <= 0 {
		return HlwyClaim{}, errors.New("缺少检测结果 id")
	}
	if now.IsZero() {
		now = time.Now()
	}
	// 先不加锁读一次，只为拿冻结选项与「是不是自比」：这两件事决定初始报告的内容，
	// 而选项在入队后不可变。真正的判定仍然在事务里重做。
	res, job, err := hlwyResultAndJob(ctx, in.ResultID)
	if err != nil {
		return HlwyClaim{}, err
	}
	opts, err := model.ParseHlwyOptions(job.OptionsJSON)
	if err != nil {
		return HlwyClaim{}, fmt.Errorf("任务 #%d 的选项不可用: %w", job.ID, err)
	}
	selfCompare := hlwyLocalSourceResultID(ctx, opts.BaselineID) == in.ResultID

	conditions := in.Conditions
	if err := model.ValidateHlwyConditions(conditions); err != nil {
		conditions = HlwyUnknownConditions(conditions.Protocol)
	}
	if err := model.ValidateHlwyConditions(conditions); err != nil {
		return HlwyClaim{}, fmt.Errorf("起始条件快照不可用: %w", err)
	}

	claim := HlwyClaim{
		ResultID:    res.ID,
		JobID:       job.ID,
		Options:     opts,
		Conditions:  conditions,
		StartedAt:   now,
		SelfCompare: selfCompare,
	}
	err = db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked, err := hlwyLockJob(tx, job.ID)
		if err != nil {
			return err
		}
		if locked.Status == model.AuditJobCanceled {
			return ErrHlwyJobCanceled
		}
		var cur model.ModelAuditResult
		if err := tx.Where("id = ?", res.ID).First(&cur).Error; err != nil {
			return err
		}
		if cur.Status != model.AuditResultPending {
			return fmt.Errorf("%w: 当前状态 %q", ErrHlwyNotPending, cur.Status)
		}
		attempt := cur.Attempt + 1
		lease := AuditLeaseUntil(now)
		rep := hlwyInitialReport(cur, opts, in.UpstreamModel, conditions, selfCompare)
		if err := rep.Validate(); err != nil {
			return fmt.Errorf("初始报告不自洽: %w", err)
		}
		token, err := rep.Encode()
		if err != nil {
			return err
		}
		upd := tx.Model(&model.ModelAuditResult{}).
			Where("id = ? AND status = ?", res.ID, model.AuditResultPending).
			Updates(map[string]any{
				"status":        model.AuditResultRunning,
				"attempt":       attempt,
				"next_retry_at": lease,
				"report":        token,
				"verdict":       model.HlwyVerdictUnknown,
				"score":         0,
				"finding_n":     0,
				"error_msg":     "",
				"duration_ms":   0,
				"finished_at":   nil,
			})
		if upd.Error != nil {
			return upd.Error
		}
		if upd.RowsAffected == 0 {
			return ErrHlwyNotPending
		}
		claim.Attempt = attempt
		claim.LeaseUntil = lease
		claim.Token = token
		return nil
	})
	if err != nil {
		return HlwyClaim{}, err
	}
	return claim, nil
}
