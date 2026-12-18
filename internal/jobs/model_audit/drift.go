package model_audit

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/modelverify/drift"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

// No replacement questions or transport retries. Before a request can leave,
// reserve it with a conservative "unknown outcome" placeholder. Crashes and
// timeouts can then lose a response but cannot erase a potentially paid call.
func (w *Worker) runDrift(ctx context.Context, row *model.ModelAuditResult) {
	rep, err := op.DriftClaim(ctx, row.JobID, row.ID)
	if err != nil {
		if !errors.Is(err, op.ErrDriftStopped) {
			log.Warnf("drift result %d claim failed: %v", row.ID, err)
		}
		return
	}
	finish := func(execution, reason string) {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditFinishTimeout)
		defer cancel()
		if err := op.DriftFinish(wctx, row.JobID, row.ID, rep, execution, reason); err != nil && !errors.Is(err, op.ErrDriftStopped) {
			log.Warnf("drift result %d finish failed: %v", row.ID, err)
		}
	}
	ch, err := op.ChannelGet(row.ChannelID, ctx)
	if err != nil {
		finish("failed", "渠道无法读取，未发起请求")
		return
	}
	upstream := row.Model
	if m, ok := model.ModelMappingLookup(ch.ModelMapping, row.Model); ok {
		upstream = m
	}
	if upstream != rep.UpstreamModel {
		finish("failed", "入队后的模型映射已变化，请重新确认")
		return
	}
	release, ok := AcquireSlot(ch.ID, upstream)
	if !ok {
		finish("failed", "同一渠道与模型已有检测在运行，未发起请求")
		return
	}
	defer release()
	sender, err := w.deps.DriftNewSender(*ch, row.Model, op.AuditEndpointForChannel(*ch))
	if err != nil {
		finish("failed", "无法建立复测通道，未发起请求")
		return
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(rep.PlannedCalls)*time.Minute)
	defer cancel()
	checkpoint := func(next model.DriftRunReport) error { return op.DriftCheckpoint(runCtx, row.JobID, row.ID, next) }
	err = executeDrift(runCtx, &rep, sender, checkpoint)
	if err != nil {
		finish("failed", "复测中断，已保留启动记录，不自动重试")
		return
	}
	finish("complete", "")
}

func executeDrift(ctx context.Context, rep *model.DriftRunReport, sender modelverify.Sender, checkpoint func(model.DriftRunReport) error) error {
	zero := 0.0
	k := 0
	if rep.WantLogprobs {
		k = 5
	}
	for repeat := 1; repeat <= rep.Repeats; repeat++ {
		for _, q := range drift.Suite() {
			if err := ctx.Err(); err != nil {
				return err
			}
			item := drift.ItemRecord{QuestionID: q.ID, Category: q.Category, Repeat: repeat, Failed: true, Reason: "outcome_unconfirmed"}
			next := *rep
			next.Items = append(next.Items, item)
			next.StartedCalls++
			if err := checkpoint(next); err != nil {
				return err
			}
			*rep = next
			ask := modelverify.Ask{Prompt: q.Prompt, MaxTokens: &q.MaxTokens, Temperature: &zero, WantTopLogprobs: k}
			start := time.Now()
			child, cancel := context.WithTimeout(ctx, 55*time.Second)
			resp, err := sender.Ask(child, ask)
			cancel()
			item.LatencyMS = time.Since(start).Milliseconds()
			if err != nil {
				item.Reason = "request_failed"
			} else {
				g := drift.Grade(q.ID, resp.Content, resp.ContentFromReasoning, resp.FinishReason)
				item.Passed, item.Invalid, item.Failed, item.Reason = g.Passed, g.Invalid, false, g.Reason
				item.Truncated = drift.IsTruncated(resp.FinishReason)
				item.FinishReason = boundedVisible(resp.FinishReason, 40)
				if !resp.ContentFromReasoning {
					item.Excerpt = boundedVisible(resp.Content, 120)
				}
			}
			if k != 0 {
				status := resp.LogprobsStatus
				if err != nil && status == "captured" {
					status = "invalid"
				}
				tokens := resp.TopLogprobs
				if err != nil {
					tokens = nil
				}
				m := drift.SummarizeLogprobs(tokens, status)
				item.Logprobs = &m
			}
			rep.Items[len(rep.Items)-1] = item
			if err := checkpoint(*rep); err != nil {
				return err
			}
		}
	}
	return nil
}

// Bound both persisted content and the work needed to make that excerpt.
func boundedVisible(s string, limit int) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if n == limit {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
