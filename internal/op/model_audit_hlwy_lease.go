package op

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/octopus/internal/db"
	"github.com/zhizhishu/octopus/internal/model"
	"gorm.io/gorm"
)

// HlwySanitizeStopReason 只接受我们自己的类别词。
//
// stop_reason 会进报告、进列表、被前端展示。上游的响应正文、URL、密钥一个字节都
// 不能顺着它漏出去，因此这里是**白名单**而不是字符集过滤：拼写不一致的那个（比如
// 把上游一句话塞进 stop_reason）只会得到 unknown_error，不会原样落库。
func HlwySanitizeStopReason(v string) string {
	trimmed := strings.TrimSpace(v)
	switch trimmed {
	case "",
		HlwyStopPromptMismatch, HlwyStopProtocolMismatch, HlwyStopConditionsChanged,
		HlwyStopCompareFailed, HlwyStopRequestRejected,
		"canceled", "interrupted", "run_timeout", "consecutive_failures",
		"reserve_failed", "settle_failed",
		"temperature_changed", "top_p_changed", "stream_changed", "max_tokens_changed",
		"thinking_changed", "reasoning_effort_changed", "system_changed", "tools_changed":
		return trimmed
	}
	// 上游状态码只接受 http_<4xx>：那是我们自己根据状态码拼的类别词。
	if code, ok := strings.CutPrefix(trimmed, "http_"); ok && len(code) == 3 &&
		code[0] == '4' && code[1] >= '0' && code[1] <= '9' && code[2] >= '0' && code[2] <= '9' {
		return trimmed
	}
	return "unknown_error"
}

// HlwyRenewOwnership 续租。返回 false 表示这行已经不该由本次运行继续跑了
// （被回收、租约过期、或已经不是 running），调用方应当立刻停手。
//
// 只推后到期时间：绝不把已过期的租约「补」回来——那就等于让一个可能已经停摆的
// 运行把回收路径刚写下的终态又盖回去。
//
// 续租本身也要先拿任务行锁（与回收同一把、同一顺序）：否则「读到未过期」与
// 「回收读到已过期」可以交错，回收把刚续上的行写成终态，而这次运行还以为自己
// 还持有它。拿到锁之后再取时间，避免用到阻塞前的旧时间。
func HlwyRenewOwnership(ctx context.Context, claim HlwyClaim, until time.Time) bool {
	if claim.ResultID <= 0 || claim.JobID <= 0 || until.IsZero() {
		return false
	}
	renewed := false
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := hlwyLockJob(tx, claim.JobID); err != nil {
			return err
		}
		now := time.Now()
		upd := tx.Model(&model.ModelAuditResult{}).
			Where("id = ? AND status = ? AND attempt = ?",
				claim.ResultID, model.AuditResultRunning, claim.Attempt).
			Where("next_retry_at IS NOT NULL AND next_retry_at > ?", now).
			Update("next_retry_at", until)
		if upd.Error != nil {
			return upd.Error
		}
		renewed = upd.RowsAffected > 0
		return nil
	})
	return err == nil && renewed
}

