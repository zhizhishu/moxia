package creative_audit

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/modeltest"
	"github.com/zhizhishu/moxia/internal/modelverify"
	"github.com/zhizhishu/moxia/internal/op"
	"github.com/zhizhishu/moxia/internal/utils/log"
)

func creativePanicSummary(v any) string {
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "" {
		s = "unknown"
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

// ExecuteClaimed executes one already-CAS-claimed running row. It never claims
// or resends a row itself, and Finish retains its running-only persistence CAS.
func (s *Service) ExecuteClaimed(ctx context.Context, row *model.ModelAuditCreative) {
	started := time.Now()
	finish := func(out op.CreativeOutcome) {
		out.DurationMs = time.Since(started).Milliseconds()
		// Shutdown must settle the owned row before the manager closes the DB.
		// Bound the independent write even when parent cancellation races finish.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), creativeCleanupTimeout)
		defer cancel()
		if err := op.ModelAuditCreativeFinish(finishCtx, row.ID, out, time.Now()); err != nil {
			log.Warnf("creative %d finish failed: %v", row.ID, err)
		}
	}
	interrupted := func() bool {
		if ctx.Err() == nil {
			return false
		}
		finish(op.CreativeOutcome{Status: model.CreativeFailed,
			Error: "执行中断（服务停止），可能已经发过请求；为避免重复花钱不自动重发"})
		return true
	}
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("creative %d panicked: %v\n%s", row.ID, r, debug.Stack())
			finish(op.CreativeOutcome{Status: model.CreativeFailed, Error: "出图时崩了：" + creativePanicSummary(r)})
		}
	}()
	if interrupted() {
		return
	}
	if s.acquireSlot == nil {
		finish(op.CreativeOutcome{Status: model.CreativeFailed, Error: "creative audit requires shared AcquireSlot"})
		return
	}
	channel, err := op.ChannelGet(row.ChannelID, ctx)
	if interrupted() {
		return
	}
	if err != nil || channel == nil {
		finish(op.CreativeOutcome{Status: model.CreativeFailed, Error: "渠道已不存在"})
		return
	}
	upstreamModel := row.Model
	if mapped, ok := model.ModelMappingLookup(channel.ModelMapping, row.Model); ok {
		upstreamModel = mapped
	}
	sender, err := modeltest.NewRelaySender(*channel, row.Model, op.AuditEndpointForChannel(*channel))
	if err != nil {
		finish(op.CreativeOutcome{Status: model.CreativeFailed, Error: err.Error()})
		return
	}
	effort := string(row.ReasoningEffort)
	if effort == "" {
		effort = "high"
	}
	sender.SetCreativeThinkingEffort(effort)

	release, ok := s.waitForSlot(ctx, channel.ID, upstreamModel)
	if !ok {
		if !interrupted() {
			finish(op.CreativeOutcome{Status: model.CreativeFailed, Error: "同一模型一直有检测在跑，等了 10 分钟没轮到，这张没发"})
		}
		return
	}
	defer release()
	if interrupted() {
		return
	}
	runTimeout := creativeTimeoutForEffort(effort)
	runCtx, cancel := creativeRunContext(ctx, runTimeout)
	defer cancel()
	res, err := sender.Ask(runCtx, modelverify.Ask{Prompt: row.Prompt})
	finish(creativeResponseOutcome(res, err, sender.LastCreativeEffectiveEffort(), ctx.Err(), runCtx.Err(), runTimeout))
}

// Creative（鹈鹕）总超时按思考档位分两档（用户 11-29 拍板）：xhigh / max 要多推演一会儿，
// 给 creativeTimeoutLong；其余档（off/low/medium/high/空值）creativeTimeoutShort。
//
// 这是「一张图」的硬上限，也是传给 relay 的有界 context：Creative 绕过内部渠道测试的
// 全局首字超时后，整张图就由这道钟兜底，所以它不是可选的。
const (
	creativeTimeoutShort = 240 * time.Second
	creativeTimeoutLong  = 360 * time.Second
)

// creativeTimeoutForEffort 给出这个档位下一张图的总超时。档位未知/空值一律算短档
// （与 SetCreativeThinkingEffort 的「缺省 = high」同口径）。
func creativeTimeoutForEffort(effort string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "xhigh", "max":
		return creativeTimeoutLong
	default:
		return creativeTimeoutShort
	}
}

// creativeRunContext 是本次出图真正用的 context：在调用方 context 上按时长封顶。
// 父死线更早时（服务停机、上层取消）以父为准——WithTimeout 取二者较早者，
// 所以这道钟只是上限，永远不会把有界的调用方 context 变成无界。
func creativeRunContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, timeout)
}

// Capture paid response evidence before classifying errors. A successful Ask is
// still a completed response when shutdown races its return; cancellation must
// not replace it with an evidence-free interruption or cause another send.
func creativeResponseOutcome(res modelverify.Response, err error, effort string, callerErr, runErr error, timeout time.Duration) op.CreativeOutcome {
	out := op.CreativeOutcome{
		EffectiveReasoningEffort: effort,
		Raw:                      res.Content,
		InputTokens:              res.Usage.Input,
		OutputTokens:             res.Usage.Completion,
	}
	if out.InputTokens == 0 {
		out.InputTokens = res.Usage.Prompt
	}
	if res.Usage.ReasoningReported {
		out.ReasoningTokens = &res.Usage.Reasoning
	}
	if err != nil {
		out.Status = model.CreativeFailed
		out.Error = strings.TrimSpace(err.Error())
		if callerErr != nil {
			out.Error = "执行中断（服务停止），可能已经发过请求；为避免重复花钱不自动重发：" + out.Error
		} else if errors.Is(runErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			out.Status = model.CreativeTimeout
			// 文案里的秒数取本次实际用的档位总超时（240 / 360），不是写死的常量。
			out.Error = "超时（" + strconv.Itoa(int(timeout.Seconds())) + " 秒没出完）"
		}
		return out
	}
	format, content, okExtract, reason := op.ExtractCreative(res.Content)
	if !okExtract {
		out.Status = model.CreativeInvalid
		out.Error = reason
		return out
	}
	out.Status = model.CreativeDone
	out.Format = format
	out.Content = content
	return out
}

func (s *Service) waitForSlot(ctx context.Context, channelID int, upstreamModel string) (func(), bool) {
	deadline := time.Now().Add(creativeSlotWait)
	for ctx.Err() == nil {
		release, ok := s.acquireSlot(channelID, upstreamModel)
		if ok {
			return release, true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		if remaining > 5*time.Second {
			remaining = 5 * time.Second
		}
		if !wait(ctx, remaining) {
			break
		}
	}
	return func() {}, false
}
