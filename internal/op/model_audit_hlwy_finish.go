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

// HlwyFinishInput 是收尾时调用方的**意图**，最终状态还要和账目对账。
type HlwyFinishInput struct {
	// Execution 期望的执行状态（complete/canceled/timed_out/interrupted/failed）。
	Execution string
	// StopReason 为什么停（已脱敏的类别，如 consecutive_failures、http_401）。
	StopReason string
	// ErrorMsg 落到结果行的原因（只允许我们自己拼的文案）。
	ErrorMsg string
}

// HlwyFinish 收尾：把这一轮定格成终态，并只在这里算一次完整的对照。
//
// 与普通检测的收尾有三处关键差异，都是为了不让「花过的钱买不到结论」或
// 「结论被人随手改写」：
//   - 任务已取消则执行状态一律 canceled（取消赢过完成）；
//   - 声明 complete 但账目没落定时自动降级为 interrupted——complete 不能由写字
//     的人单独决定，它必须与「每个槽位都落定」对得上；
//   - 报告先过 Validate 再落库：不自洽就报错退出，绝不把一份自相矛盾的报告写成
//     终态（那时已经没有第二次机会修正它了）。
//
// 返回 ErrHlwyOwnershipLost 表示所有权已不在本次运行手上（被回收/租约过期）：
// 调用方应当安静退出并把结果交给回收路径，而不是重试写入。
func HlwyFinish(ctx context.Context, claim HlwyClaim, in HlwyFinishInput, now time.Time) error {
	if claim.ResultID <= 0 {
		return errors.New("缺少检测结果 id")
	}
	if now.IsZero() {
		now = time.Now()
	}
	execution := strings.TrimSpace(in.Execution)
	if !hlwyIsExecution(execution) {
		return fmt.Errorf("未知的执行状态 %q", execution)
	}
	// sampling 不是终态：收尾用写入把它写下去，一份「永远在采样中」的报告就
	// 再也不会变成结论。调用方必须自己说明到底是怎么结束的。
	if execution == model.HlwyExecutionSampling {
		return errors.New("收尾不能写 sampling，必须给出终态执行结果")
	}
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked, err := hlwyLockJob(tx, claim.JobID)
		if err != nil {
			return err
		}
		_, rep, err := hlwyLoadOwned(tx, claim, now)
		if err != nil {
			return err
		}
		bc := &rep.BaselineComparison
		if locked.Status == model.AuditJobCanceled {
			execution = model.HlwyExecutionCanceled
		}
		if execution == model.HlwyExecutionComplete &&
			(bc.Counts.StartedSlots != claim.Options.Samples || bc.Counts.Unresolved != 0) {
			execution = model.HlwyExecutionInterrupted
		}
		bc.Execution = execution
		// 已经因证据问题停过的原因不被收尾覆盖：取消/超时只说明「这一轮怎么
		// 结束的」，不会让那批数字重新变成同一个实验的产物。
		if !hlwyInvalidatesEvidence(bc.StopReason) {
			bc.StopReason = HlwySanitizeStopReason(in.StopReason)
		}
		hlwyRefreshReport(&rep, claim.Options)
		if err := rep.Validate(); err != nil {
			return fmt.Errorf("终态报告不自洽: %w", err)
		}
		token, err := rep.Encode()
		if err != nil {
			return err
		}
		status, errMsg := hlwyTerminalOf(execution, in.ErrorMsg)
		duration := int64(0)
		if !claim.StartedAt.IsZero() {
			if d := now.Sub(claim.StartedAt); d > 0 {
				duration = d.Milliseconds()
			}
		}
		// verdict/score 跟着报告走：上面刚 RefreshHlwyVerdict 过，这两个值就是
		// 本轮证据的结论。继续硬写 unknown/0，库里的列会和报告 JSON 各说各话
		// （列表说「未判定」、详情说「正品」）。
		upd := hlwyOwnedQuery(tx, claim, now, claim.Token).Updates(map[string]any{
			"status":        status,
			"verdict":       rep.Verdict,
			"score":         rep.Score,
			"finding_n":     0,
			"report":        token,
			"error_msg":     errMsg,
			"next_retry_at": nil,
			"duration_ms":   duration,
			"finished_at":   now,
		})
		if upd.Error != nil {
			return upd.Error
		}
		if upd.RowsAffected == 0 {
			return ErrHlwyOwnershipLost
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 进度在事务之后重算：事务里再开一条连接写同一个库，SQLite 会直接卡住。
	ModelAuditJobProgress(ctx, claim.JobID)
	return nil
}

// hlwyTerminalOf 把执行状态映射成结果行状态与默认原因。
//
// skipped 只给「用户取消」：那是主动放弃，不是失败；其余非 complete 一律 failed，
// 因为「没跑完」本身就是需要人看一眼的事。
func hlwyTerminalOf(execution, errMsg string) (string, string) {
	msg := strings.TrimSpace(errMsg)
	switch execution {
	case model.HlwyExecutionComplete:
		return model.AuditResultDone, ""
	case model.HlwyExecutionCanceled:
		if msg == "" {
			msg = "已取消；已采到的样本保留，取消不重跑"
		}
		return model.AuditResultSkipped, msg
	case model.HlwyExecutionTimedOut:
		if msg == "" {
			msg = "采样超时结束；已采到的样本保留，请手动重检"
		}
		return model.AuditResultFailed, msg
	case model.HlwyExecutionInterrupted:
		if msg == "" {
			msg = "执行中断（进程退出或卡住）；已采到的样本保留，为避免重复计费不自动重跑"
		}
		return model.AuditResultFailed, msg
	default:
		if msg == "" {
			msg = "对照失败；已采到的样本保留"
		}
		return model.AuditResultFailed, msg
	}
}

// hlwyIsExecution 只接受报告支持的那六个执行状态。
func hlwyIsExecution(v string) bool {
	switch v {
	case model.HlwyExecutionSampling, model.HlwyExecutionComplete,
		model.HlwyExecutionCanceled, model.HlwyExecutionTimedOut,
		model.HlwyExecutionFailed, model.HlwyExecutionInterrupted:
		return true
	default:
		return false
	}
}