// HlwyFailWithoutRun 把一条**一次上游请求都没发过**的结果收成终态失败。
//
// 只用在领取之前的失败（选项坏了、渠道没了、sender 建不起来）：此时没有任何采样
// 证据，留空报告比伪造一份 planned=N、counts 全 0 的报告诚实——后者看起来像
// 「跑了但一个都没采到」，会让人以为上游真的没回答。
//
// 只改 pending 的行：如果另一个执行者已经把它领走（running），它自己会收尾，
// 这里插手只会把一份正在增长的证据链打破。任务已取消则什么都不写（取消赢）。
func HlwyFailWithoutRun(ctx context.Context, resultID int64, errMsg string, now time.Time) error {
	if resultID <= 0 {
		return errors.New("缺少检测结果 id")
	}
	if now.IsZero() {
		now = time.Now()
	}
	var res model.ModelAuditResult
	if err := db.GetDB().WithContext(ctx).
		Select("id", "job_id").
		Where("id = ?", resultID).First(&res).Error; err != nil {
		return err
	}
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if res.JobID > 0 {
			locked, err := hlwyLockJob(tx, res.JobID)
			if err != nil {
				return err
			}
			if locked.Status == model.AuditJobCanceled {
				// 取消路径已经把待跑的行收尾了，这里不再改写。
				return nil
			}
		}
		msg := strings.TrimSpace(errMsg)
		if msg == "" {
			msg = "对照未能开始"
		}
		upd := tx.Model(&model.ModelAuditResult{}).
			Where("id = ? AND status = ?", res.ID, model.AuditResultPending).
			Updates(map[string]any{
				"status":        model.AuditResultFailed,
				"error_msg":     msg,
				"next_retry_at": nil,
				"finished_at":   now,
			})
		return upd.Error
	})
	if err != nil {
		return err
	}
	if res.JobID > 0 {
		ModelAuditJobProgress(ctx, res.JobID)
	}
	return nil
}

// HlwyDeferPending 把一条**还没被领取**的结果推后，等下一次轮询再试。
//
// 让位不涨 attempt、不写 status：它既不是失败也不是重新开始，只是「这次没轮到」。
// 带 status=pending 谓词是必须的：只按 id 写会让一个已经跑完/取消的行被复活成
// 待跑，下一轮就再花一遍钱。任务已取消则直接告诉调用方别再等了。
func HlwyDeferPending(ctx context.Context, resultID int64, reason string, delay time.Duration, now time.Time) error {
	if resultID <= 0 {
		return errors.New("缺少检测结果 id")
	}
	if now.IsZero() {
		now = time.Now()
	}
	if delay <= 0 {
		delay = AuditRetryBackoff(1)
	}
	var res model.ModelAuditResult
	if err := db.GetDB().WithContext(ctx).
		Select("id", "job_id").
		Where("id = ?", resultID).First(&res).Error; err != nil {
		return err
	}
	return db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if res.JobID > 0 {
			locked, err := hlwyLockJob(tx, res.JobID)
			if err != nil {
				return err
			}
			if locked.Status == model.AuditJobCanceled {
				return ErrHlwyJobCanceled
			}
		}
		upd := tx.Model(&model.ModelAuditResult{}).
			Where("id = ? AND status = ?", res.ID, model.AuditResultPending).
			Updates(map[string]any{
				"next_retry_at": now.Add(delay),
				"error_msg":     strings.TrimSpace(reason),
			})
		return upd.Error
	})
}

// hlwyLockJob 是所有 hlwy 写路径的**第一条**语句：对任务行做一次自赋值 UPDATE。
//
// `UPDATE ... SET status = status` 在任何引擎上都是写操作：SQLite 拿到库级写锁，
// MySQL/Postgres 拿到行锁，于是「取消 / 预留 / 落定 / 收尾」被串行化，不需要再
// 引入一个 owner 列或一把进程内锁（进程内锁跳不出本进程，也跳不出副本）。
//
// 不用 RowsAffected 判存在性（自赋值可以报 0 行）：语句成功后再 SELECT 确认。
func hlwyLockJob(tx *gorm.DB, jobID int64) (model.ModelAuditJob, error) {
	var job model.ModelAuditJob
	if jobID <= 0 {
		return job, errors.New("缺少任务 id")
	}
	if err := tx.Exec("UPDATE model_audit_jobs SET status = status WHERE id = ?", jobID).Error; err != nil {
		return job, err
	}
	if err := tx.Where("id = ?", jobID).First(&job).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return job, fmt.Errorf("检测任务 #%d 不存在", jobID)
		}
		return job, err
	}
	return job, nil
}

