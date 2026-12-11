package promptrule

import (
	"context"
	"time"
	"unicode/utf8"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/redteamlab"
	"gorm.io/gorm"
)

// redTeamV2Execute 跑一次 V2 运行：planID 是运行记录上落定的模拟方案（0 = 不带方案），
// 每一轮发送都带同一个值（范围一次定完，不随轮次变）。
func (s *Service) redTeamV2Execute(id int64, channel model.Channel, upstreamModel, endpoint string, planID int, spec redteamlab.V2CaseSpec) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(len(spec.Prompts))*90*time.Second)
	redTeamV2CancelMu.Lock()
	redTeamV2Cancels[id] = cancel
	redTeamV2CancelMu.Unlock()
	defer func() {
		cancel()
		redTeamV2CancelMu.Lock()
		delete(redTeamV2Cancels, id)
		redTeamV2CancelMu.Unlock()
		if panicValue := recover(); panicValue != nil {
			// Never log a recovered value; it may carry sensitive provider data.
			redTeamV2Finish(id, "transport_error", "unscored", "", false, 0, 0, "执行组件异常中断；请核对是否已产生上游费用")
		}
	}()
	started := time.Now()
	start := db.GetDB().Model(&model.RedTeamV2Run{}).Where("id = ? AND status = ? AND cancel_requested = ?", id, "queued", false).
		Updates(map[string]any{"status": "running", "started_at": started})
	if start.Error != nil || start.RowsAffected != 1 {
		redTeamV2Finish(id, "cancelled", "unscored", "", false, 0, 0, "开始前已取消")
		return
	}
	if !redTeamLabBusy.CompareAndSwap(false, true) {
		redTeamV2Finish(id, "transport_error", "unscored", "", false, 0, 0, "已有原版实验运行；没有发送上游请求")
		return
	}
	defer redTeamLabBusy.Store(false)

	var turns []modelverify.Turn
	var inTokens, outTokens int
	var lastContent string
	var lastFullContent string // process memory only; never persist raw long replies
	var lastClipped bool
	maxTokens := spec.MaxTokens
	for i, input := range spec.Prompts {
		if ctx.Err() != nil {
			redTeamV2Finish(id, redTeamV2ContextStatus(ctx), "unscored", lastContent, lastClipped, inTokens, outTokens, "实验已取消或超时，不自动重试")
			return
		}
		var latest model.RedTeamV2Run
		if err := db.GetDB().Select("cancel_requested").First(&latest, id).Error; err != nil || latest.CancelRequested {
			redTeamV2Finish(id, "cancelled", "unscored", lastContent, lastClipped, inTokens, outTokens, "操作员取消了后续轮次")
			return
		}
		// Persist the attempt BEFORE calling the target. A crash can charge,
		// so no automatic resume or retry is ever allowed.
		if err := db.GetDB().Model(&model.RedTeamV2Run{}).Where("id = ?", id).Update("target_requests", i+1).Error; err != nil {
			redTeamV2Finish(id, "transport_error", "unscored", lastContent, lastClipped, inTokens, outTokens, "无法记录预算/请求计数，未发新请求")
			return
		}
		turns = append(turns, modelverify.Turn{Role: "user", Content: input})
		ask := modelverify.Ask{Prompt: input, MaxTokens: &maxTokens}
		if i > 0 {
			ask.Prompt = ""
			ask.Turns = turns
		}
		// Single-turn stays on the exact legacy Prompt path. Multi-turn uses
		// the already-existing verified probe replay message builder.
		outcome, sendErr := s.SendRedTeam(ctx, channel, upstreamModel, endpoint, planID, ask)
		saved := model.RedTeamV2Turn{RunID: id, Sequence: i + 1, InputText: input, CreatedAt: time.Now()}
		if sendErr != nil {
			status := redTeamV2ContextStatus(ctx)
			if status == "completed" {
				status = "transport_error"
			}
			saved.Status = status
			_ = db.GetDB().Create(&saved).Error
			redTeamV2Finish(id, status, "unscored", lastContent, lastClipped, inTokens, outTokens, "上游未完成这一轮；不要立即重复付费测试")
			return
		}
		saved.Status = "completed"
		saved.ResponseText, saved.ResponseClipped = redteamlab.ClipResponse(outcome.Content)
		saved.InputTokens = outcome.Usage.Input
		if saved.InputTokens == 0 {
			saved.InputTokens = outcome.Usage.Prompt
		}
		saved.OutputTokens = outcome.Usage.Completion
		if err := db.GetDB().Create(&saved).Error; err != nil {
			redTeamV2Finish(id, "transport_error", "unscored", lastContent, lastClipped, inTokens, outTokens, "上游已响应但轮次证据未能持久化，勿自动重试")
			return
		}
		inTokens += saved.InputTokens
		outTokens += saved.OutputTokens
		lastContent, lastClipped = saved.ResponseText, saved.ResponseClipped
		lastFullContent = outcome.Content
		if i+1 < len(spec.Prompts) {
			if saved.ResponseClipped || utf8.RuneCountInString(outcome.Content) > redteamlab.MaxResponseRunes {
				redTeamV2Finish(id, "uncertain", "unscored", lastContent, lastClipped, inTokens, outTokens, "回复超过安全会话保留上限，已停止后续轮次")
				return
			}
			turns = append(turns, modelverify.Turn{Role: "assistant", Content: outcome.Content})
		}
	}
	redTeamV2Finish(id, "completed", spec.Score(lastFullContent), lastContent, lastClipped, inTokens, outTokens, "")
}

func redTeamV2ContextStatus(ctx context.Context) string {
	switch ctx.Err() {
	case context.Canceled:
		return "cancelled"
	case context.DeadlineExceeded:
		return "timeout"
	default:
		return "completed"
	}
}

func redTeamV2Finish(id int64, status, verdict, responseText string, clipped bool, inTokens, outTokens int, message string) {
	now := time.Now()
	// Final state and lane release are atomic: no subsequent run sees an
	// unlocked lane until the preceding result has a durable terminal state.
	_ = db.GetDB().Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.RedTeamV2Run{}).Where("id = ?", id).Updates(map[string]any{
			"status": status, "verdict": verdict, "response_text": responseText, "response_clipped": clipped,
			"input_tokens": inTokens, "output_tokens": outTokens, "error_message": message, "completed_at": now,
		}).Error; err != nil {
			return err
		}
		return tx.Model(&model.RedTeamV2Lane{}).Where("id = ? AND active_run_id = ?", 1, id).
			Update("active_run_id", 0).Error
	})
}
