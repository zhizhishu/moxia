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

// HlwySlot 是一个已预留的采样槽位。
type HlwySlot struct {
	// Index 是本次采样在计划内的序号（从 1 起），只用于进度与日志。
	Index int
	// Token 是预留后落库的报告字符串，落定时以它做 CAS。
	Token string
	// Counts 是预留后的账目快照。
	Counts model.HlwyCounts
}

// HlwyReserveSlot 预留下一格采样额度，**先落库再发包**。
//
// 这条顺序是整轮记账的线性化点：进程在「落库之后、发包之前」崩溃，库里会留下一个
// unresolved 槽位，读起来就是「这一格可能已经花掉、但没有证据」。反过来把顺序调成
// 先发包再记账，崩溃就会让已经付过钱的调用彻底消失。
//
// 任务已取消时返回 ErrHlwyJobCanceled 且不占额度：取消之后不再花新钱，但已经预留的
// 那一格由落定路径正常收尾（它的钱很可能已经花出去了）。
func HlwyReserveSlot(ctx context.Context, claim HlwyClaim, now time.Time) (HlwySlot, error) {
	if claim.ResultID <= 0 {
		return HlwySlot{}, errors.New("缺少检测结果 id")
	}
	if now.IsZero() {
		now = time.Now()
	}
	var slot HlwySlot
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		locked, err := hlwyLockJob(tx, claim.JobID)
		if err != nil {
			return err
		}
		if locked.Status == model.AuditJobCanceled {
			return ErrHlwyJobCanceled
		}
		_, rep, err := hlwyLoadOwned(tx, claim, now)
		if err != nil {
			return err
		}
		bc := &rep.BaselineComparison
		if bc.Counts.StartedSlots >= claim.Options.Samples {
			return ErrHlwySlotsExhausted
		}
		bc.Counts.StartedSlots++
		bc.Counts.Unresolved++
		if err := hlwyCheckCounts(bc.Counts, claim.Options.Samples); err != nil {
			return err
		}
		hlwyRefreshReport(&rep, claim.Options)
		token, err := rep.Encode()
		if err != nil {
			return err
		}
		upd := hlwyOwnedQuery(tx, claim, now, claim.Token).Updates(map[string]any{
			"report":        token,
			"next_retry_at": AuditLeaseUntil(now),
		})
		if upd.Error != nil {
			return upd.Error
		}
		if upd.RowsAffected == 0 {
			return ErrHlwyOwnershipLost
		}
		slot = HlwySlot{Index: bc.Counts.StartedSlots, Token: token, Counts: bc.Counts}
		return nil
	})
	if err != nil {
		return HlwySlot{}, err
	}
	return slot, nil
}

// hlwy 槽位落定的三种结局。名字进报告，因此是稳定的对外字符串。
const (
	// HlwySlotValid 采到了一个 1..355 的数字，进 raw_numbers。
	HlwySlotValid = "valid"
	// HlwySlotInvalid 上游确实回了话，但那不是一道能解析成数字的答案。
	HlwySlotInvalid = "invalid"
	// HlwySlotFailed 这一格没拿到可用响应（网络/5xx/超时）。
	HlwySlotFailed = "failed"
)

// HlwySlotOutcome 是一格采样的结局。
type HlwySlotOutcome struct {
	// Result 见 HlwySlotValid/Invalid/Failed。
	Result string
	// Number 只在 Result=valid 时有意义，必须是 1..355。
	Number int
	// StrictInteger 表示响应正文就是一个裸整数（没有多余文字）。
	StrictInteger bool
	// Truncated 表示上游是因为长度上限被截断的（是证据，不是错误）。
	Truncated bool
	// Conditions 非 nil 时并进报告的条件快照（观测到真实参数时才填）。
	Conditions *numberdist.Conditions
	// StopReason 非空时与这一格证据一起落库（经过白名单）。
	//
	// 它必须和出问题的那一格在同一个事务里写下去：只靠收尾时的内存状态，
	// 崩溃/取消就会让「这一轮已经不可比」这件事彻底消失。
	StopReason string
}

// HlwySettleSlot 落定一格采样并写回报告。
//
// 即使任务已经取消也要能落定：这一格的钱很可能已经花了，证据必须留下来。因此这里
// **不检查**任务状态，只检查所有权（running + attempt + 未过期 + 报告 CAS）。
//
// 返回本次落库的报告字符串，调用方用它继续做下一次 CAS。
func HlwySettleSlot(ctx context.Context, claim HlwyClaim, slot HlwySlot, out HlwySlotOutcome, now time.Time) (string, error) {
	if claim.ResultID <= 0 {
		return "", errors.New("缺少检测结果 id")
	}
	if now.IsZero() {
		now = time.Now()
	}
	next := ""
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 仍然先锁任务行：加锁顺序必须与取消/预留一致，否则两条路径会互相死等。
		if _, err := hlwyLockJob(tx, claim.JobID); err != nil {
			return err
		}
		_, rep, err := hlwyLoadOwned(tx, claim, now)
		if err != nil {
			return err
		}
		bc := &rep.BaselineComparison
		if bc.Counts.Unresolved <= 0 {
			return fmt.Errorf("结果 #%d 没有待落定的采样槽位", claim.ResultID)
		}
		bc.Counts.Unresolved--
		switch out.Result {
		case HlwySlotValid:
			if out.Number < 1 || out.Number > numberdist.DistLength {
				return fmt.Errorf("有效数字 %d 越界（1..%d）", out.Number, numberdist.DistLength)
			}
			bc.Counts.Valid++
			bc.RawNumbers = append(bc.RawNumbers, out.Number)
			if out.StrictInteger {
				bc.Quality.StrictInteger++
			} else {
				bc.Quality.Permissive++
			}
		case HlwySlotInvalid:
			bc.Counts.Invalid++
		case HlwySlotFailed:
			bc.Counts.Failed++
		default:
			return fmt.Errorf("未知的采样结局 %q", out.Result)
		}
		if out.Truncated {
			bc.Quality.Truncated++
		}
		if out.Conditions != nil {
			if err := model.ValidateHlwyConditions(*out.Conditions); err != nil {
				return fmt.Errorf("条件快照不可用: %w", err)
			}
			bc.Conditions = HlwyMergeConditions(bc.Conditions, *out.Conditions)
		}
		// 停止原因与那一格证据一起落库：不可比这件事从此只依赖报告本身，
		// 后续的收尾/回收都不得把它改写成一句「只是跑断了」。
		if r := HlwySanitizeStopReason(out.StopReason); r != "" {
			bc.StopReason = r
		}
		if err := hlwyCheckCounts(bc.Counts, claim.Options.Samples); err != nil {
			return err
		}
		hlwyRefreshReport(&rep, claim.Options)
		if err := rep.Validate(); err != nil {
			return fmt.Errorf("采样报告不自洽: %w", err)
		}
		token, err := rep.Encode()
		if err != nil {
			return err
		}
		upd := hlwyOwnedQuery(tx, claim, now, slot.Token).Updates(map[string]any{
			"report":        token,
			"next_retry_at": AuditLeaseUntil(now),
		})
		if upd.Error != nil {
			return upd.Error
		}
		if upd.RowsAffected == 0 {
			return ErrHlwyOwnershipLost
		}
		next = token
		return nil
	})
	if err != nil {
		return "", err
	}
	return next, nil
}
