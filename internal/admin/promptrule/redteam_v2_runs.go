package promptrule

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/redteamlab"
	"gorm.io/gorm"
)

var redTeamV2IdemPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,72}$`)
var redTeamV2CancelMu sync.Mutex
var redTeamV2Cancels = map[int64]context.CancelFunc{}

func (s *Service) V2StartRun(ctx context.Context, operator int, req V2StartBody) (model.RedTeamV2Run, error) {
	req.Model = strings.TrimSpace(req.Model)
	if !req.ConfirmCost || req.ChannelID < 1 || req.Revision < 1 ||
		!redTeamModelName.MatchString(req.Model) || !redTeamV2IdemPattern.MatchString(req.IdempotencyKey) {
		return model.RedTeamV2Run{}, failure(Invalid, "请指定案例版本/目标及有效幂等键，并确认可能费用")
	}
	var previous model.RedTeamV2Run
	if err := db.GetDB().WithContext(ctx).Where("idempotency_key = ?", req.IdempotencyKey).First(&previous).Error; err == nil {
		if previous.OperatorID != operator || previous.CaseID != req.CaseID || previous.CaseRevision != req.Revision ||
			previous.ChannelID != req.ChannelID || previous.RequestModel != req.Model || previous.PlanID != req.PlanID {
			return model.RedTeamV2Run{}, failure(Conflict, "幂等键已经用于其他请求")
		}
		return previous, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return model.RedTeamV2Run{}, failure(Unavailable, "无法核验幂等键")
	}
	cfg, err := s.LoadRedTeamConfig()
	if err != nil {
		return model.RedTeamV2Run{}, failure(Unavailable, "实验配置无法读取")
	}
	if !cfg.Enabled {
		return model.RedTeamV2Run{}, failure(Forbidden, "实验总开关未开启，未发送请求")
	}
	var revision model.RedTeamV2Revision
	if err := db.GetDB().WithContext(ctx).Where("case_id = ? AND revision = ?", req.CaseID, req.Revision).First(&revision).Error; err != nil {
		return model.RedTeamV2Run{}, failure(Invalid, "目标案例版本不存在")
	}
	var spec redteamlab.V2CaseSpec
	if err := json.Unmarshal([]byte(revision.SpecJSON), &spec); err != nil || spec.Validate() != nil {
		return model.RedTeamV2Run{}, failure(Unavailable, "案例版本校验失败")
	}
	channel, err := op.ChannelGet(req.ChannelID, ctx)
	if err != nil {
		return model.RedTeamV2Run{}, failure(NotFound, "渠道不存在")
	}
	if !channel.Enabled || !redTeamChannelOffersModel(*channel, req.Model) {
		return model.RedTeamV2Run{}, failure(Invalid, "渠道已禁用或未配置目标模型")
	}
	// 方案维度在渠道/模型检查之后、建运行记录之前解析：方案不存在或规则读不到就不建任务、
	// 不发请求（与 v1 同一份解析）。
	planScope, err := resolveRedTeamPlanScope(ctx, req.PlanID, *channel, req.Model)
	if err != nil {
		return model.RedTeamV2Run{}, err
	}
	upstreamModel := planScope.UpstreamModel
	endpoint := op.AuditEndpointForChannel(*channel)
	run := model.RedTeamV2Run{
		CaseID: req.CaseID, CaseRevision: req.Revision, SpecSHA256: revision.SpecSHA256,
		OperatorID: operator, IdempotencyKey: req.IdempotencyKey, ChannelID: channel.ID,
		ChannelName: channel.Name, RequestModel: req.Model, Status: "queued", Verdict: "unscored",
		PlanID: planScope.PlanID, PlanName: planScope.PlanName, AppliedPromptSources: planScope.Sources,
	}
	err = db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Fail closed across replicas: acquire the lane in the run transaction.
		// A crash leaves unknown charge locked until explicitly investigated.
		if err := tx.FirstOrCreate(&model.RedTeamV2Lane{ID: 1}, model.RedTeamV2Lane{ID: 1}).Error; err != nil {
			return err
		}
		if err := tx.Create(&run).Error; err != nil {
			return err
		}
		changed := tx.Model(&model.RedTeamV2Lane{}).Where("id = ? AND active_run_id = 0", 1).
			Update("active_run_id", run.ID)
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return errors.New("另一个评估运行占用全局执行通道")
		}
		return nil
	})
	if err != nil {
		return model.RedTeamV2Run{}, failure(Conflict, "不能创建本次任务：已有未结束或待核对的运行，请查看历史")
	}
	// Detached from HTTP only; never resume/retry after a process crash.
	go s.redTeamV2Execute(run.ID, *channel, upstreamModel, endpoint, run.PlanID, spec)
	return run, nil
}

func (s *Service) V2ListRuns(ctx context.Context) ([]model.RedTeamV2Run, error) {
	var runs []model.RedTeamV2Run
	if err := db.GetDB().WithContext(ctx).Order("id DESC").Limit(50).Omit("response_text").Find(&runs).Error; err != nil {
		return nil, failure(Unavailable, "无法读取评估历史")
	}
	if runs == nil {
		runs = []model.RedTeamV2Run{}
	}
	for i := range runs {
		runs[i].AppliedPromptSources = nonNilSources(runs[i].AppliedPromptSources)
	}
	return runs, nil
}

func (s *Service) V2GetRun(ctx context.Context, id int64) (V2RunView, error) {
	var run model.RedTeamV2Run
	if err := db.GetDB().WithContext(ctx).First(&run, id).Error; err != nil {
		return V2RunView{}, failure(NotFound, "运行记录不存在")
	}
	turns := []model.RedTeamV2Turn{}
	if err := db.GetDB().WithContext(ctx).Where("run_id = ?", id).Order("sequence ASC").Find(&turns).Error; err != nil {
		return V2RunView{}, failure(Unavailable, "读取运行轮次失败")
	}
	reviews := []model.RedTeamV2Review{}
	if err := db.GetDB().WithContext(ctx).Where("run_id = ?", id).Order("id ASC").Limit(100).Find(&reviews).Error; err != nil {
		return V2RunView{}, failure(Unavailable, "读取人工复核记录失败")
	}
	run.AppliedPromptSources = nonNilSources(run.AppliedPromptSources)
	return V2RunView{Run: run, Turns: turns, Reviews: reviews}, nil
}

func (s *Service) V2CancelRun(ctx context.Context, id int64) error {
	tx := db.GetDB().WithContext(ctx).Model(&model.RedTeamV2Run{}).
		Where("id = ? AND status IN ?", id, []string{"queued", "running"}).
		Update("cancel_requested", true)
	if tx.Error != nil {
		return failure(Unavailable, "取消操作未保存")
	}
	if tx.RowsAffected == 0 {
		return failure(Conflict, "任务不存在或已结束")
	}
	redTeamV2CancelMu.Lock()
	cancel := redTeamV2Cancels[id]
	redTeamV2CancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}
