package op

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/db"
	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify/drift"
	"github.com/zhizhishu/moxia/internal/transformer/outbound"
	"gorm.io/gorm"
)

type DriftPlan struct {
	Kind                      string `json:"kind"`
	Enabled                   bool   `json:"enabled"`
	SuiteID                   string `json:"suite_id"`
	SuiteSHA256               string `json:"suite_sha256"`
	Questions                 int    `json:"questions"`
	Repeats                   int    `json:"repeats"`
	PlannedCalls              int    `json:"planned_calls"`
	WantLogprobs              bool   `json:"want_logprobs"`
	LogprobsProtocolSupported bool   `json:"logprobs_protocol_supported"`
	TimeoutSeconds            int    `json:"timeout_seconds"`
	BillingNote               string `json:"billing_note"`
}

type DriftEnqueued struct {
	JobID        int64   `json:"job_id"`
	ResultIDs    []int64 `json:"result_ids"`
	Kind         string  `json:"kind"`
	PlannedCalls int     `json:"planned_calls"`
}

type DriftComparison struct {
	CandidateResultID int64               `json:"candidate_result_id"`
	BaselineResultID  int64               `json:"baseline_result_id"`
	CandidateModel    string              `json:"candidate_model"`
	BaselineModel     string              `json:"baseline_model"`
	CandidateChannel  string              `json:"candidate_channel"`
	BaselineChannel   string              `json:"baseline_channel"`
	Comparison        drift.CompareReport `json:"comparison"`
}

func ModelAuditDriftPlan(ctx context.Context, channelID int, modelName string, repeats int, want bool) (DriftPlan, error) {
	if channelID <= 0 || strings.TrimSpace(modelName) == "" || len(modelName) > 255 || (repeats != 1 && repeats != 2) {
		return DriftPlan{}, errors.New("需要有效渠道、一个模型和 1 或 2 轮复测")
	}
	ch, err := ChannelGet(channelID, ctx)
	if err != nil {
		return DriftPlan{}, err
	}
	if !outbound.IsChatChannelType(ch.Type) {
		return DriftPlan{}, errors.New("质量复测只支持对话渠道")
	}
	enabled, err := SettingGetBool(model.SettingKeyModelAuditDriftEnabled)
	if err != nil {
		return DriftPlan{}, fmt.Errorf("质量复测开关不可读: %w", err)
	}
	questions := len(drift.Suite())
	// AuditEndpointForChannel selects the native dialect. Both Chat adapters preserve top-k.
	supported := (ch.Type == outbound.OutboundTypeOpenAIChat || ch.Type == outbound.OutboundTypeCustomOpenAIChat) && AuditEndpointForChannel(*ch) == "openai_chat"
	return DriftPlan{Kind: model.AuditKindDrift, Enabled: enabled, SuiteID: drift.SuiteID, SuiteSHA256: drift.SuiteSHA256(), Questions: questions,
		Repeats: repeats, PlannedCalls: questions * repeats, WantLogprobs: want, LogprobsProtocolSupported: supported, TimeoutSeconds: 60 * questions * repeats,
		BillingNote: "手动发起，上游可能计费；不占公共每日抽检额度。"}, nil
}