// HlwyJobCanceled 报告任务是否已被用户取消。判定与 HlwyReserveSlot 识别取消
// 用的是同一个谓词（任务行 status == AuditJobCanceled），只是纯读、不取行锁——
// 用于 hlwy 闸门忙等待这类需要周期性轮询取消状态的地方（fix-1127 返工 r2 第 2 条）。
func HlwyJobCanceled(jobID int64) bool {
	if jobID <= 0 {
		return false
	}
	var job model.ModelAuditJob
	if err := db.GetDB().Select("status").Where("id = ?", jobID).First(&job).Error; err != nil {
		return false
	}
	return job.Status == model.AuditJobCanceled
}

// hlwyLoadOwned 在事务内重读结果行并校验所有权，返回可改写的报告副本。
func hlwyLoadOwned(tx *gorm.DB, claim HlwyClaim, now time.Time) (model.ModelAuditResult, model.HlwyAuditReport, error) {
	var res model.ModelAuditResult
	if err := tx.Where("id = ?", claim.ResultID).First(&res).Error; err != nil {
		return res, model.HlwyAuditReport{}, err
	}
	if res.Status != model.AuditResultRunning || res.Attempt != claim.Attempt {
		return res, model.HlwyAuditReport{}, ErrHlwyOwnershipLost
	}
	if res.NextRetryAt == nil || !res.NextRetryAt.After(now) {
		// 租约已过期：回收路径随时会接手，这里绝不再写。
		return res, model.HlwyAuditReport{}, ErrHlwyOwnershipLost
	}
	rep, err := model.ParseHlwyReport(res.Report)
	if err != nil {
		return res, model.HlwyAuditReport{}, fmt.Errorf("结果 #%d 的报告不可解析: %w", res.ID, err)
	}
	return res, rep, nil
}

// hlwyOwnedQuery 是所有运行期写共用的一条所有权断言。
//
// 除了 status/attempt/租约，还带 report 的 CAS（token 是上一次成功落库的字符串）：
// 万一有哪条路径绕过任务行锁直接改了报告，这里会以 0 行受影响把它挡下来，而不是把
// 别人的写入覆盖掉。
func hlwyOwnedQuery(tx *gorm.DB, claim HlwyClaim, now time.Time, token string) *gorm.DB {
	q := tx.Model(&model.ModelAuditResult{}).
		Where("id = ? AND status = ?", claim.ResultID, model.AuditResultRunning).
		Where("attempt = ?", claim.Attempt).
		Where("next_retry_at IS NOT NULL AND next_retry_at > ?", now)
	if token != "" {
		q = q.Where("report = ?", token)
	}
	return q
}

// hlwyCheckCounts 校验采样账目的恒等式（报告 Validate 也会查，这里提前拦）。
//
// 恒等式 started = valid + invalid + failed + unresolved 是整套记账的地基：
// 它一旦不成立，「花了多少钱」和「买到了多少证据」就再也对不上账。
func hlwyCheckCounts(c model.HlwyCounts, samples int) error {
	if c.PlannedCalls != samples {
		return fmt.Errorf("计划调用 %d 与本轮采样次数 %d 不符", c.PlannedCalls, samples)
	}
	for _, kv := range []struct {
		name string
		v    int
	}{
		{"started_slots", c.StartedSlots}, {"valid", c.Valid}, {"invalid", c.Invalid},
		{"failed", c.Failed}, {"unresolved", c.Unresolved},
	} {
		if kv.v < 0 {
			return fmt.Errorf("%s=%d 为负数", kv.name, kv.v)
		}
		if kv.v > c.PlannedCalls {
			return fmt.Errorf("%s=%d 超过计划调用 %d", kv.name, kv.v, c.PlannedCalls)
		}
	}
	if c.StartedSlots != c.Valid+c.Invalid+c.Failed+c.Unresolved {
		return fmt.Errorf("采样计数不自洽: started=%d ≠ valid+invalid+failed+unresolved=%d",
			c.StartedSlots, c.Valid+c.Invalid+c.Failed+c.Unresolved)
	}
	return nil
}