func ModelAuditEnqueueDrift(ctx context.Context, channelID int, modelName string, repeats int, want bool, suiteID string) (DriftEnqueued, error) {
	var out DriftEnqueued
	if suiteID != "" && suiteID != drift.SuiteID {
		return out, errors.New("不支持的题集")
	}
	modelName = strings.TrimSpace(modelName)
	auditEnqueueMu.Lock()
	defer auditEnqueueMu.Unlock()
	plan, err := ModelAuditDriftPlan(ctx, channelID, modelName, repeats, want)
	if err != nil {
		return out, err
	}
	if !plan.Enabled {
		return out, errors.New("固定题集复测未启用")
	}
	ch, err := ChannelGet(channelID, ctx)
	if err != nil {
		return out, err
	}
	resolve := func(name string) string {
		if m, ok := model.ModelMappingLookup(ch.ModelMapping, name); ok {
			return m
		}
		return name
	}
	upstream := resolve(modelName)
	rep := model.DriftRunReport{Schema: model.DriftReportSchema, SuiteID: plan.SuiteID, SuiteSHA256: plan.SuiteSHA256, Repeats: repeats, WantLogprobs: want,
		RequestedModel: modelName, UpstreamModel: upstream, ChannelID: ch.ID, ChannelName: ch.Name, PlannedCalls: plan.PlannedCalls, Items: []drift.ItemRecord{}, Disclaimer: model.DriftDisclaimer, CreatedAt: time.Now().UTC()}
	b, err := json.Marshal(rep)
	if err != nil {
		return out, err
	}
	// A legacy/incompatible worker seeing this explicit, unknown probe skips it instead
	// of running ordinary default probes (and spending money on the wrong workload).
	job := model.ModelAuditJob{ChannelID: ch.ID, ChannelName: ch.Name, Status: model.AuditJobQueued, Total: 1, Kind: model.AuditKindDrift, Trigger: "manual",
		Probes: drift.SuiteID, TimeoutSeconds: plan.TimeoutSeconds, OptionsJSON: string(b)}
	row := model.ModelAuditResult{ChannelID: ch.ID, ChannelName: ch.Name, Model: modelName, UpstreamModel: upstream, Status: model.AuditResultPending}
	err = db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var active []string
		if e := tx.Model(&row).Where("channel_id = ? AND status IN ?", ch.ID, []string{model.AuditResultPending, model.AuditResultRunning, hlwyPaused, hlwyPausing}).Pluck("model", &active).Error; e != nil {
			return e
		}
		for _, name := range active {
			if resolve(name) == upstream {
				return ErrAuditAlreadyQueued
			}
		}
		if e := tx.Create(&job).Error; e != nil {
			return e
		}
		row.JobID = job.ID
		return tx.Create(&row).Error
	})
	if err != nil {
		return out, err
	}
	return DriftEnqueued{job.ID, []int64{row.ID}, model.AuditKindDrift, plan.PlannedCalls}, nil
}

func decodeDrift(raw string) (model.DriftRunReport, error) {
	var rep model.DriftRunReport
	if len(raw) > 128<<10 || json.Unmarshal([]byte(raw), &rep) != nil || rep.Schema != model.DriftReportSchema ||
		rep.SuiteID == "" || len(rep.SuiteSHA256) != 64 || (rep.Repeats != 1 && rep.Repeats != 2) ||
		rep.PlannedCalls != 12*rep.Repeats || rep.StartedCalls != len(rep.Items) || rep.StartedCalls > rep.PlannedCalls {
		return rep, errors.New("质量复测报告损坏或不兼容")
	}
	return rep, nil
}

func auditSpecialListSummary(sum *ModelAuditJobSummary, job model.ModelAuditJob, r model.ModelAuditResult) {
	if job.Kind != model.AuditKindDrift {
		sum.HlwySummary = hlwyListSummaryOf(r.Report)
		return
	}
	raw := r.Report
	if raw == "" {
		raw = job.OptionsJSON
	}
	rep, err := decodeDrift(raw)
	if err != nil {
		return
	}
	exec := rep.Execution
	if exec == "" {
		exec = r.Status
	}
	stats := drift.SummarizeRun(rep.Items, rep.WantLogprobs)
	sum.DriftSummary = &model.DriftJobSummary{SuiteID: rep.SuiteID, Repeats: rep.Repeats, WantLogprobs: rep.WantLogprobs,
		RequestedModel: r.Model, UpstreamModel: r.UpstreamModel, Execution: exec, PlannedCalls: rep.PlannedCalls, StartedCalls: rep.StartedCalls, Passed: stats.Passed, Total: stats.Total,
		Invalid: stats.Invalid, Failed: stats.Failed, PassRate: stats.PassRate, LogprobsStatus: stats.LogprobsStatus, ResultID: r.ID}
	sum.PlannedRequests, sum.SentRequests = rep.PlannedCalls, rep.StartedCalls
}

func ModelAuditCompareDrift(ctx context.Context, resultID, baselineID int64) (DriftComparison, error) {
	var out DriftComparison
	if resultID <= 0 || baselineID <= 0 || resultID == baselineID {
		return out, errors.New("请选择两个不同的有效结果")
	}
	read := func(id int64) (model.DriftRunReport, error) {
		var row model.ModelAuditResult
		e := db.GetDB().WithContext(ctx).Joins("JOIN model_audit_jobs j ON j.id = model_audit_results.job_id").
			Where("model_audit_results.id = ? AND j.kind = ?", id, model.AuditKindDrift).First(&row).Error
		if e != nil {
			return model.DriftRunReport{}, e
		}
		rep, err := decodeDrift(row.Report)
		if err != nil {
			return rep, err
		}
		if row.Status != model.AuditResultDone || rep.Execution != "complete" || rep.StartedCalls != rep.PlannedCalls {
			return rep, errors.New("仅可比较完整结束的固定题集复测")
		}
		return rep, nil
	}
	a, err := read(resultID)
	if err != nil {
		return out, err
	}
	b, err := read(baselineID)
	if err != nil {
		return out, err
	}
	return DriftComparison{resultID, baselineID, a.RequestedModel, b.RequestedModel, a.ChannelName, b.ChannelName,
		drift.CompareRuns(a.SuiteID, a.SuiteSHA256, a.Items, b.SuiteID, b.SuiteSHA256, b.Items)}, nil
}

// All state transitions lock the job first, including cancellation and lease recovery.
// Only the current owner may advance a run. A reserved question is never replayed.
var ErrDriftStopped = errors.New("质量复测已取消或执行权已失效")

func driftLocked(ctx context.Context, jobID int64, fn func(*gorm.DB, model.ModelAuditJob, model.ModelAuditResult) error) error {
	return db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		job, err := hlwyLockJob(tx, jobID)
		if err != nil {
			return err
		}
		if job.Kind != model.AuditKindDrift {
			return ErrDriftStopped
		}
		var row model.ModelAuditResult
		if err = tx.Where("job_id = ?", jobID).First(&row).Error; err != nil {
			return err
		}
		return fn(tx, job, row)
	})
}

func DriftClaim(ctx context.Context, jobID, resultID int64) (rep model.DriftRunReport, err error) {
	claimed := false
	err = driftLocked(ctx, jobID, func(tx *gorm.DB, j model.ModelAuditJob, r model.ModelAuditResult) error {
		if j.Status != model.AuditJobQueued || r.ID != resultID || r.Status != model.AuditResultPending || r.Attempt != 0 {
			return ErrDriftStopped
		}
		now := time.Now()
		var e error
		rep, e = decodeDrift(j.OptionsJSON)
		if e != nil || rep.SuiteID != drift.SuiteID || rep.SuiteSHA256 != drift.SuiteSHA256() || j.Trigger != "manual" || rep.StartedCalls != 0 ||
			rep.RequestedModel != r.Model || rep.ChannelID != r.ChannelID || rep.UpstreamModel != r.UpstreamModel {
			// Fail closed with a visible reason; do not put a malformed job back in the poll loop.
			return driftFinish(tx, j, r, rep, "failed", "题集或任务参数不兼容，未发起请求")
		}
		if e = tx.Model(&r).Updates(map[string]any{"status": model.AuditResultRunning, "attempt": 1, "next_retry_at": AuditLeaseUntil(now)}).Error; e != nil {
			return e
		}
		claimed = true
		return tx.Model(&j).Updates(map[string]any{"status": model.AuditJobRunning, "started_at": now}).Error
	})
	if err == nil && !claimed {
		err = ErrDriftStopped
	}
	return
}

// DriftCheckpoint writes the evidence and renews the lease. Before Ask the supplied item
// is conservatively failed/unresolved; after Ask it is replaced by the actual outcome.
func DriftCheckpoint(ctx context.Context, jobID, resultID int64, rep model.DriftRunReport) error {
	return driftLocked(ctx, jobID, func(tx *gorm.DB, j model.ModelAuditJob, r model.ModelAuditResult) error {
		now := time.Now()
		if j.Status != model.AuditJobRunning || r.ID != resultID || r.Status != model.AuditResultRunning || r.Attempt != 1 || r.NextRetryAt == nil || !r.NextRetryAt.After(now) {
			return ErrDriftStopped
		}
		b, err := json.Marshal(rep)
		if err != nil {
			return err
		}
		if err = tx.Model(&j).Update("options_json", string(b)).Error; err != nil {
			return err
		}
		return tx.Model(&r).Update("next_retry_at", AuditLeaseUntil(now)).Error
	})
}

func DriftFinish(ctx context.Context, jobID, resultID int64, rep model.DriftRunReport, execution, msg string) error {
	return driftLocked(ctx, jobID, func(tx *gorm.DB, j model.ModelAuditJob, r model.ModelAuditResult) error {
		if r.ID != resultID || r.Status != model.AuditResultRunning || r.Attempt != 1 || r.NextRetryAt == nil || !r.NextRetryAt.After(time.Now()) {
			return ErrDriftStopped
		}
		// If a reservation committed but its acknowledgment was lost, never roll the ledger back.
		stored, err := decodeDrift(j.OptionsJSON)
		if err != nil {
			return err
		}
		if stored.StartedCalls > rep.StartedCalls {
			rep = stored
		}
		if execution == "complete" && rep.StartedCalls != rep.PlannedCalls {
			return errors.New("未完成全部题目，拒绝写为完成")
		}
		if j.Status == model.AuditJobCanceled {
			execution, msg = "canceled", "已取消；不再发起新的请求"
		}
		return driftFinish(tx, j, r, rep, execution, msg)
	})
}

func driftFinish(tx *gorm.DB, j model.ModelAuditJob, r model.ModelAuditResult, rep model.DriftRunReport, execution, msg string) error {
	now := time.Now()
	status, jobStatus := model.AuditResultFailed, model.AuditJobDone
	switch execution {
	case "complete":
		status = model.AuditResultDone
	case "canceled":
		status, jobStatus = model.AuditResultSkipped, model.AuditJobCanceled
	case "failed":
	default:
		return errors.New("无效复测终态")
	}
	rep.Execution = execution
	rep.Summary = drift.SummarizeRun(rep.Items, rep.WantLogprobs)
	b, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	values := map[string]any{"status": status, "report": string(b), "error_msg": msg, "finished_at": now, "next_retry_at": nil}
	if j.StartedAt != nil {
		values["duration_ms"] = now.Sub(*j.StartedAt).Milliseconds()
	}
	if err = tx.Model(&r).Updates(values).Error; err != nil {
		return err
	}
	return tx.Model(&j).Updates(map[string]any{"status": jobStatus, "finished": 1, "ended_at": now, "options_json": ""}).Error
}

func driftCancel(ctx context.Context, jobID int64) error {
	return driftLocked(ctx, jobID, func(tx *gorm.DB, j model.ModelAuditJob, r model.ModelAuditResult) error {
		if r.Status == model.AuditResultRunning {
			return tx.Model(&j).Update("status", model.AuditJobCanceled).Error
		}
		if r.Status != model.AuditResultPending {
			return nil
		}
		rep, _ := decodeDrift(j.OptionsJSON)
		return driftFinish(tx, j, r, rep, "canceled", "已取消，未发起请求")
	})
}

func reclaimAuditSpecial(ctx context.Context, r model.ModelAuditResult, now time.Time) (bool, bool) {
	if r.JobID <= 0 {
		return false, false
	}
	kind, err := hlwyJobKindOfID(ctx, r.JobID)
	if err != nil {
		return true, false
	}
	if kind == model.AuditKindHlwy {
		return hlwyReclaimExpiredResult(ctx, r, now)
	}
	if kind != model.AuditKindDrift {
		return false, false
	}
	_ = driftLocked(ctx, r.JobID, func(tx *gorm.DB, j model.ModelAuditJob, current model.ModelAuditResult) error {
		if current.ID != r.ID || current.Status != model.AuditResultRunning || current.NextRetryAt == nil || current.NextRetryAt.After(now) {
			return ErrDriftStopped
		}
		rep, _ := decodeDrift(j.OptionsJSON)
		if j.Status == model.AuditJobCanceled {
			return driftFinish(tx, j, current, rep, "canceled", "任务已取消，不重发已预留题目")
		}
		return driftFinish(tx, j, current, rep, "failed", "执行中断，已保留预留和答题记录；不自动重试")
	})
	// driftFinish atomically finalized the job, so no ordinary progress recalculation.
	return true, false
}

func auditCancelSpecial(ctx context.Context, jobID int64) (bool, error) {
	kind, err := hlwyJobKindOfID(ctx, jobID)
	if err != nil {
		return true, err
	}
	switch kind {
	case model.AuditKindHlwy:
		return true, hlwyCancelJob(ctx, jobID, time.Now())
	case model.AuditKindDrift:
		return true, driftCancel(ctx, jobID)
	default:
		return false, nil
	}
}
